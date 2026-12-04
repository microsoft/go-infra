// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package server

import (
	"bytes"
	"html/template"
	"log"
	"net/http"

	"github.com/microsoft/go-infra/releaseui/contract"
	"github.com/microsoft/go-infra/releaseui/coordinator"
	"github.com/microsoft/go-infra/releaseui/internal/localserver"
	"github.com/microsoft/go-infra/releaseui/internal/processregistry"
	"github.com/microsoft/go-infra/releaseui/internal/processrun"
	"github.com/microsoft/go-infra/releaseui/internal/webview"
	"github.com/microsoft/go-infra/releaseui/runstore"
)

type pageHeader struct {
	Brand           string
	InstructionsURL string
}

type dashboardPage struct {
	pageHeader
	HistoryQueryURL string
	HistoryRows     int
	*webview.DashboardResponse
}

type processPage struct {
	pageHeader
	processrun.RunPlan
	Process    *processregistry.Process
	Preflight  webview.PreflightReport
	Progress   progressView
	Inputs     map[string]string
	Error      string
	ErrorInput string
}

type releasePage struct {
	pageHeader
	Release       webview.ReleaseViewResponse[*runstore.ViewRecord]
	Progress      progressView
	Snapshot      *webview.ReleaseSnapshotResponse
	SnapshotError string
	Error         string
}

func (p releasePage) ShowSuccessfulSteps() bool {
	return p.Release.Status == string(runstore.StatusSucceeded) && p.Progress.Complete == len(p.Progress.Steps)
}

func (p releasePage) StreamsProgress() bool {
	return p.Release.UnsavedOutcome == nil && p.Release.Record.View.Status == runstore.StatusRunning
}

type progressView struct {
	coordinator.Snapshot
	Complete int
	StepIDs  map[string]int
}

var pages = template.Must(template.New("").Funcs(template.FuncMap{
	"statusText": statusText,
	"factDetail": func(fact contract.PlanFact) template.HTML {
		// Detail is HTML from the trusted process implementation, never the saved view.
		return template.HTML(fact.Detail)
	},
}).ParseFS(webFiles, "web/*.html"))

func renderPage(response http.ResponseWriter, status int, name string, data any) {
	var rendered bytes.Buffer
	if err := pages.ExecuteTemplate(&rendered, name, data); err != nil {
		log.Printf("render release UI template %q: %v", name, err)
		http.Error(response, "unable to render release UI page", http.StatusInternalServerError)
		return
	}
	response.Header().Set("Content-Type", "text/html; charset=utf-8")
	if name == "process.html" || name == "release.html" {
		// Native form posts need an Origin header. Still omit referrers to external sites.
		response.Header().Set("Referrer-Policy", "same-origin")
	}
	response.WriteHeader(status)
	_, _ = response.Write(rendered.Bytes())
}

func readPageForm(response http.ResponseWriter, request *http.Request) bool {
	if !localserver.SameOrigin(request) {
		http.Error(response, "request origin does not match the release UI", http.StatusForbidden)
		return false
	}
	request.Body = http.MaxBytesReader(response, request.Body, 64<<10)
	if err := request.ParseForm(); err != nil {
		http.Error(response, err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func releaseProgress(release webview.ReleaseViewResponse[*runstore.ViewRecord]) progressView {
	if release.UnsavedOutcome != nil {
		return summarizeProgress(*release.UnsavedOutcome)
	}
	if release.Live != nil {
		return summarizeProgress(*release.Live)
	}
	snapshot := release.Record.View.Graph
	if release.Status == "saved" || release.Status == "stale" {
		snapshot.Steps = append([]coordinator.StepSnapshot(nil), snapshot.Steps...)
		for i := range snapshot.Steps {
			step := &snapshot.Steps[i]
			if step.Status == coordinator.StepStatusRunning || step.Status == coordinator.StepStatusCanceled {
				step.Status = coordinator.StepStatus(release.Status)
			}
		}
	}
	return summarizeProgress(snapshot)
}

func summarizeProgress(snapshot coordinator.Snapshot) progressView {
	progress := progressView{Snapshot: snapshot, StepIDs: make(map[string]int, len(snapshot.Steps))}
	for i, step := range snapshot.Steps {
		progress.StepIDs[step.Name] = i + 1
		switch step.Status {
		case coordinator.StepStatusSucceeded, coordinator.StepStatusFailed, coordinator.StepStatusBlocked, coordinator.StepStatusCanceled:
			progress.Complete++
		}
	}
	return progress
}

func statusText(status string) string {
	switch status {
	case "running":
		return "In progress"
	case "saved":
		return "Interrupted"
	case "stale":
		return "Probably interrupted"
	default:
		return status
	}
}
