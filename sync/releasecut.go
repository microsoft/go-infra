// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package sync

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/google/go-github/v92/github"
	"github.com/microsoft/go-infra/gitcmd"
	"github.com/microsoft/go-infra/gitpr"
	"github.com/microsoft/go-infra/msmajorversions"
)

type releaseCut struct {
	version, notesVersion string // Go versions for the release branch and upstream HEAD, respectively.
	goBranchPoint         string // SHA of the merge base of upstream HEAD and the selected Go release commit.
	releaseBase           string // SHA at the tip of the target release branch, or of main if creating it.
	newBranch             bool

	// Tip SHA of each PR branch in the target repo, or empty if the branch doesn't exist.
	submodulePRHead, notesPRHead string
	notesRefs                    gitpr.SyncPRRefSet
}

// prepareNextRelease prepares microsoft/go for the next Go major version once
// its release branch exists upstream and in the configured mirror. It creates
// the Microsoft release branch from microsoft/main if needed and proposes
// updating its go submodule to the latest commit shared by upstream and the
// mirror. Without a mirror it uses the upstream tip. It proposes starting the
// following version's notes on microsoft/main only once upstream HEAD has
// switched to that version.
//
// One atomic push publishes the locally prepared PR branches and, if needed,
// the new release branch. Separate GitHub calls open the PRs for human review;
// sync does not approve or merge them.
//
// Later runs leave open PRs and completed updates alone. If a PR branch was
// pushed but has no open PR, sync rebuilds the change from the current base
// and replaces the branch rather than reusing its contents.
func prepareNextRelease(f *Flags, dir string, entry ConfigEntry) error {
	version := msmajorversions.Next.Version
	upstream := "release-branch.go" + version
	target, err := entry.TargetBranch(upstream)
	if err != nil {
		return err
	}
	if entry.MainBranch == "" || target == "" || target == entry.MainBranch || entry.SubmoduleTarget == "" || entry.SyncDocs {
		return fmt.Errorf("PrepareNextRelease requires a submodule and a mapping for %s distinct from MainBranch", upstream)
	}
	auth, err := f.ParseAuth()
	if err != nil {
		return err
	}
	sources := []string{entry.Upstream}
	if entry.UpstreamMirror != "" {
		sources = append(sources, entry.UpstreamMirror)
	}
	for _, source := range sources {
		tip, err := remoteBranchTip("", source, upstream, auth)
		if err != nil {
			return err
		}
		if tip == "" {
			fmt.Printf("Waiting for upstream branch %s to be available in all configured sources.\n", upstream)
			return nil
		}
	}
	if !*f.DryRun {
		if _, err := f.Auth.NewAuther(); err != nil {
			return fmt.Errorf("release branch preparation needs PR submission credentials: %w", err)
		}
	}
	cut := &releaseCut{
		version: version,
		notesRefs: gitpr.SyncPRRefSet{
			UpstreamName: target,
			PRRefSet:     gitpr.PRRefSet{Name: entry.MainBranch, Purpose: "prepare-notes-go" + version},
		},
	}
	plan := branchPlan{
		branches: []*gitpr.SyncPRRefSet{{
			UpstreamName: upstream,
			PRRefSet:     gitpr.PRRefSet{Name: target, Purpose: "prepare-release"},
		}},
		cut: cut,
	}
	_, err = makeBranchPRs(f, dir, &entry, plan)
	return err
}

func (c *releaseCut) selectGoCommit(dir string, entry *ConfigEntry, auth gitcmd.URLAuther, b *gitpr.SyncPRRefSet) error {
	var err error
	if entry.UpstreamMirror != "" {
		b.Commit, err = gitcmd.MergeBase(dir, b.UpstreamLocalBranch(), b.UpstreamMirrorLocalBranch())
	} else {
		b.Commit, err = gitcmd.RevParse(dir, b.UpstreamLocalBranch())
	}
	if err != nil {
		return err
	}
	// Commits from before the cut are ancestors of the release tip too. Find where
	// the branches split so we can tell whether a maintainer already updated the submodule.
	defaultTip, err := gitcmd.FetchRefCommit(dir, auth.InsertAuth(entry.Upstream), "HEAD")
	if err != nil {
		return fmt.Errorf("fetching upstream HEAD: %w", err)
	}
	c.goBranchPoint, err = gitcmd.MergeBase(dir, defaultTip, b.Commit)
	if err != nil {
		return fmt.Errorf("finding the upstream branch point for %s: %w", b.UpstreamName, err)
	}
	c.notesVersion, err = goDevelopmentVersion(dir, defaultTip)
	return err
}

