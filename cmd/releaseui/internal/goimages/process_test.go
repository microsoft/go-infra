// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package goimages

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/microsoft/go-infra/releaseui/contract"
	"github.com/microsoft/go-infra/releaseui/coordinator"
	"github.com/microsoft/go-infra/releaseui/snapshot"
)

const processTestCommit = "0123456789abcdef0123456789abcdef01234567"

type fakeProcessService struct {
	runService RunService
}

type recordingProcessService struct {
	fakeProcessService
	request *RunRequest
}

type observingProcessService struct {
	fakeProcessService
	fakeService
	request RunRequest
}

func (s *observingProcessService) NewRunService(request RunRequest) (RunService, error) {
	s.request = request
	return &s.fakeService, nil
}

func (fakeProcessService) Preflight(context.Context) (string, error) {
	return "ready", nil
}

func (fakeProcessService) ResolveCurrentSource(context.Context) (Source, error) {
	return Source{
		Branch: SourceBranch, Commit: processTestCommit,
		Versions: []string{"1.25.1-1"},
	}, nil
}

func (fakeProcessService) ValidateRollback(context.Context, int) (RollbackSource, error) {
	return RollbackSource{}, errors.New("unexpected rollback validation")
}

func (s fakeProcessService) NewRunService(RunRequest) (RunService, error) {
	if s.runService != nil {
		return s.runService, nil
	}
	return &fakeService{}, nil
}

func (service *recordingProcessService) NewRunService(request RunRequest) (RunService, error) {
	service.request = &request
	return &fakeService{}, nil
}

