// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package goinfra

import (
	"context"
	"testing"

	"github.com/microsoft/go-infra/releaseui/coordinator"
	"github.com/microsoft/go-infra/releaseui/snapshot"
)

func TestLoadResumesKnownWorkflowRunWithoutDispatchingAgain(t *testing.T) {
	queued := testGoInfraWorkflowRun("queued", "")
	github := &fakeGoInfraGitHub{
		workflowRun: queued,
		workflowUpdates: []GoInfraWorkflowRun{
			testGoInfraWorkflowRun("completed", "success"),
		},
	}
	process := NewProcess(github.integration()).Processes()[1]
	saved, err := process.Prepare(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	input, state, err := decodeGoInfraSnapshot(saved)
	if err != nil {
		t.Fatal(err)
	}
	state.WorkflowRun = &queued
	saved, err = snapshot.Encode(input, state)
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
	if err := (&coordinator.StepRunner{}).Execute(context.Background(), steps); err != nil {
		t.Fatal(err)
	}
	stats := github.stats()
	if len(stats.dispatches) != 0 || stats.runReads != 1 {
		t.Fatalf("stats = %#v", stats)
	}
}
