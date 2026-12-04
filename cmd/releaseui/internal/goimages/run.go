// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package goimages

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/microsoft/go-infra/releaseui/contract"
	"github.com/microsoft/go-infra/releaseui/coordinator"
	"github.com/microsoft/go-infra/releaseui/snapshot"
)

const (
	goImagesPipelineOrg     = "dnceng"
	goImagesPipelineProject = "internal"
	goImagesStateSchema     = 1
)

type goImagesSnapshotState struct {
	SchemaVersion  int             `json:"schemaVersion"`
	Document       Document        `json:"document"`
	Source         Source          `json:"source"`
	RollbackSource *RollbackSource `json:"rollbackSource,omitempty"`
	Workflow       State           `json:"workflow"`
	UpdatedAt      time.Time       `json:"updatedAt"`
}

type goImagesRun struct {
	service ProcessService
	input   PlanInput
	state   goImagesSnapshotState
}

func loadGoImagesRun(
	service ProcessService,
	snapshot *contract.StateSnapshot,
) (contract.Run, error) {
	input, state, err := decodeGoImagesSnapshot(snapshot)
	if err != nil {
		return nil, err
	}
	return &goImagesRun{service: service, input: input, state: state}, nil
}

func (r *goImagesRun) TakeSnapshot() (*contract.StateSnapshot, error) {
	return snapshot.Encode(r.input, r.state)
}

func (r *goImagesRun) TakeView() *contract.RunView {
	view := &contract.RunView{
		Test: r.input.Mode == ModeTest, Summary: "Ready",
		Detail: modeName(r.input.Mode),
	}
	if r.state.Workflow.BuildID != "" {
		view.Summary = "Azure DevOps pipeline is running"
		view.Detail = "Build " + r.state.Workflow.BuildID
	}
	if r.state.Workflow.Complete {
		view.Summary = "Azure DevOps pipeline completed"
		view.Detail = "Build " + r.state.Workflow.BuildID + " finished with result " + r.state.Workflow.Result
	}
	return view
}

func (r *goImagesRun) Plan() *contract.Plan {
	parameters, err := PipelineParameters(r.input.Mode, r.input.SourceBuildID)
	if err != nil {
		panic(err)
	}
	return goImagesPlan(r.input, r.state.Source, r.state.RollbackSource, parameters)
}

func (r *goImagesRun) Build() ([]*coordinator.Step, error) {
	if err := validateGoImagesConfiguration(r.service); err != nil {
		return nil, err
	}
	input, state := &r.state.Document.Input, &r.state.Workflow
	if !sourceCommitPattern.MatchString(input.SourceVersion) {
		return nil, fmt.Errorf("invalid go-images source commit %q", input.SourceVersion)
	}
	parameters, err := PipelineParameters(input.Mode, input.SourceBuildID)
	if err != nil {
		return nil, err
	}
	if err := ValidateState(input, state); err != nil {
		return nil, err
	}
	service, err := r.service.NewRunService(goImagesRunRequest(r.state))
	if err != nil {
		return nil, fmt.Errorf("create go-images execution service: %w", err)
	}

	verifyMirror := coordinator.NewRootStep(
		"Verify go-images commit is mirrored internally",
		internalMirrorTimeout,
		func(ctx context.Context, ctl coordinator.StepControl) error {
			var verified bool
			ctl.Read(func() { verified = state.VerifiedMirroredCommit == input.SourceVersion })
			if verified {
				return nil
			}
			if err := service.PollMirror(ctx, ctl, input.SourceVersion); err != nil {
				return err
			}
			ctl.Update(func() {
				state.VerifiedMirroredCommit = input.SourceVersion
				r.state.UpdatedAt = time.Now().UTC()
			})
			return ctx.Err()
		},
	)
	queue := verifyMirror.Then(
		"🚀 Queue go-images release",
		shortTimeout,
		func(ctx context.Context, ctl coordinator.StepControl) error {
			var saved State
			ctl.Read(func() { saved = *state })
			if saved.BuildID != "" {
				return nil
			}
			if !saved.QueueAttempted {
				ctl.Update(func() {
					state.QueueAttempted = true
					r.state.UpdatedAt = time.Now().UTC()
				})
			}
			if err := ctl.EnsurePersisted(); err != nil {
				return err
			}
			buildID, err := service.QueuePipeline(ctx, parameters)
			if err != nil {
				return err
			}
			ctl.Update(func() {
				state.BuildID = buildID
				r.state.UpdatedAt = time.Now().UTC()
			})
			return ctx.Err()
		},
	)
	wait := queue.Then(
		"⌚ Wait for go-images release",
		officialPipelineTimeout,
		func(ctx context.Context, ctl coordinator.StepControl) error {
			var saved State
			ctl.Read(func() { saved = *state })
			ctl.ReportProgress(coordinator.StepProgress{
				Summary: "Build " + saved.BuildID,
				RunURL:  pipelineRunURL(saved.BuildID),
			})
			if saved.Complete {
				if saved.Result == "succeeded" {
					return nil
				}
				return &PipelineResultError{Result: saved.Result, Err: fmt.Errorf("saved pipeline result: %s", saved.Result)}
			}
			err := service.PollPipeline(ctx, ctl, saved.BuildID)
			result := "succeeded"
			if err != nil {
				var terminal *PipelineResultError
				if !errors.As(err, &terminal) {
					return err
				}
				result = terminal.Result
			}
			ctl.Update(func() {
				state.Complete = true
				state.Result = result
				r.state.UpdatedAt = time.Now().UTC()
			})
			return errors.Join(err, ctx.Err())
		},
	)
	return wait.TransitiveDependencies()
}

