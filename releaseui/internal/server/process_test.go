// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microsoft/go-infra/releaseui/contract"
	"github.com/microsoft/go-infra/releaseui/coordinator"
	"github.com/microsoft/go-infra/releaseui/internal/localserver"
	"github.com/microsoft/go-infra/releaseui/internal/processrun"
	"github.com/microsoft/go-infra/releaseui/releaseinput"
	"github.com/microsoft/go-infra/releaseui/runstore"
)

func exampleProcess() *fakeProcess {
	process := &fakeProcess{
		definition: testProcessDefinition("example"),
		plan: &contract.Plan{
			Subtitle: "Run example", ExecutionButtonLabel: "Run example",
			Facts: []contract.PlanFact{{Label: "Value", Value: "fixed", Detail: "More information"}},
		},
		view: &contract.RunView{Summary: "Ready"},
	}
	process.prepare = func(context.Context, any) (*contract.StateSnapshot, error) {
		return &contract.StateSnapshot{
			Input: json.RawMessage(`{}`), State: json.RawMessage(`{"value":"fixed"}`),
		}, nil
	}
	process.build = func(
		_ *fakeReleaseRun,
	) ([]*coordinator.Step, error) {
		return exampleProcessSteps(func(context.Context, coordinator.StepControl) error { return nil }), nil
	}
	return process
}

func exampleProcessSteps(action coordinator.StepFunc) []*coordinator.Step {
	return []*coordinator.Step{coordinator.NewRootStep("Run example", time.Minute, action)}
}

func TestProcessPageForms(t *testing.T) {
	process := exampleProcess()
	process.inputForm = func(inputs *releaseinput.Set) any {
		value := new(int)
		inputs.PositiveIntVar(value, releaseinput.FieldOptions{Label: "Dimensions"})
		return value
	}
	prepare := process.prepare
	process.prepare = func(ctx context.Context, input any) (*contract.StateSnapshot, error) {
		value := input.(*int)
		if *value > 50 {
			return nil, releaseinput.NewInvalidInputError(value, "choose at most 50 dimensions")
		}
		return prepare(ctx, input)
	}
	process.build = func(*fakeReleaseRun) ([]*coordinator.Step, error) {
		noop := func(context.Context, coordinator.StepControl) error { return nil }
		build := coordinator.NewRootStep("Build <example>", time.Minute, noop)
		test := coordinator.NewRootStep("Test", time.Minute, noop)
		publish := coordinator.NewRootStep("Publish", time.Minute, noop)
		publish.DependsOn = []*coordinator.Step{build, test}
		return []*coordinator.Step{build, test, publish}, nil
	}
	store := newMemoryProcessRunStore()
	ui := newTestUIWithProcess(t, process, WithReleaseRunStore(store))
	post := func(body, origin string, status int) *httptest.ResponseRecorder {
		t.Helper()
		request := authenticatedRequest(t, ui.server, http.MethodPost, "/processes/example", body)
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Origin", origin)
		response := httptest.NewRecorder()
		ui.server.Handler().ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("status = %d, want %d; body = %s", response.Code, status, response.Body)
		}
		return response
	}
	const origin = "http://localhost"
	post("action=prepare&input1=12", "http://other.example", http.StatusForbidden)
	invalid := post("action=prepare&input1=51", origin, http.StatusBadRequest).Body.String()
	for _, text := range []string{`value="51"`, `aria-invalid="true" autofocus`, `id="error-input1"`, "choose at most 50 dimensions"} {
		if !strings.Contains(invalid, text) {
			t.Errorf("invalid form is missing %q", text)
		}
	}
	valid := post("action=prepare&input1=12", origin, http.StatusOK).Body.String()
	if strings.Contains(valid, "Show successful steps") {
		t.Error("prepared page should not offer a successful-step filter")
	}
	if strings.Contains(valid, "0 / 3 complete") || strings.Contains(valid, `aria-label="Completed steps"`) || strings.Contains(valid, `data-events=`) {
		t.Error("prepared page should not show execution progress")
	}
	for _, text := range []string{
		`<release-dependency-graph hidden>`, `<div data-graph-steps>`,
		`value="12"`, `Requires: <a href="#step-1">Build &lt;example&gt;</a>, <a href="#step-2">Test</a>`,
		`<details class="run-confirmation">`, `<summary class="button button-danger">Run example</summary>`, `<span>Confirm run</span>`,
	} {
		if !strings.Contains(valid, text) {
			t.Errorf("prepared page is missing %q", text)
		}
	}
	plan, found := ui.server.runs.Current("example")
	if !found || !strings.Contains(valid, `name="digest" value="`+plan.PlanDigest+`"`) {
		t.Fatal("prepared page did not bind confirmation to the reviewed digest")
	}
	post("action=start&digest="+plan.PlanDigest, origin, http.StatusBadRequest)
	post("action=start&digest=stale&confirmed=yes", origin, http.StatusConflict)
	if store.count() != 0 {
		t.Fatal("an unconfirmed or stale form started execution")
	}
	started := post("action=start&digest="+plan.PlanDigest+"&confirmed=yes", origin, http.StatusSeeOther)
	if got := started.Header().Get("Location"); got != "/releases/1" {
		t.Fatalf("redirect = %q", got)
	}
}

