// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

// Package goinfra implements the Go-infra release processes and their GitHub operations.
package goinfra

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/microsoft/go-infra/releaseui/contract"
	"github.com/microsoft/go-infra/releaseui/releaseinput"
	"github.com/microsoft/go-infra/releaseui/snapshot"
)

type releaseOnMergeInput struct {
	PullRequest int
}

type goInfraProcessGroup struct {
	github GitHubService
}

// NewProcess creates the microsoft/go-infra release process group.
func NewProcess(github GitHubService) contract.ProcessGroup {
	return &goInfraProcessGroup{github: github}
}

func (g *goInfraProcessGroup) Processes() []contract.Process {
	return []contract.Process{
		&releaseOnMergeProcess{goInfraProcessBase{github: g.github}},
		&dryRunProcess{goInfraProcessBase{github: g.github}},
		&publishProcess{goInfraProcessBase{github: g.github}},
	}
}

func (g *goInfraProcessGroup) Identity() *contract.Identity {
	return &contract.Identity{
		Name: "Go infrastructure", Mark: "IN",
		Description:      "Create the next microsoft/go-infra patch release through its GitHub release workflow.",
		DocumentationURL: "https://github.com/microsoft/go-lab/tree/main/docs/release#microsoftgo-infra",
	}
}

type goInfraProcessBase struct{ github GitHubService }

func (p goInfraProcessBase) Preflight(ctx context.Context) (warning error, blocking error) {
	if err := validateGoInfraConfiguration(p.github); err != nil {
		return nil, err
	}
	_, err := p.github.Preflight(ctx)
	return nil, err
}

type releaseOnMergeProcess struct{ goInfraProcessBase }

func (p *releaseOnMergeProcess) Definition() contract.ProcessDefinition {
	return contract.ProcessDefinition{
		Identity: contract.Identity{
			Name:        "Release on merge",
			Description: "Add release-on-merge to one open, non-fork PR targeting main.",
		},
		ID:               "go-infra-release-on-merge",
		InputPreamble:    "Choose a go-infra release process and review its fixed GitHub action.",
		InputSubmitLabel: "Review GitHub action",
		Notice: &contract.Notice{
			Title:   "The UI does not merge the PR.",
			Message: "The existing workflow creates the patch release only after the labeled PR is merged.",
		},
	}
}

func (p *releaseOnMergeProcess) Preflight(ctx context.Context) (warning error, blocking error) {
	if err := validateGoInfraConfiguration(p.github); err != nil {
		return nil, err
	}
	_, err := p.github.PreflightReleaseOnMerge(ctx)
	return nil, err
}

func (p *releaseOnMergeProcess) InputForm(inputs *releaseinput.Set) any {
	result := new(releaseOnMergeInput)
	inputs.PositiveIntVar(&result.PullRequest, releaseinput.FieldOptions{
		Label: "Pull request number", Placeholder: "123",
		Description: "The server verifies that the PR is open, targets main, and does not come from a fork.",
	})
	return result
}

func (p *releaseOnMergeProcess) Prepare(
	ctx context.Context,
	inputFormResult any,
) (*contract.StateSnapshot, error) {
	form, ok := inputFormResult.(*releaseOnMergeInput)
	if !ok || form == nil {
		panic("go-infra release-on-merge received an unexpected input type")
	}
	return prepareGoInfra(ctx, p.github, goInfraPlanInput{
		Action: goInfraActionReleaseOnMerge, PullRequest: strconv.Itoa(form.PullRequest),
	})
}

func (p *releaseOnMergeProcess) Validate(snapshot *contract.StateSnapshot) error {
	return validateGoInfraSnapshot(snapshot, func(input goInfraPlanInput) bool {
		return input.Action == goInfraActionReleaseOnMerge
	})
}

func (p *releaseOnMergeProcess) Load(snapshot *contract.StateSnapshot) (contract.Run, error) {
	return loadGoInfraRun(p.github, snapshot)
}

type dryRunProcess struct{ goInfraProcessBase }

