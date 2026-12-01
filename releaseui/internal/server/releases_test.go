// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/microsoft/go-infra/releaseui/contract"
	"github.com/microsoft/go-infra/releaseui/coordinator"
	"github.com/microsoft/go-infra/releaseui/internal/processrun"
	"github.com/microsoft/go-infra/releaseui/internal/webview"
	"github.com/microsoft/go-infra/releaseui/releaseinput"
	"github.com/microsoft/go-infra/releaseui/runstore"
)

type testUI struct {
	server *Server
	http   *httptest.Server
	client *http.Client
}

func newTestUI(t *testing.T, options ...Option) *testUI {
	t.Helper()
	return newTestUIWithProcess(t, exampleProcess(), options...)
}

func newTestUIWithProcess(t *testing.T, process contract.Process, options ...Option) *testUI {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	options = append([]Option{WithProcesses(newFakeProcessGroup(process))}, options...)
	server, err := New(ctx, options...)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	httpServer := httptest.NewTLSServer(server.Handler())
	jar, err := cookiejar.New(nil)
	if err != nil {
		httpServer.Close()
		cancel()
		t.Fatal(err)
	}
	client := httpServer.Client()
	client.Jar = jar
	launchURL, err := server.LaunchURL(httpServer.URL)
	if err != nil {
		httpServer.Close()
		cancel()
		t.Fatal(err)
	}
	response, err := client.Get(launchURL)
	if err != nil {
		httpServer.Close()
		cancel()
		t.Fatal(err)
	}
	closeResponse(t, response)
	t.Cleanup(func() { cancel(); httpServer.Close() })
	return &testUI{server: server, http: httpServer, client: client}
}

func TestOpenReleaseByIDOutsideRecentHistory(t *testing.T) {
	store := newMemoryProcessRunStore()
	run := testProcessRun(t)
	run.Started, run.Complete, run.Result = true, true, string(runstore.StatusSucceeded)
	now := time.Now()
	seedReleaseRecord(store, testReleaseRunRecord(42, run, true, now.Add(-time.Hour)))
	for i := range processrun.DashboardRecentLimit {
		seedReleaseRecord(store, testReleaseRunRecord(100+i, run, true, now))
	}
	ui := newTestUI(t, WithReleaseRunStore(store))
	if home := getReleasePage(t, ui, "/"); !strings.Contains(home, `href="/releases/open">Open by ID</a>`) {
		t.Fatal("dashboard top bar is missing Open by ID")
	}
	if dashboard := getReleasePage(t, ui, "/dashboard"); strings.Contains(dashboard, `href="/releases/42"`) {
		t.Fatal("older release unexpectedly appears on the dashboard")
	}
	if form := getReleasePage(t, ui, "/releases/open"); !strings.Contains(form, `action="/releases/open" method="get"`) ||
		!strings.Contains(form, `name="id"`) {

		t.Fatal("Open by ID page is missing the work item ID form")
	}

	response, err := ui.client.Get(ui.http.URL + "/releases/open?id=%2042%20")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK || response.Request.URL.Path != "/releases/42" ||
		!strings.Contains(string(body), "Run example") {

		t.Fatalf("opening ID 42 returned %d at %s, body = %s", response.StatusCode, response.Request.URL.Path, body)
	}
}

func TestOpenReleaseByIDRejectsInvalidInput(t *testing.T) {
	ui := newTestUI(t, WithReleaseRunStore(newMemoryProcessRunStore()))
	for _, id := range []string{"", "0", "abc", "99999999999999999999"} {
		t.Run(id, func(t *testing.T) {
			response, err := ui.client.Get(ui.http.URL + "/releases/open?id=" + id)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), `aria-invalid="true"`) ||
				!strings.Contains(string(body), `value="`+id+`"`) {

				t.Fatalf("invalid ID returned %d, body = %s", response.StatusCode, body)
			}
		})
	}
}

