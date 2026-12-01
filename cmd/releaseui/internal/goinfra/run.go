// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package goinfra

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/microsoft/go-infra/releaseui/contract"
	"github.com/microsoft/go-infra/releaseui/coordinator"
	"github.com/microsoft/go-infra/releaseui/snapshot"
)

const (
	goInfraStateSchema = 1
)

type goInfraSnapshotState struct {
	SchemaVersion int          `json:"schemaVersion"`
	PullRequest   *PullRequest `json:"pullRequest,omitempty"`
	WorkflowRun   *WorkflowRun `json:"workflowRun,omitempty"`
	UpdatedAt     time.Time    `json:"updatedAt"`
}

type goInfraRun struct {
	github GitHubService
	input  goInfraPlanInput
	state  goInfraSnapshotState
}

func loadGoInfraRun(
	github GitHubService,
	snapshot *contract.StateSnapshot,
) (contract.Run, error) {
	input, state, err := decodeGoInfraSnapshot(snapshot)
	if err != nil {
		return nil, err
	}
	return &goInfraRun{github: github, input: input, state: state}, nil
}

func (r *goInfraRun) TakeSnapshot() (*contract.StateSnapshot, error) {
	return snapshot.Encode(r.input, r.state)
}

func (r *goInfraRun) TakeView() *contract.RunView {
	view := &contract.RunView{
		Test: goInfraProcessIsTest(r.input), Summary: "Ready",
		Detail: goInfraProcessName(r.input),
	}
	if r.state.WorkflowRun == nil {
		return view
	}
	run := r.state.WorkflowRun
	view.Summary = "GitHub workflow is queued"
	view.Detail = fmt.Sprintf("Waiting for run %d to start", run.ID)
	switch run.Status {
	case "in_progress":
		view.Summary = "GitHub workflow is running"
		view.Detail = fmt.Sprintf("Run %d is in progress", run.ID)
	case "completed":
		view.Summary = "GitHub workflow completed"
		view.Detail = fmt.Sprintf("Run %d completed with conclusion %s", run.ID, run.Conclusion)
	}
	return view
}

func (r *goInfraRun) Plan() *contract.Plan {
	plan := &contract.Plan{Subtitle: "GitHub action · 1 step", ExecutionButtonLabel: "Run GitHub action"}
	switch r.input.Action {
	case goInfraActionReleaseOnMerge:
		plan.ExecutionButtonLabel = "Apply release-on-merge"
		plan.Facts = []contract.PlanFact{
			{Label: "Repository", Value: Owner + "/" + Repository},
			{
				Label: "Pull request", Value: "#" + r.input.PullRequest,
				Detail: fmt.Sprintf(`<a href="%s" target="_blank" rel="noreferrer">Open pull request</a>`, r.state.PullRequest.URL),
			},
			{Label: "Action", Value: "Add release-on-merge label"},
		}
	case goInfraActionManualDispatch:
		plan.Subtitle = "GitHub workflow · 2 steps"
		plan.Facts = []contract.PlanFact{
			{Label: "Repository", Value: Owner + "/" + Repository},
			{Label: "Workflow", Value: WorkflowFile},
			{Label: "Branch", Value: DefaultRef},
			{Label: "Dry run", Value: strconv.FormatBool(r.input.DispatchMode == goInfraDispatchModeDryRun)},
		}
		if r.input.DispatchMode == goInfraDispatchModeDryRun {
			plan.ExecutionButtonLabel = "Run patch release dry run"
		} else {
			plan.ExecutionButtonLabel = "Publish patch release"
		}
	}
	return plan
}

func (r *goInfraRun) Build() ([]*coordinator.Step, error) {
	if err := validateGoInfraConfiguration(r.github); err != nil {
		return nil, err
	}
	input := r.input
	state := r.state
	if input.Action == goInfraActionReleaseOnMerge {
		action := func(ctx context.Context, _ coordinator.StepControl) error {
			_, err := r.github.AddReleaseOnMergeLabel(ctx, state.PullRequest.Number, state.PullRequest.HeadSHA)
			return err
		}
		return []*coordinator.Step{goInfraProcessStep(input, action)}, nil
	}
	if input.Action != goInfraActionManualDispatch {
		return nil, fmt.Errorf("unsupported go-infra action %q", input.Action)
	}
	dispatch := goInfraProcessStep(input, func(ctx context.Context, ctl coordinator.StepControl) error {
		var known bool
		ctl.Read(func() { known = r.state.WorkflowRun != nil })
		if known {
			return nil
		}
		run, err := r.github.DispatchPatchRelease(ctx, input.DispatchMode == goInfraDispatchModeDryRun)
		if err != nil {
			return err
		}
		return errors.Join(r.updateWorkflowRun(ctl, run), ctx.Err())
	})
	monitor := dispatch.Then(
		"Monitor patch-release workflow",
		goInfraWorkflowTimeout,
		func(ctx context.Context, ctl coordinator.StepControl) error {
			var saved WorkflowRun
			ctl.Read(func() { saved = *r.state.WorkflowRun })
			reportProgress := func(run WorkflowRun) {
				ctl.ReportProgress(coordinator.StepProgress{
					Summary: "GitHub workflow " + run.Status,
					Detail:  fmt.Sprintf("Run %d: %s", run.ID, run.Conclusion), RunURL: run.URL,
				})
			}
			reportProgress(saved)
			if saved.Status == "completed" {
				if saved.Conclusion == "success" {
					return nil
				}
				err := fmt.Errorf("saved workflow run completed with conclusion %q", saved.Conclusion)
				if saved.Conclusion == "cancelled" {
					return errors.Join(coordinator.ErrCanceled, err)
				}
				return err
			}
			completed, err := r.github.PollWorkflowRun(ctx, saved.ID, func(run WorkflowRun) error {
				if run.ID != saved.ID || run.URL != saved.URL || run.HeadSHA != saved.HeadSHA {
					return errors.New("workflow read does not match the saved run")
				}
				reportProgress(run)
				return errors.Join(r.updateWorkflowRun(ctl, run), ctx.Err())
			})
			if err != nil && completed.Status == "completed" && completed.Conclusion == "cancelled" {
				return errors.Join(coordinator.ErrCanceled, err)
			}
			return err
		},
	)
	return monitor.TransitiveDependencies()
}

