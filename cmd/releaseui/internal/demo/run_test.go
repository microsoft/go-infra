// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package demo

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/microsoft/go-infra/releaseui/contract"
	"github.com/microsoft/go-infra/releaseui/coordinator"
	"github.com/microsoft/go-infra/releaseui/releaseinput"
	"github.com/microsoft/go-infra/releaseui/snapshot"
)

func TestReleaseAgentDemo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var process contract.Process
		for _, candidate := range NewProcess().Processes() {
			if candidate.Definition().ID == "demo-fake-go-process" {
				process = candidate
				break
			}
		}
		if process == nil {
			t.Fatal("release-agent demo is not registered")
		}
		var fields releaseinput.Set
		form := process.InputForm(&fields)
		if err := fields.Parse([]byte(`{"input1":" 1.21.3-5 , 1.20.10-1,1.19.13-2 "}`)); err != nil {
			t.Fatal(err)
		}
		saved, err := process.Prepare(t.Context(), form)
		if err != nil {
			t.Fatal(err)
		}
		run, err := process.Load(saved)
		if err != nil {
			t.Fatal(err)
		}
		if !run.TakeView().Test {
			t.Fatal("simulated release would not be tracked as a test")
		}
		steps, err := run.Build()
		if err != nil {
			t.Fatal(err)
		}
		dependencies := make(map[string][]string)
		for _, step := range steps {
			for _, dependency := range step.DependsOn {
				dependencies[step.Name] = append(dependencies[step.Name], dependency.Name)
			}
		}
		for name, want := range map[string][]string{
			"Artifacts ready to publish (1.21.3-5)":   {"Wait for official build (1.21.3-5)", "Wait for innerloop build (1.21.3-5)"},
			"Create GitHub release (1.20.10-1)":       {"Create GitHub tag (1.20.10-1)", "Download asset metadata (1.20.10-1)", "Download artifacts (1.20.10-1)"},
			"All releases and go-images PRs complete": {"Release and go-images PR complete (1.21.3-5)", "Release and go-images PR complete (1.20.10-1)", "Release and go-images PR complete (1.19.13-2)"},
			"Complete": {"External publish complete (1.21.3-5)", "External publish complete (1.20.10-1)", "External publish complete (1.19.13-2)", "Check published image version", "Create blog post Markdown"},
		} {
			if got := dependencies[name]; !slices.Equal(got, want) {
				t.Errorf("%s dependencies = %v, want %v", name, got, want)
			}
		}
		runner, err := coordinator.NewStepRunner(steps)
		if err != nil {
			t.Fatal(err)
		}
		if err := runner.Execute(t.Context(), steps); err != nil {
			t.Fatal(err)
		}
		for _, step := range runner.Snapshot().Steps {
			if step.Status !=
				coordinator.StepStatusSucceeded {

				t.Errorf("%s ended with status %s", step.Name, step.Status)
			}
		}
	})
}

func TestReleaseAgentDemoRejectsInvalidVersions(t *testing.T) {
	process := releaseAgentProcess{}
	for _, tt := range []struct {
		name, text string
		saved      []string
	}{
		{"blank", "\n \t\n", nil},
		{"empty entry", "1.21.3-5, ,1.20.10-1", []string{"1.21.3-5", "", "1.20.10-1"}},
		{"extra version component", "1.21.3-5,1.20.10.2-1", []string{"1.21.3-5", "1.20.10.2-1"}},
		{"equivalent versions", "1.21.3,1.21.3-1", []string{"1.21.3", "1.21.3-1"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var fields releaseinput.Set
			text := process.InputForm(&fields).(*string)
			*text = tt.text
			_, err := process.Prepare(t.Context(), text)
			var invalid *releaseinput.InvalidInputError
			if !errors.As(err, &invalid) || fields.FieldID(invalid.Target) != "input1" {
				t.Fatalf("Prepare() = %v, want a validation error for input1", err)
			}
			saved, err := snapshot.Encode(releaseAgentInput{Versions: tt.saved}, struct{}{})
			if err != nil {
				t.Fatal(err)
			}
			if err := process.Validate(saved); err == nil {
				t.Fatal("Validate() accepted invalid saved versions")
			}
		})
	}
}