func prepareExample(t *testing.T, server *Server) processrun.RunPlan {
	t.Helper()
	response := serveForm(t, server, "/processes/example", "action=prepare")
	if response.Code != http.StatusOK {
		t.Fatalf("prepare status = %d, body = %s", response.Code, response.Body.String())
	}
	plan, found := server.runs.Current("example")
	if !found {
		t.Fatal("no prepared plan")
	}
	return plan
}

func startExample(t *testing.T, server *Server, digest string) *httptest.ResponseRecorder {
	t.Helper()
	return serveForm(t, server, "/processes/example", "action=start&confirmed=yes&digest="+digest)
}

func TestProcessPlanIsReadBeforeBuildAndExecutionUsesFreshRun(t *testing.T) {
	store := newMemoryProcessRunStore()
	process := exampleProcess()
	var builds atomic.Int32
	var executed atomic.Bool
	process.build = func(
		run *fakeReleaseRun,
	) ([]*coordinator.Step, error) {
		builds.Add(1)
		return exampleProcessSteps(func(_ context.Context, ctl coordinator.StepControl) error {
			executed.Store(true)
			ctl.Update(func() {
				run.setState(json.RawMessage(`{"value":"executed"}`))
			})
			return nil
		}), nil
	}
	server, err := New(
		context.Background(),
		WithProcesses(newFakeProcessGroup(process)),
		WithReleaseRunStore(store),
	)
	if err != nil {
		t.Fatal(err)
	}
	plan := prepareExample(t, server)
	if plan.Plan == nil || plan.Plan.Subtitle != "Run example" || builds.Load() != 1 {
		t.Fatalf("plan = %#v, builds = %d", plan.Plan, builds.Load())
	}
	response := startExample(t, server, plan.PlanDigest)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("start status = %d, body = %s", response.Code, response.Body.String())
	}
	if got := response.Header().Get("Location"); got != "/releases/1" {
		t.Fatalf("start location = %q", got)
	}
	store.waitForCompleted(t, 1)
	if !executed.Load() || builds.Load() != 2 {
		t.Fatalf("executed = %v, builds = %d", executed.Load(), builds.Load())
	}
	persisted := store.latest(t)
	if !persisted.Complete || persisted.Result != string(runstore.StatusSucceeded) ||
		string(persisted.Snapshot.State) != `{"value":"executed"}` {

		t.Fatalf("persisted = %#v", persisted)
	}
}

func TestPreparationDistinguishesInputErrors(t *testing.T) {
	inputFailure := errors.Join(errors.New("choose at most 50 dimensions"), releaseinput.ErrInvalidInput)
	for _, test := range []struct {
		name   string
		source string
		err    error
		status int
	}{
		{name: "Prepare input error", source: "prepare", err: inputFailure, status: http.StatusBadRequest},
		{name: "Validate input error", source: "validate", err: inputFailure, status: http.StatusBadRequest},
		{name: "Parse input error", source: "parse", status: http.StatusBadRequest},
		{name: "Prepare service error", source: "prepare", err: errors.New("service unavailable"), status: http.StatusConflict},
		{name: "Validate state error", source: "validate", err: errors.New("inconsistent state"), status: http.StatusInternalServerError},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := newMemoryProcessRunStore()
			process := exampleProcess()
			if test.source == "prepare" {
				process.prepare = func(context.Context, any) (*contract.StateSnapshot, error) { return nil, test.err }
			}
			if test.source == "validate" {
				process.validate = func(*contract.StateSnapshot) error { return test.err }
			}
			if test.source == "parse" {
				process.inputForm = func(inputs *releaseinput.Set) any {
					value := new(int)
					inputs.PositiveIntVar(value, releaseinput.FieldOptions{Label: "Dimensions"})
					return value
				}
			}
			built := false
			process.build = func(*fakeReleaseRun) ([]*coordinator.Step, error) {
				built = true
				return exampleProcessSteps(func(context.Context, coordinator.StepControl) error { return nil }), nil
			}
			server, err := New(context.Background(), WithProcesses(newFakeProcessGroup(process)), WithReleaseRunStore(store))
			if err != nil {
				t.Fatal(err)
			}
			body := "action=prepare"
			if test.source == "parse" {
				body += "&input1=invalid"
			}
			response := serveForm(t, server, "/processes/example", body)
			html := response.Body.String()
			if response.Code != test.status || !strings.Contains(html, `role="alert"`) || built || store.count() != 0 {
				t.Fatalf("status=%d, body=%s, built=%v, records=%d", response.Code, html, built, store.count())
			}
			if test.err != nil && !strings.Contains(html, strings.Split(test.err.Error(), "\n")[0]) {
				t.Fatalf("error cause was lost: %s", html)
			}
		})
	}
}