func (p *dryRunProcess) Definition() contract.ProcessDefinition {
	return contract.ProcessDefinition{
		Identity: contract.Identity{
			Name:        "Patch release dry run",
			Description: "Calculate the next v0.0.x version without creating a release.",
		},
		ID:               "go-infra-dry-run",
		InputPreamble:    "Choose a go-infra release process and review its fixed GitHub action.",
		InputSubmitLabel: "Review GitHub action",
		Notice: &contract.Notice{
			Title:   "Dry run does not create a release.",
			Message: "The fixed patch-release workflow runs on main with dry-run enabled.",
		},
	}
}

func (p *dryRunProcess) InputForm(*releaseinput.Set) any { return nil }

func (p *dryRunProcess) Prepare(ctx context.Context, inputFormResult any) (*contract.StateSnapshot, error) {
	if inputFormResult != nil {
		panic("go-infra dry run received an input value")
	}
	return prepareGoInfra(ctx, p.github, goInfraPlanInput{
		Action: goInfraActionManualDispatch, DispatchMode: goInfraDispatchModeDryRun,
	})
}

func (p *dryRunProcess) Validate(snapshot *contract.StateSnapshot) error {
	return validateGoInfraSnapshot(snapshot, func(input goInfraPlanInput) bool {
		return input.Action == goInfraActionManualDispatch &&
			input.DispatchMode == goInfraDispatchModeDryRun
	})
}

func (p *dryRunProcess) Load(snapshot *contract.StateSnapshot) (contract.Run, error) {
	return loadGoInfraRun(p.github, snapshot)
}

type publishProcess struct{ goInfraProcessBase }

func (p *publishProcess) Definition() contract.ProcessDefinition {
	return contract.ProcessDefinition{
		Identity: contract.Identity{
			Name:        "Publish patch release",
			Description: "Run the workflow on main and create the next patch release.",
		},
		ID:               "go-infra-publish",
		InputPreamble:    "Choose a go-infra release process and review its fixed GitHub action.",
		InputSubmitLabel: "Review GitHub action",
		Notice: &contract.Notice{
			Title:   "Publishing requires confirmation.",
			Message: "The fixed patch-release workflow runs on main and can create the next release.",
		},
	}
}

func (p *publishProcess) InputForm(*releaseinput.Set) any { return nil }

func (p *publishProcess) Prepare(ctx context.Context, inputFormResult any) (*contract.StateSnapshot, error) {
	if inputFormResult != nil {
		panic("go-infra publish received an input value")
	}
	return prepareGoInfra(ctx, p.github, goInfraPlanInput{
		Action: goInfraActionManualDispatch, DispatchMode: goInfraDispatchModePublish,
	})
}

func (p *publishProcess) Validate(snapshot *contract.StateSnapshot) error {
	return validateGoInfraSnapshot(snapshot, func(input goInfraPlanInput) bool {
		return input.Action == goInfraActionManualDispatch &&
			input.DispatchMode == goInfraDispatchModePublish
	})
}

func (p *publishProcess) Load(snapshot *contract.StateSnapshot) (contract.Run, error) {
	return loadGoInfraRun(p.github, snapshot)
}

func prepareGoInfra(
	ctx context.Context,
	github GitHubService,
	input goInfraPlanInput,
) (*contract.StateSnapshot, error) {
	if err := validateGoInfraConfiguration(github); err != nil {
		return nil, err
	}
	normalized, pullRequestNumber, err := normalizeGoInfraPlanInput(input)
	if err != nil {
		return nil, errors.Join(err, releaseinput.ErrInvalidInput)
	}
	state := goInfraSnapshotState{SchemaVersion: goInfraStateSchema, UpdatedAt: time.Now().UTC()}
	if normalized.Action == goInfraActionReleaseOnMerge {
		pullRequest, err := github.GetPullRequest(ctx, pullRequestNumber)
		if err != nil {
			return nil, fmt.Errorf("validate go-infra pull request: %w", err)
		}
		if err := validateGoInfraPullRequest(pullRequest, pullRequestNumber); err != nil {
			return nil, err
		}
		state.PullRequest = &pullRequest
	}
	return snapshot.Encode(normalized, state)
}

var (
	_ contract.ProcessGroup = (*goInfraProcessGroup)(nil)
	_ contract.Process      = (*releaseOnMergeProcess)(nil)
	_ contract.Process      = (*dryRunProcess)(nil)
	_ contract.Process      = (*publishProcess)(nil)
)