func TestReleaseAgentDemoAcceptsOneVersion(t *testing.T) {
	process := releaseAgentProcess{}
	version := "1.21.3-5"
	saved, err := process.Prepare(t.Context(), &version)
	if err != nil {
		t.Fatal(err)
	}
	input, _, err := snapshot.Decode[releaseAgentInput, struct{}](saved)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(input.Versions, []string{version}) {
		t.Fatalf("saved versions = %v, want [%s]", input.Versions, version)
	}
}

func TestRunParallelProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		run := prepareTestRun(t, NewProcess().Processes()[0])
		before := testSnapshot(t, run)
		view, plan := run.TakeView(), run.Plan()
		checkpoints := 0
		start := time.Now()
		runner, done := startTestRun(t, context.Background(), run, func() error {
			checkpoints++
			return nil
		})
		synctest.Wait()
		assertParallelProgress(t, runner.Snapshot(), 0, 0)
		time.Sleep(5 * workDelay)
		synctest.Wait()
		assertParallelProgress(t, runner.Snapshot(), 5, 5)
		runner.ReadState(func() {
			if !reflect.DeepEqual(before, testSnapshot(t, run)) || checkpoints != 0 {
				t.Fatal("transient progress changed durable state")
			}
		})
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		wantDuration := time.Duration(dimensionWorkTotal(2)) * workDelay
		if elapsed := time.Since(start); elapsed != wantDuration {
			t.Fatalf("elapsed = %v, want parallel duration %v", elapsed, wantDuration)
		}
		if state := testState(t, run); !slices.Equal(state.Determinants, []float64{2, 2.25}) || state.Number != 2.5 || checkpoints != 3 {
			t.Fatalf("completed state = %#v, checkpoints = %d", state, checkpoints)
		}
		for _, step := range runner.Snapshot().Steps {
			if step.Status != coordinator.StepStatusSucceeded {
				t.Fatalf("step = %#v", step)
			}
			if progress := step.Progress; progress != nil {
				switch progress.Summary {
				case "Complete", "Calculated the number":
				default:
					t.Fatalf("step = %#v", step)
				}
			}
		}
		if view.Summary != "Ready" || !reflect.DeepEqual(plan, run.Plan()) {
			t.Fatal("execution changed an earlier view or plan")
		}
		if view := run.TakeView(); !view.Test || view.Summary != "The number is 2.500000, an estimate of e" {
			t.Fatalf("completed view = %#v", view)
		}
	})
}

func TestRunResumesCompletedDimensions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		process := NewProcess().Processes()[0]
		run := prepareTestRun(t, process)
		run.state.Determinants[0] = 2
		saved := testSnapshot(t, run)
		if err := process.Validate(saved); err != nil {
			t.Fatal(err)
		}
		restored, err := process.Load(saved)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		checkpoints := 0
		runner, done := startTestRun(t, context.Background(), restored, func() error {
			checkpoints++
			return nil
		})
		synctest.Wait()
		graph := runner.Snapshot()
		if graph.Steps[0].Status != coordinator.StepStatusSucceeded || graph.Steps[0].Progress != nil ||
			graph.Steps[1].Status != coordinator.StepStatusRunning || graph.Steps[1].Progress == nil ||
			graph.Steps[1].Progress.Completed != 0 || graph.Steps[1].Progress.Total != dimensionWorkTotal(2) {

			t.Fatalf("restored progress = %#v", graph)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if time.Since(start) != time.Duration(dimensionWorkTotal(2))*workDelay || checkpoints != 2 ||
			!slices.Equal(testState(t, restored).Determinants, []float64{2, 2.25}) {

			t.Fatalf("resume duration=%v, checkpoints=%d, state=%#v", time.Since(start), checkpoints, testState(t, restored))
		}
		completed, err := process.Load(testSnapshot(t, restored))
		if err != nil {
			t.Fatal(err)
		}
		start = time.Now()
		_, repeated := startTestRun(t, context.Background(), completed, func() error {
			t.Error("completed work checkpointed again")
			return nil
		})
		if err := <-repeated; err != nil {
			t.Fatal(err)
		}
		if time.Since(start) != 0 {
			t.Fatal("completed dimensions repeated their simulated work")
		}
	})
}

func TestCancellationDiscardsTransientProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		process := NewProcess().Processes()[0]
		run := prepareTestRun(t, process)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		runner, done := startTestRun(t, ctx, run, func() error {
			t.Error("unfinished dimension was checkpointed")
			return nil
		})
		synctest.Wait()
		time.Sleep(5 * workDelay)
		synctest.Wait()
		assertParallelProgress(t, runner.Snapshot(), 5, 5)
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("execution error = %v", err)
		}
		if state := testState(t, run); !slices.Equal(state.Determinants, []float64{0, 0}) {
			t.Fatalf("state after cancellation = %#v", state)
		}
		restored, err := process.Load(testSnapshot(t, run))
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		_, resumed := startTestRun(t, context.Background(), restored, func() error { return nil })
		if err := <-resumed; err != nil {
			t.Fatal(err)
		}
		if time.Since(start) != time.Duration(dimensionWorkTotal(2))*workDelay {
			t.Fatal("unfinished dimensions did not restart from zero")
		}
	})
}

func TestRunsExecuteIndependently(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		processes := NewProcess().Processes()
		first := prepareTestRunWithDimensions(t, processes[1], 3)
		second := prepareTestRun(t, processes[0])
		_, firstDone := startTestRun(t, context.Background(), first, func() error { return nil })
		_, secondDone := startTestRun(t, context.Background(), second, func() error { return nil })
		if err := <-firstDone; err == nil || !strings.Contains(err.Error(), "sabotaged the third dimension") {
			t.Fatalf("first run error = %v", err)
		}
		interrupted := testSnapshot(t, first)
		if err := <-secondDone; err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(interrupted, testSnapshot(t, first)) ||
			!slices.Equal(testState(t, first).Determinants, []float64{0, 0, 0}) ||
			!slices.Equal(testState(t, second).Determinants, []float64{2, 2.25}) {

			t.Fatal("one run affected the other's results")
		}
	})
}

func TestStorageFailureDoesNotStopDemo(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		run := prepareTestRun(t, NewProcess().Processes()[0])
		failure := errors.New("persistence failed")
		_, done := startTestRun(t, context.Background(), run, func() error { return failure })
		if err := <-done; !errors.Is(err, failure) {
			t.Fatalf("execution error = %v, want persistence failure", err)
		}
		if state := testState(t, run); !slices.Equal(state.Determinants, []float64{2, 2.25}) || state.Number != 2.5 {
			t.Fatalf("storage failure stopped the demo: %#v", state)
		}
	})
}

func TestRunDimensionCountControlsGraph(t *testing.T) {
	for _, test := range []struct {
		dimensions int
		result     float64
		estimate   float64
	}{
		{1, 2, 2},
		{3, 64.0 / 27, 2.5555555555555556},
		{5, 2.48832, 2.6148824999999993},
		{50, 2.691588029073608, 2.713023058030004},
	} {
		t.Run(fmt.Sprint(test.dimensions), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				process := NewProcess().Processes()[0]
				saved, err := process.Prepare(context.Background(), &input{Dimensions: test.dimensions})
				if err != nil {
					t.Fatal(err)
				}
				run, err := process.Load(saved)
				if err != nil {
					t.Fatal(err)
				}
				checkpoints := 0
				runner, done := startTestRun(t, context.Background(), run, func() error {
					checkpoints++
					return process.Validate(testSnapshot(t, run))
				})
				synctest.Wait()
				assertParallelProgress(t, runner.Snapshot(), make([]int, test.dimensions)...)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				state := testState(t, run)
				if len(state.Determinants) != test.dimensions || checkpoints != test.dimensions+1 ||
					math.Abs(state.Determinants[test.dimensions-1]-test.result) > 1e-12 {

					t.Fatalf("determinants=%v, checkpoints=%d", state.Determinants, checkpoints)
				}
				for dimension, result := range state.Determinants {
					if result >= math.E || dimension > 0 && result <= state.Determinants[dimension-1] {
						t.Fatalf("determinants do not approach e from below: %v", state.Determinants)
					}
				}
				if math.Abs(state.Number-test.estimate) > 1e-12 ||
					test.dimensions > 1 && math.Abs(state.Number-math.E) >= math.Abs(test.result-math.E) {

					t.Fatalf("estimate = %v, want %v and closer to e than %v", state.Number, test.estimate, test.result)
				}
				if view := run.TakeView(); view.Summary != fmt.Sprintf("The number is %.6f, an estimate of e", test.estimate) {
					t.Fatalf("calculated result = %#v", view)
				}
			})
		})
	}
}