func TestPreparationAssociatesInputErrors(t *testing.T) {
	for _, test := range []struct {
		name    string
		target  func(*[2]int) any
		inputID string
	}{
		{name: "registered", target: func(values *[2]int) any { return &values[1] }, inputID: "input2"},
		{name: "nil", target: func(*[2]int) any { return nil }},
		{name: "typed nil", target: func(*[2]int) any { return (*int)(nil) }},
		{name: "unregistered equal value", target: func(values *[2]int) any {
			value := values[1]
			return &value
		}},
		{name: "nonpointer", target: func(*[2]int) any { return []int{51} }},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := newMemoryProcessRunStore()
			process := exampleProcess()
			process.inputForm = func(inputs *releaseinput.Set) any {
				values := new([2]int)
				for index := range values {
					inputs.PositiveIntVar(&values[index], releaseinput.FieldOptions{Label: "Dimensions"})
				}
				return values
			}
			process.prepare = func(_ context.Context, input any) (*contract.StateSnapshot, error) {
				values := input.(*[2]int)
				if *values != [2]int{2, 51} {
					t.Fatalf("parsed values = %v", *values)
				}
				return nil, fmt.Errorf("prepare: %w", releaseinput.NewInvalidInputError(test.target(values), "choose at most 50 dimensions"))
			}
			server, err := New(context.Background(), WithProcesses(newFakeProcessGroup(process)), WithReleaseRunStore(store))
			if err != nil {
				t.Fatal(err)
			}
			response := serveForm(t, server, "/processes/example", "action=prepare&input1=2&input2=51")
			html := response.Body.String()
			if response.Code != http.StatusBadRequest || !strings.Contains(html, "prepare: choose at most 50 dimensions") ||
				strings.Contains(html, `id="error-input2"`) != (test.inputID == "input2") ||
				strings.Contains(html, `id="error-input1"`) || store.count() != 0 {

				t.Fatalf("status=%d, body=%s, records=%d", response.Code, html, store.count())
			}
		})
	}
}

func TestBlockingPreflightPreventsPreparation(t *testing.T) {
	store := newMemoryProcessRunStore()
	process := exampleProcess()
	process.preflight = func(context.Context) (error, error) {
		return nil, errors.New("not configured")
	}
	server, err := New(
		context.Background(),
		WithProcesses(newFakeProcessGroup(process)),
		WithReleaseRunStore(store),
	)
	if err != nil {
		t.Fatal(err)
	}

	response := serveForm(t, server, "/processes/example", "action=prepare")
	if response.Code != http.StatusPreconditionFailed || store.count() != 0 {
		t.Fatalf("prepare status = %d, records = %d", response.Code, store.count())
	}
}

func TestProcessRunCreationFailurePreventsExecution(t *testing.T) {
	store := newMemoryProcessRunStore()
	store.createErr = errors.New("tracking unavailable")
	process := exampleProcess()
	var executed atomic.Bool
	process.build = func(
		_ *fakeReleaseRun,
	) ([]*coordinator.Step, error) {
		return exampleProcessSteps(func(context.Context, coordinator.StepControl) error {
			executed.Store(true)
			return nil
		}), nil
	}
	server, err := New(
		context.Background(),
		WithProcesses(newFakeProcessGroup(process)),
		WithReleaseRunStore(store),
	)
	if err != nil {
		t.Fatal(err)
	}
	plan := prepareExample(t, server)
	response := startExample(t, server, plan.PlanDigest)
	if response.Code != http.StatusInternalServerError || executed.Load() || store.count() != 0 {
		t.Fatalf("status = %d, executed = %v, records = %d", response.Code, executed.Load(), store.count())
	}
}

