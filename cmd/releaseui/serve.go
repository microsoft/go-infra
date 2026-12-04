// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package main

import (
	"context"
	"flag"
	"net/http"
	"os"
	"os/signal"
	"time"

	azdotoken "github.com/microsoft/go-infra/azdo/token"
	"github.com/microsoft/go-infra/cmd/releaseui/internal/demo"
	"github.com/microsoft/go-infra/cmd/releaseui/internal/githubclient"
	"github.com/microsoft/go-infra/cmd/releaseui/internal/goimages"
	"github.com/microsoft/go-infra/cmd/releaseui/internal/goinfra"
	"github.com/microsoft/go-infra/releaseui"
	"github.com/microsoft/go-infra/releaseui/contract"
	"github.com/microsoft/go-infra/releaseui/demostore"
	"github.com/microsoft/go-infra/subcmd"
)

func init() {
	subcommands = append(subcommands, subcmd.Option{
		Name:        "serve",
		Summary:     "Start the local release management UI",
		Description: "\n\nThe dashboard supports go-images execution and guided go-infra patch releases.\n",
		Handle:      handleServe,
	})
}

func handleServe(parse subcmd.ParseFunc) error {
	listenAddress := flag.String("listen", "127.0.0.1:0", "Loopback address for the local HTTP server")
	noOpen := flag.Bool("no-open", false, "Do not automatically open the UI in the default browser")
	includeDemo := flag.Bool("demo", false, "Include simulated release processes that create real Azure DevOps test work items")
	demoStorage := flag.Bool("demo-storage", false, "Include only demo processes and use temporary in-memory storage")
	if err := parse(); err != nil {
		return err
	}

	options := []releaseui.Option{
		releaseui.WithStyle(
			releaseui.Style{
				Brand:           "Microsoft build of Go",
				InstructionsURL: "https://github.com/microsoft/go-lab/tree/main/docs/release",
			},
		),
	}
	if *demoStorage {
		options = append(
			options,
			releaseui.WithProcesses(demo.NewProcess()),
			releaseui.WithRunStore(&demostore.Store{}),
		)
	} else {
		processes, err := releaseProcesses()
		if err != nil {
			return err
		}
		if *includeDemo {
			processes = append(processes, demo.NewProcess())
		}
		options = append(options, releaseui.WithProcesses(processes...))
	}
	if !*noOpen {
		options = append(options, releaseui.WithBrowser())
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	return releaseui.ListenAndServe(ctx, *listenAddress, options...)
}

func releaseProcesses() ([]contract.ProcessGroup, error) {
	tokenProvider := &azdotoken.CachingTokenProvider{
		Provider: azdotoken.AzureCLITokenProvider{Runner: azdotoken.ExecCommandRunner{}},
		TTL:      5 * time.Minute,
	}

	github, err := githubclient.New("github.com", githubclient.ExecCommandRunner{})
	if err != nil {
		return nil, err
	}
	goInfraService, err := goinfra.NewGitHubService(github)
	if err != nil {
		return nil, err
	}
	goInfraProcess := goinfra.NewProcess(goInfraService)

	azureHTTPClient := &http.Client{Timeout: 3 * time.Minute}
	goImagesService, err := goimages.NewAzureService(azureHTTPClient, tokenProvider)
	if err != nil {
		return nil, err
	}
	goImagesProcess := goimages.NewProcess(goImagesService)
	return []contract.ProcessGroup{goImagesProcess, goInfraProcess}, nil
}