func (r *goInfraRun) updateWorkflowRun(ctl coordinator.StepControl, run WorkflowRun) error {
	if err := validateGoInfraWorkflowRun(&run); err != nil {
		return err
	}
	ctl.Update(func() {
		r.state.WorkflowRun = &run
		r.state.UpdatedAt = time.Now().UTC()
	})
	return nil
}

func validateGoInfraSnapshot(
	snapshot *contract.StateSnapshot, match func(goInfraPlanInput) bool,
) error {
	input, state, err := decodeGoInfraSnapshot(snapshot)
	if err != nil {
		return err
	}
	if !match(input) {
		return errors.New("go-infra snapshot belongs to a different process")
	}
	return validateGoInfraState(input, state)
}

func decodeGoInfraSnapshot(saved *contract.StateSnapshot) (goInfraPlanInput, goInfraSnapshotState, error) {
	input, state, err := snapshot.Decode[goInfraPlanInput, goInfraSnapshotState](saved)
	if err != nil {
		return goInfraPlanInput{}, goInfraSnapshotState{}, fmt.Errorf("decode go-infra snapshot: %w", err)
	}
	if state.SchemaVersion != goInfraStateSchema {
		return goInfraPlanInput{}, goInfraSnapshotState{}, fmt.Errorf("unsupported go-infra state schema %d", state.SchemaVersion)
	}
	return input, state, nil
}

func validateGoInfraState(input goInfraPlanInput, state goInfraSnapshotState) error {
	normalized, pullRequestNumber, err := normalizeGoInfraPlanInput(input)
	if err != nil || normalized != input {
		return errors.New("go-infra process input is invalid")
	}
	switch input.Action {
	case goInfraActionReleaseOnMerge:
		if state.PullRequest == nil {
			return errors.New("release-on-merge plan has no pull request")
		}
		if err := validateGoInfraPullRequest(*state.PullRequest, pullRequestNumber); err != nil {
			return err
		}
		if state.WorkflowRun != nil {
			return errors.New("release-on-merge plan contains a workflow run")
		}
	case goInfraActionManualDispatch:
		if state.PullRequest != nil {
			return errors.New("manual-dispatch plan contains a pull request")
		}
		if state.WorkflowRun != nil {
			if err := validateGoInfraWorkflowRun(state.WorkflowRun); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unsupported go-infra action %q", input.Action)
	}
	return nil
}

func validateGoInfraConfiguration(github GitHubService) error {
	if github == nil {
		return errors.New("go-infra integration is incomplete")
	}
	return nil
}

func goInfraProcessIsTest(input goInfraPlanInput) bool {
	return input.Action == goInfraActionManualDispatch && input.DispatchMode == goInfraDispatchModeDryRun
}

func goInfraProcessName(input goInfraPlanInput) string {
	if input.Action == goInfraActionReleaseOnMerge {
		return "Release on merge"
	}
	if input.DispatchMode == goInfraDispatchModeDryRun {
		return "Patch release dry run"
	}
	return "Publish patch release"
}

func goInfraProcessStep(input goInfraPlanInput, action coordinator.StepFunc) *coordinator.Step {
	name := "Apply release-on-merge label"
	timeout := goInfraLabelTimeout
	if input.Action == goInfraActionManualDispatch {
		timeout = goInfraWorkflowTimeout
		if input.DispatchMode == goInfraDispatchModeDryRun {
			name = "Dispatch patch-release dry run"
		} else {
			name = "Dispatch patch release"
		}
	}
	return coordinator.NewRootStep(name, timeout, action)
}

var _ contract.Run = (*goInfraRun)(nil)
