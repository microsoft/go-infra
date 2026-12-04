// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package demostore_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/microsoft/go-infra/releaseui/contract"
	"github.com/microsoft/go-infra/releaseui/coordinator"
	"github.com/microsoft/go-infra/releaseui/demostore"
	"github.com/microsoft/go-infra/releaseui/runstore"
)

func TestStoreRoundTrip(t *testing.T) {
	ctx := context.Background()
	var store demostore.Store
	now := time.Now().UTC().Add(-time.Hour)
	run, err := runstore.NewState("demo", &contract.StateSnapshot{
		Input: json.RawMessage(`{"input":1}`), State: json.RawMessage(`{"value":1}`),
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	run.Started = true
	view := &runstore.View{
		ProcessID: run.ProcessID, Digest: run.Digest, Name: "Demo", Status: runstore.StatusRunning,
		UpdatedAt: now, Graph: coordinator.Snapshot{Steps: []coordinator.StepSnapshot{
			{Name: "Step", Status: coordinator.StepStatusWaiting},
		}},
	}
	record, err := store.Create(ctx, "Demo", run, view)
	if err != nil {
		t.Fatal(err)
	}
	if err := runstore.ValidateRecord(record); err != nil {
		t.Fatal(err)
	}
	if !record.Run.UpdatedAt.Equal(record.UpdatedAt) || !run.UpdatedAt.Equal(now) {
		t.Fatalf("create timestamps: checkpoint %v, record %v, input %v", record.Run.UpdatedAt, record.UpdatedAt, run.UpdatedAt)
	}
	run.Snapshot.State[9] = '2'
	view.Name = "changed"
	record.Run.Snapshot.State[9] = '3'
	stored, err := store.Get(ctx, record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if string(stored.Run.Snapshot.State) != `{"value":1}` {
		t.Fatalf("stored state = %s", stored.Run.Snapshot.State)
	}
	published, err := store.GetView(ctx, record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if published.View.Name != "Demo" || published.URL != "" {
		t.Fatalf("published view = %#v", published)
	}
	published.View.Name = "changed again"
	stored.Run.Complete = true
	stored.Run.Result = string(runstore.StatusSucceeded)
	stored.Run.UpdatedAt = time.Time{}
	published.View.Status = runstore.StatusSucceeded
	updated, err := store.Update(ctx, record, stored.Run, published.View)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Revision != 2 || updated.Run.Result != string(runstore.StatusSucceeded) {
		t.Fatalf("updated record = %#v", updated)
	}
	if !updated.Run.UpdatedAt.Equal(updated.UpdatedAt) || !stored.Run.UpdatedAt.IsZero() {
		t.Fatalf("update timestamps: checkpoint %v, record %v, input %v", updated.Run.UpdatedAt, updated.UpdatedAt, stored.Run.UpdatedAt)
	}
	if _, err := store.Update(ctx, record, stored.Run, published.View); !errors.Is(err, runstore.ErrConflict) {
		t.Fatalf("stale update error = %v", err)
	}
	views, err := store.QueryViews(ctx, false, 1)
	if err != nil || len(views) != 1 || views[0].Revision != 2 || views[0].View.Status != runstore.StatusSucceeded {
		t.Fatalf("views = %#v, error = %v", views, err)
	}
	if !views[0].View.UpdatedAt.Equal(now) {
		t.Fatalf("published view timestamp = %v, want %v", views[0].View.UpdatedAt, now)
	}
	published.View.UpdatedAt = now.Add(-time.Hour)
	published.View.Status = runstore.StatusRunning
	newer, err := store.Create(ctx, "Newer demo", run, published.View)
	if err != nil {
		t.Fatal(err)
	}
	views, err = store.QueryViews(ctx, false, 1)
	if err != nil || len(views) != 1 || views[0].ID != newer.ID {
		t.Fatalf("limited query did not return the newest save: %#v, error = %v", views, err)
	}
	closed, err := store.QueryViews(ctx, true, 1)
	if err != nil || len(closed) != 0 {
		t.Fatalf("closed views = %#v, error = %v", closed, err)
	}
	var freshStore demostore.Store
	fresh, err := freshStore.QueryViews(ctx, false, 1)
	if err != nil || len(fresh) != 0 {
		t.Fatalf("fresh store views = %#v, error = %v", fresh, err)
	}
}

func TestStoreRejectsMismatchedView(t *testing.T) {
	now := time.Now().UTC()
	run, err := runstore.NewState("demo", &contract.StateSnapshot{
		Input: json.RawMessage(`{}`), State: json.RawMessage(`{}`),
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	run.Started = true
	view := &runstore.View{
		ProcessID: run.ProcessID, Digest: "different", Name: "Demo", Status: runstore.StatusRunning,
		UpdatedAt: now, Graph: coordinator.Snapshot{Steps: []coordinator.StepSnapshot{
			{Name: "Step", Status: coordinator.StepStatusWaiting},
		}},
	}
	var store demostore.Store
	if _, err := store.Create(context.Background(), "Demo", run, view); err == nil {
		t.Fatal("accepted a view for a different checkpoint")
	}
}