func TestOpeningIncompleteProcessRunRequiresExplicitResume(t *testing.T) {
	store := newMemoryProcessRunStore()
	process := exampleProcess()
	var executed atomic.Bool
	process.build = func(
		_ *fakeReleaseRun,
	) ([]*coordinator.Step, error) {
		return exampleProcessSteps(func(context.Context, coordinator.StepControl) error {
			executed.Store(true)
			return nil
		}), nil
	}

	state := testProcessRun(t)
	state.Started = true
	record, err := store.Create(context.Background(), "Examples \u00b7 example", state, testStoredView(state, time.Now().UTC()))
	if err != nil {
		t.Fatal(err)
	}
	server, err := New(
		context.Background(),
		WithProcesses(newFakeProcessGroup(process)),
		WithReleaseRunStore(store),
	)
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(
		response,
		authenticatedRequest(
			t, server, http.MethodGet, "/releases/"+strconv.Itoa(record.ID), "",
		),
	)
	if response.Code != http.StatusOK {
		t.Fatalf("select status = %d, body = %s", response.Code, response.Body.String())
	}
	if executed.Load() {
		t.Fatal("opening a saved graph executed a step")
	}
	stored, err := store.Get(context.Background(), record.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Revision != record.Revision {
		t.Fatal("viewing the saved graph wrote a checkpoint")
	}
	resumed := serveForm(t, server, "/releases/"+strconv.Itoa(record.ID),
		fmt.Sprintf("digest=%s&confirmed=yes&revision=%d", state.Digest, record.Revision))
	if resumed.Code != http.StatusSeeOther {
		t.Fatalf("resume status = %d, body = %s", resumed.Code, resumed.Body.String())
	}
	store.waitForCompleted(t, 1)
	if !executed.Load() || store.latest(t).Result != string(runstore.StatusSucceeded) {
		t.Fatalf("executed = %v, run = %#v", executed.Load(), store.latest(t))
	}
}

type blockingResponseWriter struct {
	*httptest.ResponseRecorder
	entered chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (w *blockingResponseWriter) Write(data []byte) (int, error) {
	w.once.Do(func() { close(w.entered) })
	<-w.release
	return w.ResponseRecorder.Write(data)
}

func authenticatedRequest(t *testing.T, server *Server, method, path, body string) *http.Request {
	t.Helper()
	launch, err := server.LaunchURL("http://localhost")
	if err != nil {
		t.Fatal(err)
	}
	launchURL, err := url.Parse(launch)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(method, "http://localhost"+path, strings.NewReader(body))
	request.Header.Set("Origin", "http://localhost")
	request.AddCookie(&http.Cookie{
		Name: localserver.SessionCookieName, Value: launchURL.Query().Get("token"),
	})
	return request
}

func formRequest(t *testing.T, server *Server, path, body string) *http.Request {
	t.Helper()
	request := authenticatedRequest(t, server, http.MethodPost, path, body)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return request
}

func serveForm(t *testing.T, server *Server, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	server.Handler().ServeHTTP(response, formRequest(t, server, path, body))
	return response
}

func waitForSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatal("operation did not reach its synchronization point")
	}
}

func assertProcessReadResponsive(t *testing.T, server *Server, path string) <-chan struct{} {
	t.Helper()
	response := httptest.NewRecorder()
	request := authenticatedRequest(t, server, http.MethodGet, path, "")
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.Handler().ServeHTTP(response, request)
	}()
	select {
	case <-done:
		if response.Code != http.StatusOK {
			t.Errorf("GET %s: status = %d, body = %s", path, response.Code, response.Body.String())
		}
	case <-time.After(5 * time.Second):
		t.Errorf("GET %s waited for the blocked operation to finish", path)
	}
	return done
}

func TestProcessPageResponseDoesNotBlockOtherReads(t *testing.T) {
	process := exampleProcess()
	server, err := New(
		context.Background(), WithProcesses(newFakeProcessGroup(process)),
		WithReleaseRunStore(newMemoryProcessRunStore()),
	)
	if err != nil {
		t.Fatal(err)
	}
	prepareExample(t, server)
	release := make(chan struct{})
	writer := &blockingResponseWriter{
		ResponseRecorder: httptest.NewRecorder(),
		entered:          make(chan struct{}),
		release:          release,
	}
	request := authenticatedRequest(t, server, http.MethodGet, "/processes/example", "")
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.Handler().ServeHTTP(writer, request)
	}()
	var reader <-chan struct{}
	t.Cleanup(func() {
		close(release)
		<-done
		if reader != nil {
			<-reader
		}
	})
	waitForSignal(t, writer.entered)
	reader = assertProcessReadResponsive(t, server, "/processes/example")
}