func TestPublishedViewRoutesDoNotLoadProcessOrCheckpoint(t *testing.T) {
	for _, foreign := range []bool{false, true} {
		t.Run(fmt.Sprint(foreign), func(t *testing.T) {
			state := testProcessRun(t)
			state.Started = true
			store := newMemoryProcessRunStore()
			seedReleaseRecord(store, testReleaseRunRecord(42, state, false, time.Now().UTC()))
			const stepURL = "https://example.invalid/runs/888"
			store.views[42].Graph.Steps[0].Progress = &coordinator.StepProgress{RunURL: stepURL}
			if foreign {
				store.views[42].ProcessID = "foreign-project"
			}
			store.records[42].Run = nil
			store.getErr = errors.New("checkpoint cannot be decoded by this version")
			process := exampleProcess()
			process.preflight = func(context.Context) (error, error) { t.Error("viewer called preflight"); return nil, nil }
			process.build = func(*fakeReleaseRun) ([]*coordinator.Step, error) {
				t.Error("viewer built an executable graph")
				return nil, errors.New("forbidden")
			}
			ui := newTestUIWithProcess(t, process, WithReleaseRunStore(store))
			body := getReleasePage(t, ui, "/releases/42")
			if !strings.Contains(body, "Run example") || strings.Contains(body, "Live progress") ||
				strings.Contains(body, "Resume release") == foreign {

				t.Fatalf("unexpected published page: %s", body)
			}
			if strings.Count(body, `href="`+stepURL+`"`) != 1 || !strings.Contains(body, ">Open external run</a>") {
				t.Fatal("expected exactly one link to the step's external run")
			}
			if store.records[42].Revision != 1 || ui.server.runs.Running("example") {
				t.Fatal("reading published data changed execution state")
			}
		})
	}
}

func TestReleasePageDefaultsSuccessfulStepsFilter(t *testing.T) {
	for _, test := range []struct {
		name   string
		status runstore.Status
		step   coordinator.StepStatus
		show   bool
	}{
		{"complete success", runstore.StatusSucceeded, coordinator.StepStatusSucceeded, true},
		{"success with incomplete steps", runstore.StatusSucceeded, coordinator.StepStatusWaiting, false},
		{"complete failure", runstore.StatusFailed, coordinator.StepStatusFailed, false},
		{"running", runstore.StatusRunning, coordinator.StepStatusWaiting, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := newMemoryProcessRunStore()
			run := testProcessRun(t)
			run.Started = true
			if test.status != runstore.StatusRunning {
				run.Complete, run.Result = true, string(test.status)
			}
			seedReleaseRecord(store, testReleaseRunRecord(42, run, false, time.Now()))
			store.views[42].Graph.Steps[0].Status = test.step
			ui := newTestUI(t, WithReleaseRunStore(store))
			body := getReleasePage(t, ui, "/releases/42")
			filter := `<input type="checkbox" autocomplete="off"`
			if test.show {
				filter += " checked"
			}
			if !strings.Contains(body, filter+`> Show successful steps`) {
				t.Fatalf("expected Show successful steps checked = %v", test.show)
			}
			if strings.Contains(body, "data-show-successful-steps") != test.show {
				t.Fatalf("expected progress fragment to default to showing successful steps = %v", test.show)
			}
			_, actions, found := strings.Cut(body, `<nav class="release-progress-actions"`)
			actions, _, closed := strings.Cut(actions, "</nav>")
			if !found || !closed || !strings.Contains(actions, "Open tracking record 42") ||
				strings.Count(body, "Open tracking record 42") != 1 {

				t.Fatal("expected a single tracking-record link in the header actions")
			}
		})
	}
}