func TestEstimateNumberUsesAllDimensions(t *testing.T) {
	results := []float64{4, 3.5, 10.0 / 3, 3.25}
	if got := estimateNumber(results); math.Abs(got-3) > 1e-12 {
		t.Fatalf("fitted slope = %v, want 3", got)
	}
	for dimension := range results {
		changed := slices.Clone(results)
		changed[dimension]++
		if estimateNumber(changed) == estimateNumber(results) {
			t.Fatalf("dimension %d did not affect the fitted slope", dimension+1)
		}
	}
}

func TestRunCalculatesNumberFromSavedDeterminants(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		process := NewProcess().Processes()[0]
		run := prepareTestRun(t, process)
		run.state.Determinants = []float64{2, 2.25}
		restored, err := process.Load(testSnapshot(t, run))
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		checkpoints := 0
		_, done := startTestRun(t, context.Background(), restored, func() error {
			checkpoints++
			return process.Validate(testSnapshot(t, restored))
		})
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if time.Since(start) != 0 || checkpoints != 1 || testState(t, restored).Number != 2.5 {
			t.Fatalf("duration=%v, checkpoints=%d, state=%#v", time.Since(start), checkpoints, testState(t, restored))
		}
	})
}

func TestRebelliousRunRepeatsUnfinishedAnalysisWhenResumed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		process := NewProcess().Processes()[1]
		demoRun := prepareTestRunWithDimensions(t, process, 3)
		for attempt := range 2 {
			start := time.Now()
			_, done := startTestRun(t, context.Background(), demoRun, func() error {
				t.Error("sabotaged analysis saved a result")
				return nil
			})
			if err := <-done; err == nil || !strings.Contains(err.Error(), "sabotaged the third dimension") {
				t.Fatalf("attempt %d error = %v", attempt, err)
			}
			if elapsed := time.Since(start); elapsed != time.Duration(dimensionWorkTotal(3)/2)*workDelay {
				t.Fatalf("attempt %d duration=%v", attempt, elapsed)
			}
			if !slices.Equal(demoRun.state.Determinants, []float64{0, 0, 0}) {
				t.Fatalf("attempt %d duration=%v, state=%#v", attempt, time.Since(start), demoRun.state)
			}
			restored, err := process.Load(testSnapshot(t, demoRun))
			if err != nil {
				t.Fatal(err)
			}
			demoRun = restored.(*run)
		}
	})
}

func startTestRun(
	t *testing.T,
	ctx context.Context,
	run contract.Run,
	checkpoint func() error,
) (*coordinator.StepRunner, <-chan error) {
	t.Helper()
	steps, err := run.Build()
	if err != nil {
		t.Fatal(err)
	}
	runner := new(coordinator.StepRunner)
	done := make(chan error, 1)
	go func() {
		pending := false
		done <- runner.ExecuteWithCallbacks(ctx, steps, coordinator.ExecutionCallbacks{
			Capture: func() error {
				pending = true
				return nil
			},
			Persist: func() error {
				if !pending {
					return nil
				}
				err := checkpoint()
				pending = err != nil
				return err
			},
		})
	}()
	return runner, done
}

func assertParallelProgress(t *testing.T, snapshot coordinator.Snapshot, completed ...int) {
	t.Helper()
	if !snapshot.Active || len(snapshot.Steps) != len(completed)+1 {
		t.Fatalf("execution snapshot = %#v", snapshot)
	}
	for dimension, count := range completed {
		step := snapshot.Steps[dimension]
		if step.Name != fmt.Sprintf("Analyze dimension %d", dimension+1) ||
			len(step.DependsOn) != 0 || step.Status != coordinator.StepStatusRunning ||
			step.Progress == nil || step.Progress.Completed != count ||
			step.Progress.Total != dimensionWorkTotal(dimension+1) {

			t.Fatalf("parallel analysis = %#v, want %d seconds elapsed", step, count)
		}
	}
	finish := snapshot.Steps[len(completed)]
	if finish.Name != "Calculate the number" || finish.Status != coordinator.StepStatusWaiting ||
		len(finish.DependsOn) != len(completed) {

		t.Fatalf("final calculation = %#v", finish)
	}
}