func TestConcurrentPreparationKeepsPlansIndependent(t *testing.T) {
	one, two := exampleProcess(), exampleProcess()
	one.definition = testProcessDefinition("one")
	two.definition = testProcessDefinition("two")
	one.plan.Subtitle = "First process plan"
	two.plan.Subtitle = "Second process plan"
	server, err := New(
		context.Background(), WithProcesses(newFakeProcessGroup(one, two)),
		WithReleaseRunStore(newMemoryProcessRunStore()),
	)
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	writer := &blockingResponseWriter{
		ResponseRecorder: httptest.NewRecorder(),
		entered:          make(chan struct{}),
		release:          release,
	}
	first := formRequest(t, server, "/processes/one", "action=prepare")
	done := make(chan struct{})
	go func() {
		defer close(done)
		server.Handler().ServeHTTP(writer, first)
	}()
	t.Cleanup(func() { unblock(); <-done })
	waitForSignal(t, writer.entered)
	second := serveForm(t, server, "/processes/two", "action=prepare")
	if second.Code != http.StatusOK {
		t.Fatalf("second preparation: status = %d, body = %s", second.Code, second.Body.String())
	}
	unblock()
	<-done
	for processID, subtitle := range map[string]string{"one": one.plan.Subtitle, "two": two.plan.Subtitle} {
		response := httptest.NewRecorder()
		path := "/processes/" + processID
		server.Handler().ServeHTTP(response, authenticatedRequest(t, server, http.MethodGet, path, ""))
		if response.Code != http.StatusOK {
			t.Fatalf("%s plan: status = %d, body = %s", processID, response.Code, response.Body.String())
		}
		if !strings.Contains(response.Body.String(), subtitle) {
			t.Fatalf("%s page did not render %q", processID, subtitle)
		}
	}
}

func TestConfiguredProcessesCanRunConcurrently(t *testing.T) {
	entered := map[string]chan struct{}{"one": make(chan struct{}), "two": make(chan struct{})}
	release := map[string]chan struct{}{"one": make(chan struct{}), "two": make(chan struct{})}
	processes := make([]contract.Process, 0, 2)
	for _, processID := range []string{"one", "two"} {
		process := exampleProcess()
		process.definition = testProcessDefinition(processID)
		process.build = func(
			_ *fakeReleaseRun,
		) ([]*coordinator.Step, error) {
			return exampleProcessSteps(func(context.Context, coordinator.StepControl) error {
				close(entered[processID])
				<-release[processID]
				return nil
			}), nil
		}
		processes = append(processes, process)
	}
	store := newMemoryProcessRunStore()
	server, err := New(
		context.Background(), WithProcesses(newFakeProcessGroup(processes...)),
		WithReleaseRunStore(store),
	)
	if err != nil {
		t.Fatal(err)
	}
	var releaseOnce sync.Once
	releaseRuns := func() {
		releaseOnce.Do(func() {
			close(release["one"])
			close(release["two"])
		})
	}
	t.Cleanup(releaseRuns)

	for _, processID := range []string{"one", "two"} {
		path := "/processes/" + processID
		planResponse := serveForm(t, server, path, "action=prepare")
		if planResponse.Code != http.StatusOK {
			t.Fatalf("prepare %s: status = %d, body = %s", processID, planResponse.Code, planResponse.Body.String())
		}
		plan, found := server.runs.Current(processID)
		if !found {
			t.Fatalf("no prepared plan for %s", processID)
		}
		startResponse := serveForm(t, server, path, "action=start&confirmed=yes&digest="+plan.PlanDigest)
		if startResponse.Code != http.StatusSeeOther {
			t.Fatalf("start %s: status = %d, body = %s", processID, startResponse.Code, startResponse.Body.String())
		}
		waitForSignal(t, entered[processID])
	}

	releaseRuns()
	store.waitForCompleted(t, 2)
	records, err := store.Query(context.Background(), false, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 {
		t.Fatalf("record count = %d, want 2", len(records))
	}
	for _, record := range records {
		if want := "Examples \u00b7 " + record.Run.ProcessID; record.Title != want {
			t.Fatalf("record title = %q, want %q", record.Title, want)
		}
	}
}