func TestReleaseProgressStaysBoundToStartedRecord(t *testing.T) {
	store := newMemoryProcessRunStore()
	process := exampleProcess()
	release := make(chan struct{})
	entered := make(chan struct{})
	process.prepare = func(context.Context, any) (*contract.StateSnapshot, error) {
		return &contract.StateSnapshot{
			Input: json.RawMessage(`{"dimensions":12}`), State: json.RawMessage(`{}`),
		}, nil
	}
	process.build = func(*fakeReleaseRun) ([]*coordinator.Step, error) {
		done, ready := release, entered
		return exampleProcessSteps(func(ctx context.Context, ctl coordinator.StepControl) error {
			ctl.ReportProgress(coordinator.StepProgress{Completed: 3, Total: 12})
			close(ready)
			select {
			case <-done:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}), nil
	}
	ui := newTestUIWithProcess(t, process, WithReleaseRunStore(store))
	start := func(id int) {
		t.Helper()
		prepared := prepareExample(t, ui.server)
		response := startExample(t, ui.server, prepared.PlanDigest)
		if response.Code != http.StatusSeeOther {
			t.Fatalf("start status = %d, body = %s", response.Code, response.Body)
		}
		waitForSignal(t, entered)
		body := getReleasePage(t, ui, fmt.Sprintf("/releases/%d", id))
		if !strings.Contains(body, "Live progress") || strings.Contains(body, "Resume release") {
			t.Fatalf("unexpected live release page: %s", body)
		}
	}
	start(1)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, ui.http.URL+"/releases/1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := ui.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	if stream.StatusCode != http.StatusOK || stream.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream status = %d, headers = %v", stream.StatusCode, stream.Header)
	}
	scanner := bufio.NewScanner(stream.Body)
	readProgress := func() string {
		t.Helper()
		if !scanner.Scan() || scanner.Text() != "event: progress" {
			t.Fatalf("expected progress event, got %q; scanner error = %v", scanner.Text(), scanner.Err())
		}
		var html strings.Builder
		for scanner.Scan() {
			if scanner.Text() == "" {
				return html.String()
			}
			line, ok := strings.CutPrefix(scanner.Text(), "data: ")
			if !ok {
				t.Fatalf("unexpected SSE line %q", scanner.Text())
			}
			html.WriteString(line)
			html.WriteByte('\n')
		}
		t.Fatalf("incomplete progress event: %v", scanner.Err())
		return ""
	}
	if html := readProgress(); !strings.Contains(html, `value="3" max="12"`) ||
		!strings.Contains(html, `aria-label="Completed steps" value="0" max="1"`) ||
		!strings.Contains(html, "Live progress") || strings.Contains(html, "<html") ||
		strings.Contains(html, "data-show-successful-steps") {

		t.Fatalf("unexpected live progress: %s", html)
	}
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for ui.server.runs.Running("example") && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if ui.server.runs.Running("example") {
		t.Fatal("first release did not stop")
	}
	release, entered = make(chan struct{}), make(chan struct{})
	start(2)
	if html := readProgress(); strings.Contains(html, "data-events=") ||
		!strings.Contains(html, "1 / 1 complete") || strings.Contains(html, "Live progress") ||
		!strings.Contains(html, "data-show-successful-steps") {

		t.Fatalf("unexpected final progress: %s", html)
	}
	if scanner.Scan() || scanner.Err() != nil {
		t.Fatalf("expected stream to close after final progress, got %q, err = %v", scanner.Text(), scanner.Err())
	}
	old := getReleasePage(t, ui, "/releases/1")
	if strings.Contains(old, "Live progress") || !strings.Contains(old, `data-status="succeeded"`) {
		t.Fatalf("older record acquired the new runner: %s", old)
	}
	close(release)
}

