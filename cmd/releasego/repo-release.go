// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"

	"github.com/google/go-github/v92/github"
	"github.com/microsoft/go-infra/buildmodel/buildassets"
	"github.com/microsoft/go-infra/githubutil"
	"github.com/microsoft/go-infra/stringutil"
	"github.com/microsoft/go-infra/subcmd"
)

func init() {
	subcommands = append(subcommands, subcmd.Option{
		Name:    "repo-release",
		Summary: "Create a release on a GitHub repository.",
		Description: `

Using the GitHub API, create a release with generated release notes on the GitHub repository using a
given tag name. Attach the given build asset JSON file and the artifacts it lists that are found in
the specified directory.
`,
		Handle: handleRepoRelease,
	})
}

func handleRepoRelease(p subcmd.ParseFunc) error {
	tag := tagFlag()
	repo := githubutil.BindRepoFlag()
	gitHubAuthFlags := githubutil.BindGitHubAuthFlags("")
	buildAssetJSON := flag.String("build-asset-json", "", "[Required] The build asset JSON file to release.")
	buildDir := flag.String("build-dir", "", "[Required] The directory containing build artifacts to attach.")

	if err := p(); err != nil {
		return err
	}

	if *tag == "" {
		return fmt.Errorf("no tag specified")
	}
	owner, name, err := githubutil.ParseRepoFlag(repo)
	if err != nil {
		return err
	}
	if *buildAssetJSON == "" {
		return errors.New("no build asset json specified")
	}
	if *buildDir == "" {
		return errors.New("no build dir specified")
	}

	var assets buildassets.BuildAssets
	if err := stringutil.ReadJSONFile(*buildAssetJSON, &assets); err != nil {
		return err
	}
	uploadPaths := assetPaths(*buildDir, &assets)
	uploadPaths = append(uploadPaths, *buildAssetJSON)
	log.Println("First, creating draft release. Then, attaching these files before marking release ready:")
	for _, p := range uploadPaths {
		log.Println(p)
	}

	ctx := context.Background()
	client, err := gitHubAuthFlags.NewClient(ctx)
	if err != nil {
		return err
	}

	log.Printf("Creating draft release %v...\n", *tag)

	var release *github.RepositoryRelease
	if err := githubutil.Retry(func() error {
		release, _, err = client.Repositories.CreateRelease(ctx, owner, name, draftRelease(tag))
		return err
	}); err != nil {
		return fmt.Errorf("unable to create draft release: %w", err)
	}

	// If we don't make it to the end of the func, clean up our partial-progress draft.
	defer func() {
		if release != nil {
			log.Println("Cleaning up draft release.")
			if err := githubutil.Retry(func() error {
				_, err = client.Repositories.DeleteRelease(ctx, owner, name, release.GetID())
				return err
			}); err != nil {
				// Log error and ignore. We're only trying to clean up.
				log.Printf("Error trying to clean up draft release: %v", err)
			}
		}
	}()

	for _, p := range uploadPaths {
		filename := filepath.Base(p)
		log.Printf("Attaching (uploading) %#q\n", filename)
		if err := githubutil.Retry(func() error {
			file, err := os.Open(p)
			if err != nil {
				return err
			}
			defer file.Close()

			_, _, err = client.Repositories.UploadReleaseAsset(
				ctx,
				owner, name,
				release.GetID(),
				&github.UploadOptions{Name: filename},
				file)
			return err
		}); err != nil {
			return fmt.Errorf("failed to upload %#q to release %v: %w", p, release.GetID(), err)
		}
	}

	log.Println("Marking release as ready (non-draft)...")
	if err := githubutil.Retry(func() error {
		r, _, err := client.Repositories.UpdateRelease(ctx, owner, name, release.GetID(), undraftEditRelease())
		if err != nil {
			return err
		}
		log.Printf("Created: %v\n", r.GetHTMLURL())
		return nil
	}); err != nil {
		return fmt.Errorf("unable to make release ready: %w", err)
	}

	// Disable deferred cleanup by clearing the ref. We made it!
	release = nil
	return nil
}

func draftRelease(tag *string) github.CreateReleaseRequest {
	generateReleaseNotes := true
	draft := true
	return github.CreateReleaseRequest{
		TagName:              *tag,
		Name:                 tag,
		GenerateReleaseNotes: &generateReleaseNotes,
		Draft:                &draft,
	}
}

func undraftEditRelease() github.UpdateReleaseRequest {
	draft := false
	return github.UpdateReleaseRequest{
		Draft: &draft,
	}
}

func assetPaths(dir string, assets *buildassets.BuildAssets) []string {
	p := appendPathAndVerificationFilePaths(nil, assets.GoSrcURL)
	for _, a := range assets.Arches {
		if a.Env == nil && a.URL == assets.GoSrcURL && a.AuthenticodeCatalogURL != "" {
			p = append(p, a.AuthenticodeCatalogURL)
			break
		}
	}
	for i, url := range p {
		// Take filename from the URL (always '/') and find in the local dir (platform separator).
		p[i] = filepath.Join(dir, path.Base(url))
	}
	return p
}