func newWorkflowTestRun(t *testing.T, input *Input, state *State, service RunService) *goImagesRun {
	t.Helper()
	initial, err := NewState(input)
	if err != nil {
		t.Fatal(err)
	}
	document, err := NewDocument(input, initial, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if state != nil {
		initial = state
	}
	return &goImagesRun{
		service: fakeProcessService{runService: service},
		input:   PlanInput{Mode: input.Mode, SourceBuildID: input.SourceBuildID},
		state: goImagesSnapshotState{
			SchemaVersion: goImagesStateSchema, Document: *document,
			Source:   Source{Branch: SourceBranch, Commit: input.SourceVersion, Versions: input.Versions},
			Workflow: *initial, UpdatedAt: document.CreatedAt,
		},
	}
}

func TestProcessGroupBuildsConcreteNormalRelease(t *testing.T) {
	group := NewProcess(fakeProcessService{})
	processes := group.Processes()
	if len(processes) != 3 || processes[0].Definition().ID != "go-images-normal" {
		t.Fatalf("processes = %#v", processes)
	}
	process := processes[0]
	snapshot, err := process.Prepare(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	run, err := process.Load(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	before := testSnapshot(t, run)
	plan := run.Plan()
	steps, err := run.Build()
	if err != nil {
		t.Fatal(err)
	}
	after := testSnapshot(t, run)
	if plan == nil || plan.ExecutionButtonLabel != "Run production release" || len(steps) == 0 {
		t.Fatalf("plan = %#v, steps = %d", plan, len(steps))
	}
	if string(before.Input) != string(after.Input) || string(before.State) != string(after.State) {
		t.Fatal("Plan or Build changed the run state")
	}
	if view := run.TakeView(); view.Test || view.Summary != "Ready" {
		t.Fatalf("view = %#v", view)
	}
}

func TestPrepareAndPlanOnlyInitializeDomainState(t *testing.T) {
	for _, test := range []struct {
		mode  Mode
		index int
	}{
		{mode: ModeNormal, index: 0},
		{mode: ModeTest, index: 2},
	} {
		t.Run(string(test.mode), func(t *testing.T) {
			service := new(recordingProcessService)
			process := NewProcess(service).Processes()[test.index]
			snapshot, err := process.Prepare(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			_, state, err := decodeGoImagesSnapshot(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			initial, err := NewState(&state.Document.Input)
			if err != nil {
				t.Fatal(err)
			}
			if state.Workflow != *initial {
				t.Fatalf("preparation changed the initial workflow state: %#v", state.Workflow)
			}
			run, err := process.Load(snapshot)
			if err != nil {
				t.Fatal(err)
			}
			before := testSnapshot(t, run)
			plan := run.Plan()
			if plan == nil || plan.Subtitle == "" || service.request != nil {
				t.Fatalf("planning constructed an execution service or lost its description: %#v", plan)
			}
			after := testSnapshot(t, run)
			if string(before.Input) != string(after.Input) || string(before.State) != string(after.State) {
				t.Fatal("planning changed the process checkpoint")
			}
			steps, err := run.Build()
			if err != nil {
				t.Fatal(err)
			}
			if service.request == nil || len(steps) != 3 {
				t.Fatalf("the graph builder did not construct the expected graph: %d steps", len(steps))
			}
		})
	}
}

func TestProcessBuildUsesDocumentExecutionIdentity(t *testing.T) {
	service := new(recordingProcessService)
	process := NewProcess(service).Processes()[0]
	snapshot, err := process.Prepare(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, state, err := decodeGoImagesSnapshot(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	run, err := process.Load(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := run.Build(); err != nil {
		t.Fatal(err)
	}
	if service.request == nil || service.request.SessionID != state.Document.ID ||
		service.request.ExecutionDigest != state.Document.ExecutionDigest ||
		!digestPattern.MatchString(service.request.ExecutionDigest) {

		t.Fatalf("run request = %#v, document = %#v", service.request, state.Document)
	}
}

func TestTestReleaseGraphConstructionDoesNotReadExternalRun(t *testing.T) {
	service := &observingProcessService{fakeService: fakeService{status: coordinator.StepStatusCanceled}}
	process := NewProcess(service).Processes()[2]
	saved, err := process.Prepare(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	input, state, err := decodeGoImagesSnapshot(saved)
	if err != nil {
		t.Fatal(err)
	}
	state.Workflow.QueueAttempted = true
	state.Workflow.VerifiedMirroredCommit = state.Document.Input.SourceVersion
	state.Workflow.BuildID = "888"
	saved, err = snapshot.Encode(input, state)
	if err != nil {
		t.Fatal(err)
	}
	run, err := process.Load(saved)
	if err != nil {
		t.Fatal(err)
	}
	before := testSnapshot(t, run)
	steps, err := run.Build()
	if err != nil {
		t.Fatal(err)
	}
	after := testSnapshot(t, run)
	if len(steps) != 3 || service.polls != 0 || service.mirrors != 0 || service.queues != 0 || service.request.Mode != ModeTest ||
		service.request.SessionID != state.Document.ID || service.request.ExecutionDigest != state.Document.ExecutionDigest {

		t.Fatalf("graph construction contacted a provider: %#v", service)
	}
	if string(before.Input) != string(after.Input) || string(before.State) != string(after.State) {
		t.Fatal("read-only graph observation changed the saved run state")
	}
}

func testSnapshot(t *testing.T, run contract.Run) *contract.StateSnapshot {
	t.Helper()
	snapshot, err := run.TakeSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

func TestWaitStepLinksToItsPipelineRunWithoutPolledProgress(t *testing.T) {
	process := NewProcess(fakeProcessService{}).Processes()[2]
	savedSnapshot, err := process.Prepare(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	input, state, err := decodeGoImagesSnapshot(savedSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	state.Workflow.VerifiedMirroredCommit = state.Document.Input.SourceVersion
	state.Workflow.QueueAttempted = true
	state.Workflow.BuildID = "888"
	for _, complete := range []bool{false, true} {
		state.Workflow.Complete = complete
		if complete {
			state.Workflow.Result = "succeeded"
		}
		saved, err := snapshot.Encode(input, state)
		if err != nil {
			t.Fatal(err)
		}
		run, err := process.Load(saved)
		if err != nil {
			t.Fatal(err)
		}
		steps, err := run.Build()
		if err != nil {
			t.Fatal(err)
		}
		runner, err := coordinator.NewStepRunner(steps)
		if err != nil {
			t.Fatal(err)
		}
		if err := runner.ExecuteWithCallbacks(t.Context(), steps, coordinator.ExecutionCallbacks{}); err != nil {
			t.Fatal(err)
		}
		graph := runner.Snapshot()
		wait := graph.Steps[len(graph.Steps)-1]
		if wait.Progress == nil || wait.Progress.RunURL != "https://dev.azure.com/dnceng/internal/_build/results?buildId=888" {
			t.Fatalf("wait step progress = %#v", wait.Progress)
		}
	}
}

var _ contract.ProcessGroup = NewProcess(fakeProcessService{})