func TestSnapshotInspectionReadsLegacyInputsAndState(t *testing.T) {
	for _, test := range []struct {
		name    string
		foreign bool
		input   string
	}{
		{name: "configured", input: `{"Dimensions":12,"SourceBuild":345}`},
		{name: "unconfigured", foreign: true, input: `{"Dimensions":12,"SourceBuild":345}`},
		{name: "large raw integer", input: `{"Dimensions":9007199254740993,"SourceBuild":345}`},
		{name: "incompatible input", input: `{"Dimensions":"not a number","SourceBuild":345}`},
		{name: "no inputs", input: `{}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			state := testProcessRun(t)
			state.Started = true
			state.Snapshot.Input = json.RawMessage(test.input)
			state.Snapshot.State = json.RawMessage(`{"Progress":7}`)
			if test.foreign {
				state.ProcessID = "foreign-project"
			}
			store := newMemoryProcessRunStore()
			seedReleaseRecord(store, testReleaseRunRecord(42, state, false, time.Now()))
			process := exampleProcess()
			inspecting := false
			process.inputForm = func(set *releaseinput.Set) any {
				if inspecting {
					t.Error("inspection requested process input fields")
				}
				input := new(struct{ Dimensions, SourceBuild int })
				set.PositiveIntVar(&input.Dimensions, releaseinput.FieldOptions{
					Label: "Number of dimensions", Description: "The dimension count.",
				})
				set.PositiveIntVar(&input.SourceBuild, releaseinput.FieldOptions{Label: "Source build"})
				return input
			}
			process.validate = func(*contract.StateSnapshot) error {
				t.Error("inspection validated a process checkpoint")
				return nil
			}
			process.preflight = func(context.Context) (error, error) {
				t.Error("inspection called preflight")
				return nil, nil
			}
			process.build = func(*fakeReleaseRun) ([]*coordinator.Step, error) {
				t.Error("inspection built executable steps")
				return nil, errors.New("forbidden")
			}
			ui := newTestUIWithProcess(t, process, WithReleaseRunStore(store))
			inspecting = true
			body := getReleasePage(t, ui, "/releases/42?snapshot=1")
			var inputJSON bytes.Buffer
			if err := json.Indent(&inputJSON, []byte(test.input), "", "  "); err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{
				"Saved revision 1.", "<pre>" + html.EscapeString(inputJSON.String()) + "</pre>",
				"<pre>" + html.EscapeString("{\n  \"Progress\": 7\n}") + "</pre>",
				">Repair saved JSON</button>", `data-record-id="42"`,
			} {
				if !strings.Contains(body, text) {
					t.Errorf("snapshot page missing %q: %s", text, body)
				}
			}
			if store.records[42].Revision != 1 || ui.server.runs.Running("example") {
				t.Fatal("inspection changed release state")
			}
		})
	}
}

func TestDashboardUsesPublishedLifecycleStatus(t *testing.T) {
	store := newMemoryProcessRunStore()
	for id, status := range []runstore.Status{
		runstore.StatusRunning, runstore.StatusRunning, runstore.StatusSucceeded, runstore.StatusCanceled, runstore.StatusRunning,
	} {
		run := testProcessRun(t)
		run.Started = true
		run.Executing = id == 0 || id == 4
		if status != runstore.StatusRunning {
			run.Complete, run.Result = true, string(status)
		}
		updatedAt := time.Now().Add(time.Duration(id) * time.Second)
		if id == 0 {
			updatedAt = updatedAt.Add(-time.Hour)
		}
		seedReleaseRecord(store, testReleaseRunRecord(id+1, run, id == 3 || id == 4, updatedAt))
	}
	ui := newTestUI(t, WithReleaseRunStore(store))
	body := getReleasePage(t, ui, "/dashboard")
	ongoing, recent, _ := strings.Cut(body, `id="recent-section"`)
	for _, status := range []string{"running", "succeeded", "saved", "stale"} {
		if !strings.Contains(ongoing, `data-status="`+status+`"`) {
			t.Errorf("ongoing releases missing %s", status)
		}
	}
	if strings.Count(ongoing, "release-card-selectable") != 4 ||
		strings.Count(recent, "release-card-selectable") != 1 || !strings.Contains(recent, `data-status="canceled"`) {

		t.Fatalf("unexpected dashboard grouping: %s", body)
	}
}

func TestDashboardDisplaysPublishedDetailWithoutReformatting(t *testing.T) {
	store := newMemoryProcessRunStore()
	run := testProcessRun(t)
	run.Started = true
	for i, detail := range []string{"", "waiting for build <123>"} {
		id := i + 1
		seedReleaseRecord(store, testReleaseRunRecord(id, run, false, time.Now()))
		store.views[id].Name = "Example"
		store.views[id].Detail = detail
	}
	ui := newTestUI(t, WithReleaseRunStore(store))
	body := getReleasePage(t, ui, "/dashboard")
	for _, title := range []string{"Example", "Example · waiting for build &lt;123&gt;"} {
		if !strings.Contains(body, `<strong class="release-card-title">`+title+`</strong>`) {
			t.Errorf("dashboard missing card title %q", title)
		}
	}
}

func TestDashboardRetainsValidViewsAndReadOnlyProblems(t *testing.T) {
	store := newMemoryProcessRunStore()
	state := testProcessRun(t)
	state.Started = true
	seedReleaseRecord(store, testReleaseRunRecord(42, state, false, time.Now()))
	store.queryErr = errors.Join(errors.New("tracking temporarily unavailable"), &runstore.RecordError{
		ID: 43, Title: "Other release", Closed: true, SavedStatus: "failed", RecordState: "Closed",
		Message: "Cannot open in this session.", Guidance: "Open the work item.", Err: errors.New("unsupported view"),
	})
	ui := newTestUI(t, WithReleaseRunStore(store))
	body := getReleasePage(t, ui, "/dashboard")
	for _, text := range []string{`href="/releases/42"`, `data-focus-key="release-42-open"`, "Read-only", "Cannot open in this session.", "tracking temporarily unavailable"} {
		if !strings.Contains(body, text) {
			t.Errorf("partial dashboard missing %q", text)
		}
	}
	if strings.Contains(body, `href="/releases/43"`) {
		t.Fatal("unreadable release should not link to a release page")
	}
}

func TestClosedAndRecentlyReservedViewsCannotOfferResume(t *testing.T) {
	for _, closed := range []bool{false, true} {
		store := newMemoryProcessRunStore()
		run := testProcessRun(t)
		run.Started = true
		run.Executing = !closed
		seedReleaseRecord(store, testReleaseRunRecord(42, run, closed, time.Now()))
		ui := newTestUI(t, WithReleaseRunStore(store))
		if body := getReleasePage(t, ui, "/releases/42"); strings.Contains(body, `name="confirmed"`) {
			t.Fatal("closed or owned record offered execution")
		}
	}
}

func TestStaleReleaseResumesThroughPage(t *testing.T) {
	store := newMemoryProcessRunStore()
	state := testProcessRun(t)
	state.Started, state.Checkpointed, state.Executing = true, true, true
	seedReleaseRecord(store, testReleaseRunRecord(42, state, false, time.Now().Add(-2*time.Minute)))
	executions := new(atomic.Int32)
	process := exampleProcess()
	process.build = func(*fakeReleaseRun) ([]*coordinator.Step, error) {
		return exampleProcessSteps(func(context.Context, coordinator.StepControl) error {
			executions.Add(1)
			return coordinator.ErrCanceled
		}), nil
	}
	ui := newTestUIWithProcess(t, process, WithReleaseRunStore(store))
	response, err := ui.client.Get(ui.http.URL + "/releases/42")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"Probably interrupted", `name="revision" value="1"`, `name="digest" value="` + state.Digest + `"`} {
		if !strings.Contains(string(body), text) {
			t.Errorf("stale release page is missing %q", text)
		}
	}
	post := func(fields string, status int) *httptest.ResponseRecorder {
		t.Helper()
		response := serveForm(t, ui.server, "/releases/42", "digest="+state.Digest+"&"+fields)
		if response.Code != status {
			t.Fatalf("resume status = %d, want %d: %s", response.Code, status, response.Body)
		}
		return response
	}
	post("revision=1", http.StatusBadRequest)
	post("revision=2&confirmed=yes", http.StatusConflict)
	if executions.Load() != 0 {
		t.Fatal("opening, unconfirmed or stale submission ran the release")
	}
	resumed := post("revision=1&confirmed=yes", http.StatusSeeOther)
	if got := resumed.Header().Get("Location"); got != "/releases/42" {
		t.Fatalf("resume redirect = %q", got)
	}
	store.waitForCompleted(t, 1)
	record, err := store.Get(context.Background(), 42)
	if err != nil {
		t.Fatal(err)
	}
	if record.Run.Executing || record.Run.Result != string(runstore.StatusCanceled) ||
		record.Revision != 3 || record.Closed || store.count() != 1 || executions.Load() != 1 {

		t.Fatalf("Resume did not reuse and finish the stale record: %#v, executions=%d", record, executions.Load())
	}
}

func TestUnsavedFinalOutcomeIsShownOnPageAndEndsProgressStream(t *testing.T) {
	finalRelease := make(chan struct{})
	close(finalRelease)
	store := &shutdownTestStore{
		memoryProcessRunStore: newMemoryProcessRunStore(),
		finalStarted:          make(chan struct{}),
		finalRelease:          finalRelease,
		finalErr:              errors.New("final save failed"),
	}
	ui := newTestUI(t, WithReleaseRunStore(store))
	ui.client.Timeout = 10 * time.Second
	prepared := prepareExample(t, ui.server)
	response := startExample(t, ui.server, prepared.PlanDigest)
	if response.Code != http.StatusSeeOther {
		t.Fatalf("start status = %d, body = %s", response.Code, response.Body)
	}
	waitForSignal(t, store.finalStarted)
	deadline := time.Now().Add(5 * time.Second)
	for ui.server.runs.Running("example") && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if ui.server.runs.Running("example") {
		t.Fatal("release did not finish")
	}
	for _, path := range []string{"/releases/1", "/releases/1/events"} {
		body := getReleasePage(t, ui, path)
		if !strings.Contains(body, `data-status="uncertain"`) ||
			!strings.Contains(body, "final save failed") || !strings.Contains(body, "1 / 1 complete") ||
			strings.Contains(body, `data-events=`) || strings.Contains(body, "Resume release") {

			t.Fatalf("GET %s did not show a terminal unsaved outcome: %s", path, body)
		}
	}
}

func getReleasePage(t *testing.T, ui *testUI, path string) string {
	t.Helper()
	response, err := ui.client.Get(ui.http.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: status = %d, body = %s", path, response.StatusCode, body)
	}
	return string(body)
}

func TestExportImportReleaseRecord(t *testing.T) {
	run := testProcessRun(t)
	run.Started = true
	store := newMemoryProcessRunStore()
	seedReleaseRecord(store, testReleaseRunRecord(42, run, false, time.Now()))
	ui := newTestUI(t, WithReleaseRunStore(store))
	response, err := ui.client.Get(ui.http.URL + "/api/releases/42/export")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var exported webview.ReleaseRecordExport[*runstore.State]
	decodeResponse(t, response, &exported)
	exported.Run.Complete, exported.Run.Result = true, string(runstore.StatusUncertain)
	response = postJSONValue(t, ui, "/api/releases/42/import", exported)
	defer response.Body.Close()
	var updated webview.ReleaseRecordExport[*runstore.State]
	decodeResponse(t, response, &updated)
	if response.StatusCode != http.StatusOK || updated.Revision != 2 || updated.Run.Result != "uncertain" {
		t.Fatalf("repair=%#v, status=%d", updated, response.StatusCode)
	}
	response = postJSONValue(t, ui, "/api/releases/42/import", exported)
	closeResponse(t, response)
	if response.StatusCode != http.StatusConflict {
		t.Fatal("stale repair accepted")
	}
}

func TestImportRejectsChangedIntentAndInvalidState(t *testing.T) {
	for _, change := range []func(*runstore.State){
		func(run *runstore.State) { run.Digest = "changed" },
		func(run *runstore.State) { run.Snapshot.Input = json.RawMessage(`{"changed":true}`) },
		func(run *runstore.State) { run.Complete = true },
		func(run *runstore.State) { run.Executing = true },
	} {
		run := testProcessRun(t)
		run.Started = true
		store := newMemoryProcessRunStore()
		record := testReleaseRunRecord(42, run, false, time.Now())
		seedReleaseRecord(store, record)
		ui := newTestUI(t, WithReleaseRunStore(store))
		exported := testExportReleaseRunRecord(record)
		change(exported.Run)
		response := postJSONValue(t, ui, "/api/releases/42/import", exported)
		closeResponse(t, response)
		if response.StatusCode != http.StatusBadRequest || store.records[42].Revision != 1 {
			t.Fatalf("invalid repair status=%d", response.StatusCode)
		}
	}
}

func testExportReleaseRunRecord(record *runstore.Record) webview.ReleaseRecordExport[*runstore.State] {
	return webview.ReleaseRecordExport[*runstore.State]{ID: record.ID, Revision: record.Revision, URL: record.URL, Run: record.Run.Clone()}
}

func postJSON(t *testing.T, ui *testUI, path, body string) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, ui.http.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", ui.http.URL)
	response, err := ui.client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func postJSONValue(t *testing.T, ui *testUI, path string, value any) *http.Response {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return postJSON(t, ui, path, string(data))
}

func decodeResponse(t *testing.T, response *http.Response, target any) {
	t.Helper()
	defer closeResponse(t, response)
	if err := json.NewDecoder(response.Body).Decode(target); err != nil {
		t.Fatalf("decode response with status %d: %v", response.StatusCode, err)
	}
}

func closeResponse(t *testing.T, response *http.Response) {
	t.Helper()
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		t.Errorf("discard response: %v", err)
	}
	if err := response.Body.Close(); err != nil {
		t.Errorf("close response: %v", err)
	}
}

func testReleaseRunRecord(id int, run *runstore.State, closed bool, updatedAt time.Time) *runstore.Record {
	return &runstore.Record{
		ID: id, Revision: 1, URL: fmt.Sprintf("https://example.invalid/releases/%d", id),
		Closed: closed, UpdatedAt: updatedAt, Run: run.Clone(),
	}
}

func seedReleaseRecord(store *memoryProcessRunStore, record *runstore.Record) {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.records[record.ID] = cloneReleaseRunRecord(record)
	store.views[record.ID] = testStoredView(record.Run, record.UpdatedAt)
	if store.nextID <= record.ID {
		store.nextID = record.ID + 1
	}
}

func testStoredView(run *runstore.State, updatedAt time.Time) *runstore.View {
	status := runstore.StatusRunning
	if run.Complete {
		status = runstore.Status(run.Result)
	}
	return &runstore.View{
		ProcessID: run.ProcessID, Digest: run.Digest, Name: "Examples", Mark: "EX",
		Status: status, Executing: run.Executing, UpdatedAt: updatedAt,
		Graph: coordinator.Snapshot{Steps: []coordinator.StepSnapshot{{Name: "Run example", Status: coordinator.StepStatusWaiting}}},
	}
}
