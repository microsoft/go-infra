# Automated branch sync

microsoft/go-infra implements branch sync infrastructure for the Microsoft build of Go repositories.
Sync is used to:

* Keep Microsoft's forks related to Go up to date with upstream repos.
* Update documentation in release branches to match the main branch.

Updating forks sometimes involves automatically resolving merge conflicts, so the infra is implemented here rather than relying on existing infra that assumes clean merges.

These files control how automated sync operates:

* [/eng/sync-config.json](/eng/sync-config.json) configures the list of branches to sync.
* [/sync/model.go](/sync/model.go) documents the configuration file format.
* [/cmd/sync/main.go](/cmd/sync/main.go) contains the sync command entrypoint.
* [/eng/pipelines/upstream-sync-pipeline.yml](/eng/pipelines/upstream-sync-pipeline.yml) is the pipeline that periodically runs sync, and it defines the schedule shared by all configurations.

Sync applies `sync:docs` to documentation PRs and `sync:upstream` to submodule update PRs, including existing PRs that it updates.
It creates missing repository labels.

## Preparing the next release branch

For repositories with `PrepareNextRelease` enabled in [the sync configuration](/eng/sync-config.json), sync looks for `release-branch.go1.N`, where `1.N` is [`msmajorversions.Next`](/msmajorversions).
Manual and scheduled runs use the same configuration.
On the first run that sees the branch in both upstream Go and its GitHub mirror, sync creates `microsoft/release-branch.go1.N` from `microsoft/main` unless the Microsoft branch already exists.
It does not wait for an RC tag.

> [!TIP]
> If you need an earlier base, create the release branch at that commit in `microsoft/go` before the sync run that would otherwise create it.
>
> If you don't manage to catch it in time, that's ok.
> Sync never resets an existing release branch.
> It leaves open preparation PRs alone, so you can manually edit them.

On the release branch, sync opens a PR that updates the `go` submodule to the latest commit shared by upstream and the mirror.
A developer must fix any patch conflicts in this PR.
Unlike periodic and release-day sync PRs, it doesn't use automatic approval.

Later, on `microsoft/main`, sync starts the Go 1.(N+1) notes and removes the old 1.N notes file.
This happens after upstream Go bumps [`internal/goversion.Version`](https://go.googlesource.com/go/+/HEAD/src/internal/goversion/goversion.go) on `master` to N+1.
To avoid deleting possibly intentional changes, if the 1.N notes file in `microsoft/main` differs from the file in `microsoft/release-branch.go1.N`, it is not removed.
This PR also doesn't use automatic approval.

> [!NOTE]
> The release branch is created during the upstream freeze: `master` still targets Go 1.N, and changes in `master` are periodically merged into the release branch.
> We do the same in our fork.
>
> If we didn't periodically merge in our fork, patch conflict resolution commits would be duplicated in both the release branch and the main branch.
>
> Merging from `microsoft/main` into the `microsoft/release-branch.go1.N` branch means we can't create N+1 release notes in `microsoft/main` yet.
> The N+1 release notes and deletion of the release notes for N would show up in the release branch too.

If sync pushes a preparation branch but fails to open its PR, the next run rebuilds any still-needed change from the current base and replaces that branch.

To preview the cut without pushing branches or opening PRs, run `go run ./cmd/sync -n`.

## Patch updates

When a sync entry updates a submodule managed by a `.git-go-patch` file at the target repository root, sync checks each patch against the new upstream commit.
It first applies each patch normally and retries a failed patch with `git am --3way`.

If that merge conflicts in `go.mod`, `go.sum`, or `vendor/modules.txt`, sync also handles the narrow case where a patch only inserts lines and upstream only updates existing dependency versions (and their checksums).
It keeps the patch's additions and upstream's versions without running Go commands or downloading modules.
The base lines must align unambiguously, and upstream must not add or remove lines in the conflicted file.
Edits to the same dependency by both sides, other upstream changes, and conflicts in other files still require manual resolution.

If the three-way merge succeeds, sync regenerates and stages only that patch.
Patches that apply normally remain byte-for-byte unchanged to keep the sync PR diff focused.
Regenerated patches are buffered until the entire patch set succeeds, so an unresolved conflict leaves all patch files unchanged and the sync PR can proceed for manual repair.
When Dockerfile regeneration is enabled, an unresolved patch conflict also skips regeneration with a diagnostic, so the sync PR can still be published for manual repair.
When index preservation is enabled, sync restores the index lines before applying each patch and stages the updated `index.json` alongside any regenerated patches.

For help resolving patch conflicts, see [the patch fixup section of the `git-go-patch` README](/cmd/git-go-patch#fix-up-patch-files-after-a-submodule-update).

## Dockerfile regeneration

The `RegenerateDockerfiles` option can be enabled for a submodule sync in go-images.
`SubmoduleTarget` specifies the upstream Docker repository's submodule path. When the submodule commit changes, sync regenerates `src/microsoft` Dockerfiles from the new
upstream templates and stages the generated files in the sync PR. This requires `bash`, `jq`, and
`awk` on the sync agent.

## Documentation updates

The `SyncDocs` entry in [/eng/sync-config.json](/eng/sync-config.json) copies documentation from `microsoft/go`'s `microsoft/main` branch to the current and previous stable support branches defined by [msmajorversions](/msmajorversions).
It runs on the same schedule as the `microsoft/main` submodule updates, and it runs even when the submodule is already up to date.

The sync replaces the paths listed in [`docsSyncPaths`](/sync/docs.go), including all files recursively under the listed directories, and it cleans up files that have been removed in main.
Each copied Markdown document starts with an HTML comment linking to its maintained version on `microsoft/main` warning `DO NOT EDIT`.

Documentation update PRs are independent of the submodule sync PRs.
They use their own branch naming format to avoid collision.
This allows us to sync documentation to release branches rapidly.
Release-specific submodule sync does not run documentation sync, so documentation sync failures do not interrupt releases.
The shared scheduled pipeline still reports a failure if documentation sync fails, but continues processing the other sync entries.

In a documentation sync entry, `Upstream` identifies the source repository, `Target` identifies the destination repository, and `MainBranch` names the source branch.
All three fields are required.

A documentation sync entry cannot specify `BranchMap`, `AutoSyncBranches`, or `SubmoduleTarget`.
These configure branch merges and submodule updates instead, which must be treated as an isolated sync process.