// Like Go's cmd/dist, expect a single-line "const Version = <integer>" declaration.
var goVersionPattern = regexp.MustCompile(`(?m)^const Version = (\d+)\r?$`)

// Go bumps internal/goversion.Version when the tree reopens for development,
// not when it creates the release branch during the freeze. See go.dev/issue/40705.
func goDevelopmentVersion(dir, head string) (string, error) {
	const name = "src/internal/goversion/goversion.go"
	src, err := gitcmd.Show(dir, head+":"+name)
	if err != nil {
		return "", fmt.Errorf("reading %s at upstream HEAD %s: %w", name, head, err)
	}
	match := goVersionPattern.FindStringSubmatch(src)
	if match == nil {
		return "", fmt.Errorf("expected 'const Version = <integer>' in %s at upstream HEAD %s", name, head)
	}
	return "1." + match[1], nil
}

func (c *releaseCut) preparePRBranches(dir string, entry *ConfigEntry, auth gitcmd.URLAuther, b *gitpr.SyncPRRefSet) error {
	var err error
	c.releaseBase, err = fetchRemoteBranch(dir, entry.Target, b.Name, auth)
	if err != nil {
		return err
	}
	c.newBranch = c.releaseBase == ""
	mainTip, err := gitcmd.FetchRefCommit(dir, auth.InsertAuth(entry.Target), "refs/heads/"+entry.MainBranch)
	if err != nil {
		return err
	}
	c.submodulePRHead, err = remoteBranchTip(dir, entry.Target, b.PRBranch(), auth)
	if err != nil {
		return err
	}
	c.notesPRHead, err = remoteBranchTip(dir, entry.Target, c.notesRefs.PRBranch(), auth)
	if err != nil {
		return err
	}
	if c.newBranch {
		if c.submodulePRHead != "" || c.notesPRHead != "" {
			return fmt.Errorf("%s is missing but a preparation PR branch already exists; check the branches before retrying", b.Name)
		}
		c.releaseBase = mainTip
		fmt.Printf("Preparing to create %s at %s.\n", b.Name, c.releaseBase)
	}
	if err := gitcmd.Run(dir, "branch", c.notesRefs.PRBranch(), mainTip); err != nil {
		return err
	}
	return gitcmd.Run(dir, "branch", b.PRBranch(), c.releaseBase)
}

// onReleaseLine reports whether commit is in the upstream release history from
// the split with the default branch through tip, including both endpoints.
func (c *releaseCut) onReleaseLine(dir, commit, tip string) (bool, error) {
	if commit == c.goBranchPoint {
		return true, nil
	}
	// A submodule pointer can name a commit we haven't fetched. Compare hashes
	// against known history so a missing commit returns false, not a Git error.
	out, err := gitcmd.CombinedOutput(dir, "rev-list", "--ancestry-path", c.goBranchPoint+".."+tip)
	return slices.Contains(strings.Fields(out), commit), err
}

