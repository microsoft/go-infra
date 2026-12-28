// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package main

import (
	"flag"
	"fmt"
	"log"
	"strconv"
	"strings"

	"github.com/microsoft/azure-devops-go-api/azuredevops/v7/build"
	"github.com/microsoft/go-infra/buildmodel/buildassets"
	"github.com/microsoft/go-infra/goversion"
	"github.com/microsoft/go-infra/subcmd"
)

const description = `
releasego runs various parts of a release of microsoft/go. The subcommands implement the steps.
`

// subcommands is the list of subcommand options, populated by each file's init function.
var subcommands []subcmd.Option

func main() {
	if err := subcmd.Run("releasego", description, subcommands); err != nil {
		log.Fatal(err)
	}
}

func tagFlag() *string {
	return flag.String("tag", "", "[Required] The tag name.")
}

func parseBuildID(value string) (int, error) {
	// Preserve the numeric syntax accepted by wait-build's original flag.Int.
	id, err := strconv.ParseInt(value, 0, strconv.IntSize)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("invalid build ID %q: expected a positive integer", value)
	}
	return int(id), nil
}

func verifyBuildPipeline(b *build.Build, id, pipelineID int) error {
	if b == nil || b.Definition == nil || b.Definition.Id == nil {
		return fmt.Errorf("build %d has no pipeline definition ID", id)
	}
	if got := *b.Definition.Id; got != pipelineID {
		return fmt.Errorf("build %d belongs to pipeline %d, expected pipeline %d", id, got, pipelineID)
	}
	return nil
}

// versionBranch determines the upstream branch that a given release version belongs to.
func versionBranch(v *goversion.GoVersion) string {
	branchBase := "release-branch.go"
	if v.Note == "fips" {
		branchBase = "dev.boringcrypto.go"
	}
	return branchBase + v.MajorMinor()
}

func appendSourceURLs(urls []string, assets *buildassets.BuildAssets) []string {
	src := assets.GoSrcURL
	urls = append(urls, src, src+".sha256")
	if strings.HasSuffix(src, ".tar.gz") {
		urls = append(urls, src+".sig")
	}
	if assets.GoSrcAuthenticodeCatalogURL != "" {
		urls = append(urls, assets.GoSrcAuthenticodeCatalogURL)
	}
	return urls
}

// appendReleaseURLs appends to urls all URLs associated with the release of a specific set of build
// assets, along with the URL of the assets JSON file itself, and returns the result.
//
// If assetJSONUrl is empty, the asset JSON URL is determined by a filename convention that assumes
// the whole release is available with the same URL prefix on every asset.
func appendReleaseURLs(urls []string, assets *buildassets.BuildAssets, assetJSONUrl string) []string {
	var addedSrc bool
	for _, a := range assets.Arches {
		if a.Env == nil {
			addedSrc = true
		}

		urls = append(urls, a.URL)

		if a.SHA256ChecksumURL == "" {
			urls = append(urls, a.URL+".sha256")
		} else {
			urls = append(urls, a.SHA256ChecksumURL)
		}

		if a.PGPSignatureURL == "" {
			if strings.HasSuffix(a.URL, ".tar.gz") {
				urls = append(urls, a.URL+".sig")
			}
		} else {
			urls = append(urls, a.PGPSignatureURL)
		}
		if a.AuthenticodeCatalogURL != "" {
			urls = append(urls, a.AuthenticodeCatalogURL)
		} else if a.URL == assets.GoSrcURL && assets.GoSrcAuthenticodeCatalogURL != "" {
			urls = append(urls, assets.GoSrcAuthenticodeCatalogURL)
		}
	}
	if !addedSrc {
		urls = appendSourceURLs(urls, assets)
	}

	if assetJSONUrl == "" {
		// If an assets.json URL isn't specified, it's in the same virtual dir as src.
		goSrcURLParts := strings.Split(assets.GoSrcURL, "/")
		urlBase := strings.Join(goSrcURLParts[:len(goSrcURLParts)-1], "/") + "/"
		urls = append(urls, urlBase+"assets.json")
	} else {
		urls = append(urls, assetJSONUrl)
	}
	return urls
}