func validateGoImagesSnapshot(
	mode Mode, snapshot *contract.StateSnapshot,
) error {
	input, state, err := decodeGoImagesSnapshot(snapshot)
	if err != nil {
		return err
	}
	if input.Mode != mode {
		return errors.New("go-images snapshot belongs to a different process")
	}
	return validateGoImagesState(input, state)
}

func goImagesRunRequest(state goImagesSnapshotState) RunRequest {
	input := state.Document.Input
	return RunRequest{
		Mode: input.Mode, SessionID: state.Document.ID, ExecutionDigest: state.Document.ExecutionDigest,
		Versions: append([]string(nil), input.Versions...), SourceBuildID: input.SourceBuildID,
		SourceVersion: state.Source.Commit, PreviousQueueAttempt: state.Workflow.QueueAttempted,
	}
}

func pipelineRunURL(buildID string) string {
	return fmt.Sprintf("https://dev.azure.com/%s/%s/_build/results?buildId=%s",
		goImagesPipelineOrg, goImagesPipelineProject, buildID)
}

func decodeGoImagesSnapshot(saved *contract.StateSnapshot) (PlanInput, goImagesSnapshotState, error) {
	input, state, err := snapshot.Decode[PlanInput, goImagesSnapshotState](saved)
	if err != nil {
		return PlanInput{}, goImagesSnapshotState{}, fmt.Errorf("decode go-images snapshot: %w", err)
	}
	if state.SchemaVersion != goImagesStateSchema {
		return PlanInput{}, goImagesSnapshotState{}, fmt.Errorf("unsupported go-images state schema %d", state.SchemaVersion)
	}
	return input, state, nil
}

func validateGoImagesState(input PlanInput, state goImagesSnapshotState) error {
	normalized, err := normalizePlanInput(input)
	if err != nil || normalized != input {
		return errors.New("go-images process input is invalid")
	}
	if err := state.Document.Validate(); err != nil {
		return fmt.Errorf("validate go-images document: %w", err)
	}
	if err := validateCurrentSource(state.Source); err != nil {
		return err
	}
	if input.Mode != state.Document.Input.Mode || input.SourceBuildID != state.Document.Input.SourceBuildID {
		return errors.New("go-images input does not match its document")
	}
	if err := validateGoImagesRollbackState(input, state); err != nil {
		return err
	}
	if err := ValidateState(&state.Document.Input, &state.Workflow); err != nil {
		return fmt.Errorf("validate go-images workflow state: %w", err)
	}
	return nil
}

func validateGoImagesRollbackState(input PlanInput, state goImagesSnapshotState) error {
	if input.Mode != ModeRollback {
		if state.RollbackSource != nil {
			return errors.New("non-rollback go-images process has a rollback source")
		}
		return nil
	}
	buildID, _ := strconv.Atoi(input.SourceBuildID)
	if state.RollbackSource == nil || state.RollbackSource.BuildID != buildID ||
		!strings.HasPrefix(state.RollbackSource.URL, "https://") ||
		!reflect.DeepEqual(state.RollbackSource.Versions, state.Document.Input.Versions) {

		return errors.New("go-images rollback source does not match its document")
	}
	return nil
}

func validateGoImagesConfiguration(service ProcessService) error {
	if service == nil {
		return errors.New("go-images service is unavailable")
	}
	return nil
}

func modeName(mode Mode) string {
	switch mode {
	case ModeNormal:
		return "Normal release"
	case ModeRollback:
		return "Rollback / republish"
	case ModeTest:
		return "Test release"
	default:
		return string(mode)
	}
}

var _ contract.Run = (*goImagesRun)(nil)
