// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

// Package goimages implements the Go-images release processes and their external operations.
package goimages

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

const goImagesPipelineName = "microsoft-go-images (official)"

// PlanInput is the browser-controlled input for a go-images release.
type PlanInput struct {
	Mode          Mode   `json:"mode"`
	SourceBuildID string `json:"sourceBuildId,omitempty"`
}

type rollbackInput struct {
	SourceBuildID int
}

// Source is the exact current microsoft/main source selected entirely by the process.
type Source struct {
	Branch   string   `json:"branch"`
	Commit   string   `json:"commit"`
	Versions []string `json:"versions,omitempty"`
}

// ProcessService is the Azure behavior required by the Go-images release process.
type ProcessService interface {
	Preflight(context.Context) (string, error)
	ResolveCurrentSource(context.Context) (Source, error)
	ValidateRollback(context.Context, int) (RollbackSource, error)
	NewRunService(RunRequest) (RunService, error)
}

// RunRequest binds one real run to a confirmed durable plan.
type RunRequest struct {
	Mode                 Mode
	SessionID            string
	ExecutionDigest      string
	Versions             []string
	SourceBuildID        string
	SourceVersion        string
	PreviousQueueAttempt bool
}

type goImagesProcessGroup struct {
	service ProcessService
}

// NewProcess creates the Go-images release process group.
func NewProcess(service ProcessService) contract.ProcessGroup {
	return &goImagesProcessGroup{service: service}
}

func (g *goImagesProcessGroup) Processes() []contract.Process {
	return []contract.Process{
		&normalProcess{goImagesProcessBase{service: g.service}},
		&rollbackProcess{goImagesProcessBase{service: g.service}},
		&testProcess{goImagesProcessBase{service: g.service}},
	}
}

func (g *goImagesProcessGroup) Identity() *contract.Identity {
	return &contract.Identity{
		Name: "Go images", Mark: "GI",
		Description:      "Build, sign, publish, test, or republish the Microsoft build of Go container images.",
		DocumentationURL: "https://github.com/microsoft/go-lab/tree/main/docs/release#golang-toolset-images",
	}
}

type goImagesProcessBase struct {
	service ProcessService
}

func (p goImagesProcessBase) Preflight(ctx context.Context) (warning error, blocking error) {
	if err := validateGoImagesConfiguration(p.service); err != nil {
		return nil, err
	}
	_, err := p.service.Preflight(ctx)
	return nil, err
}

type normalProcess struct{ goImagesProcessBase }

func (p *normalProcess) Definition() contract.ProcessDefinition {
	return contract.ProcessDefinition{
		Identity: contract.Identity{
			Name:        "Normal release",
			Description: "Build current microsoft/main and publish to public/. All parameters are locked.",
		},
		ID:               "go-images-normal",
		InputPreamble:    "Choose a Go-images release process and review its fixed Azure DevOps request.",
		InputSubmitLabel: "Prepare release",
		Notice: &contract.Notice{
			Title:   "Normal release is locked.",
			Message: "Current main, current-build artifacts, and public/ are selected server-side.",
		},
	}
}

func (p *normalProcess) InputForm(*releaseinput.Set) any { return nil }

func (p *normalProcess) Prepare(ctx context.Context, inputFormResult any) (*contract.StateSnapshot, error) {
	if inputFormResult != nil {
		panic("go-images release without inputs received an input value")
	}
	return prepareGoImages(ctx, p.service, PlanInput{Mode: ModeNormal})
}

func (p *normalProcess) Validate(snapshot *contract.StateSnapshot) error {
	return validateGoImagesSnapshot(ModeNormal, snapshot)
}

func (p *normalProcess) Load(snapshot *contract.StateSnapshot) (contract.Run, error) {
	return loadGoImagesRun(p.service, snapshot)
}

type rollbackProcess struct{ goImagesProcessBase }

func (p *rollbackProcess) Definition() contract.ProcessDefinition {
	return contract.ProcessDefinition{
		Identity: contract.Identity{
			Name:        "Rollback / republish",
			Description: "Republish artifacts from one successful pipeline 1023 build to public/.",
		},
		ID:               "go-images-rollback",
		InputPreamble:    "Choose a Go-images release process and review its fixed Azure DevOps request.",
		InputSubmitLabel: "Prepare release",
		Notice: &contract.Notice{
			Title:   "Only the source build is editable.",
			Message: "The server locks current main and public/, then validates the selected build.",
		},
	}
}

func (p *rollbackProcess) InputForm(inputs *releaseinput.Set) any {
	result := new(rollbackInput)
	inputs.PositiveIntVar(&result.SourceBuildID, releaseinput.FieldOptions{
		Label: "Source build ID", Placeholder: "3034159",
		Description: "The server verifies that this is a successful pipeline 1023 run which produced its own artifacts.",
	})
	return result
}