// checkPreparation skips notes before upstream reopens, completed submodule
// updates, and PRs already in review. Otherwise RemoteCommit supplies the push
// lease: replace the old PR branch only if its tip hasn't changed.
func (c *releaseCut) checkPreparation(f *Flags, dir, submodule string, target *gitpr.Remote, branch *changedBranch) error {
	b := branch.Refs
	if b == &c.notesRefs {
		if want := msmajorversions.AfterNextVersion; c.notesVersion != want {
			branch.SkipReason = fmt.Sprintf("Waiting for Go %s development (upstream HEAD is Go %s)", want, c.notesVersion)
			return nil
		}
		branch.RemoteCommit = c.notesPRHead
	} else {
		prepared, err := c.submodulePrepared(dir, b, submodule)
		if err != nil {
			return err
		}
		if prepared {
			branch.SkipReason = "Release submodule already prepared"
			branch.Result.Commit = c.releaseBase
			return nil
		}
		branch.RemoteCommit = c.submodulePRHead
	}
	if branch.RemoteCommit == "" || *f.DryRun {
		return nil
	}
	ctx := context.Background()
	client, err := f.Auth.NewClient(ctx)
	if err != nil {
		return err
	}
	// A maintainer may have opened the PR or changed its base. Either way,
	// overwriting its head would replace the work under review.
	prs, _, err := client.PullRequests.List(ctx, target.GetOwner(), target.GetRepo(), &github.PullRequestListOptions{
		State: "open", Head: target.GetOwner() + ":" + b.PRBranch(), ListOptions: github.ListOptions{PerPage: 1},
	})
	if err != nil {
		return err
	}
	if len(prs) != 0 {
		branch.SkipReason = fmt.Sprintf("Release preparation PR #%d is already open for review", prs[0].GetNumber())
	}
	return nil
}

func (c *releaseCut) submodulePrepared(dir string, b *gitpr.SyncPRRefSet, submodule string) (bool, error) {
	current, err := gitcmd.GetSubmoduleCommitAtRev(dir, submodule, c.releaseBase)
	if err != nil {
		return false, err
	}
	atSelectedCommit := current == b.Commit
	if c.newBranch || atSelectedCommit {
		return atSelectedCommit, nil
	}
	onLine, err := c.onReleaseLine(dir, current, b.UpstreamLocalBranch())
	if err != nil {
		return false, err
	}
	if onLine && c.submodulePRHead == "" {
		return true, nil // A maintainer already prepared the release branch.
	}
	fork, err := gitcmd.MergeBase(dir, c.releaseBase, c.notesRefs.PRBranch())
	if err != nil {
		return false, err
	}
	inherited, err := gitcmd.GetSubmoduleCommitAtRev(dir, submodule, fork)
	if err != nil {
		return false, err
	}
	if current != inherited {
		if onLine {
			return true, nil
		}
		return false, fmt.Errorf("%s: %s changed manually from %s to %s, which is not on %s at or after the upstream branch point %s; review the gitlink before retrying",
			b.Name, submodule, inherited, current, b.UpstreamName, c.goBranchPoint)
	}
	if onLine {
		// The submodule PR branch exists, but the release branch's Go submodule
		// still points to the commit it inherited from main. Return false to
		// retry the update only if the latest Go release commit shared by upstream
		// and the mirror is a descendant of the current submodule commit. This lets
		// us recover if a previous run pushed the branch but failed to open the PR,
		// without proposing a move backward or onto divergent history.
		canAdvance, err := c.onReleaseLine(dir, current, b.Commit)
		return !canAdvance, err
	}
	return false, nil
}

func (c *releaseCut) stageNotes(dir string) error {
	docs := filepath.Join(dir, "docs")
	if err := os.Mkdir(docs, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(docs)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("expected a directory at %s", docs)
	}
	name := "docs/go" + c.notesVersion + ".md"
	file, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if errors.Is(err, os.ErrExist) {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("expected a regular notes file at %s", name)
		}
		return nil // Never replace notes someone has already started.
	}
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(file, "# Microsoft build of Go %s release notes\n\nAfter the release of %s, %s is no longer supported, per the [Go release policy](https://go.dev/doc/devel/release).\n",
		c.notesVersion, c.notesVersion, msmajorversions.Current.Version)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := gitcmd.Run(dir, "add", "--", name); err != nil {
		return err
	}
	old := "docs/go" + c.version + ".md"
	if err := gitcmd.Run(dir, "diff", "--quiet", c.releaseBase, "HEAD", "--", old); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() == 1 {
			fmt.Printf("Keeping %s on main: the release branch does not contain the same notes.\n", old)
			return nil
		}
		return err
	}
	return gitcmd.Run(dir, "rm", "--ignore-unmatch", "--", old)
}