func (p *rollbackProcess) Prepare(ctx context.Context, inputFormResult any) (*contract.StateSnapshot, error) {
	input, ok := inputFormResult.(*rollbackInput)
	if !ok || input == nil {
		panic("go-images rollback received an unexpected input type")
	}
	return prepareGoImages(ctx, p.service, PlanInput{
		Mode: ModeRollback, SourceBuildID: strconv.Itoa(input.SourceBuildID),
	})
}

func (p *rollbackProcess) Validate(snapshot *contract.StateSnapshot) error {
	return validateGoImagesSnapshot(ModeRollback, snapshot)
}

func (p *rollbackProcess) Load(snapshot *contract.StateSnapshot) (contract.Run, error) {
	return loadGoImagesRun(p.service, snapshot)
}

type testProcess struct{ goImagesProcessBase }

func (p *testProcess) Definition() contract.ProcessDefinition {
	return contract.ProcessDefinition{
		Identity: contract.Identity{
			Name:        "Test release",
			Description: "Build current microsoft/main and publish only under the dev/ prefix.",
		},
		ID:               "go-images-test",
		InputPreamble:    "Choose a Go-images release process and review its fixed Azure DevOps request.",
		InputSubmitLabel: "Prepare release",
		Notice: &contract.Notice{
			Title:   "Test release is locked to dev/.",
			Message: "This queues an official build that can use build agents and signing resources. It publishes only to dev/.",
		},
	}
}

func (p *testProcess) InputForm(*releaseinput.Set) any { return nil }

func (p *testProcess) Prepare(ctx context.Context, inputFormResult any) (*contract.StateSnapshot, error) {
	if inputFormResult != nil {
		panic("go-images release without inputs received an input value")
	}
	return prepareGoImages(ctx, p.service, PlanInput{Mode: ModeTest})
}

func (p *testProcess) Validate(snapshot *contract.StateSnapshot) error {
	return validateGoImagesSnapshot(ModeTest, snapshot)
}

func (p *testProcess) Load(snapshot *contract.StateSnapshot) (contract.Run, error) {
	return loadGoImagesRun(p.service, snapshot)
}

func prepareGoImages(
	ctx context.Context,
	service ProcessService,
	input PlanInput,
) (*contract.StateSnapshot, error) {
	if err := validateGoImagesConfiguration(service); err != nil {
		return nil, err
	}
	normalized, err := normalizePlanInput(input)
	if err != nil {
		return nil, errors.Join(err, releaseinput.ErrInvalidInput)
	}
	if _, err := service.Preflight(ctx); err != nil {
		return nil, fmt.Errorf("azure preflight failed: %w", err)
	}
	source, err := service.ResolveCurrentSource(ctx)
	if err != nil {
		return nil, fmt.Errorf("resolve current microsoft/main: %w", err)
	}
	if err := validateCurrentSource(source); err != nil {
		return nil, err
	}
	source.Versions, err = normalizeResolvedVersions(source.Versions)
	if err != nil {
		return nil, err
	}
	versions := append([]string(nil), source.Versions...)
	var rollbackSource *RollbackSource
	if normalized.Mode == ModeRollback {
		buildID, _ := strconv.Atoi(normalized.SourceBuildID)
		validated, err := service.ValidateRollback(ctx, buildID)
		if err != nil {
			return nil, fmt.Errorf("validate rollback source: %w", err)
		}
		if validated.BuildID != buildID {
			return nil, errors.New("rollback validation returned a different build")
		}
		validated.Versions, err = normalizeResolvedVersions(validated.Versions)
		if err != nil {
			return nil, err
		}
		rollbackSource = &validated
		versions = append([]string(nil), validated.Versions...)
	}
	workflowInput := &Input{
		Versions: versions, Mode: normalized.Mode, SourceVersion: source.Commit,
		SourceBuildID: normalized.SourceBuildID,
	}
	workflowState, err := NewState(workflowInput)
	if err != nil {
		return nil, fmt.Errorf("create go-images state: %w", err)
	}
	document, err := NewDocument(workflowInput, workflowState, time.Now())
	if err != nil {
		return nil, fmt.Errorf("create durable release session: %w", err)
	}
	state := goImagesSnapshotState{
		SchemaVersion: goImagesStateSchema,
		Document:      *document, Source: source, RollbackSource: rollbackSource,
		Workflow: *workflowState, UpdatedAt: time.Now().UTC(),
	}
	return snapshot.Encode(normalized, state)
}

var (
	_ contract.ProcessGroup = (*goImagesProcessGroup)(nil)
	_ contract.Process      = (*normalProcess)(nil)
	_ contract.Process      = (*rollbackProcess)(nil)
	_ contract.Process      = (*testProcess)(nil)
)
