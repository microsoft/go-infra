// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

// Package server implements the local browser UI for planning and observing releases.
package server

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/microsoft/go-infra/releaseui/contract"
	"github.com/microsoft/go-infra/releaseui/internal/azdorunstore"
	"github.com/microsoft/go-infra/releaseui/internal/localserver"
	"github.com/microsoft/go-infra/releaseui/internal/processregistry"
	"github.com/microsoft/go-infra/releaseui/internal/processrun"
	"github.com/microsoft/go-infra/releaseui/internal/webview"
	"github.com/microsoft/go-infra/releaseui/runstore"
)

//go:embed web/*
var webFiles embed.FS

const (
	readHeaderTimeout = 10 * time.Second
	idleTimeout       = 2 * time.Minute
	shutdownTimeout   = 15 * time.Second

	maxReleaseRecordImportSize = 1 << 20
)

// Option customizes a Server.
type Option func(*Server)

// WithProcesses sets the release process groups hosted by this server.
func WithProcesses(processes ...contract.ProcessGroup) Option {
	return func(server *Server) {
		server.configuredProcesses = append([]contract.ProcessGroup(nil), processes...)
	}
}

// WithBrand sets the brand shown in the release UI title and header.
func WithBrand(brand string) Option {
	return func(server *Server) {
		server.brand = brand
	}
}

// WithInstructionsURL sets the release instructions link shown in the top bar.
func WithInstructionsURL(instructionsURL string) Option {
	return func(server *Server) {
		server.instructionsURL = instructionsURL
	}
}

// WithReleaseRunStore replaces the built-in Azure-backed release store.
// Most callers should omit this option.
func WithReleaseRunStore(store runstore.Store) Option {
	return func(server *Server) {
		server.processRunStore = store
	}
}

// Server hosts local release processes and their independent sessions.
type Server struct {
	ctx                 context.Context
	localSession        *localserver.Session
	brand               string
	instructionsURL     string
	configuredProcesses []contract.ProcessGroup
	processes           *processregistry.Registry
	processRunStore     runstore.Store
	runs                *processrun.Manager
	history             *processrun.History
}

// New creates a local release UI server with built-in release persistence.
func New(ctx context.Context, options ...Option) (*Server, error) {
	if ctx == nil {
		return nil, errors.New("server context is nil")
	}
	localSession, err := localserver.NewSession()
	if err != nil {
		return nil, err
	}
	server := &Server{
		ctx: ctx, localSession: localSession,
	}
	for _, option := range options {
		option(server)
	}
	server.processes, err = processregistry.New(server.configuredProcesses...)
	if err != nil {
		return nil, err
	}
	if server.processRunStore == nil {
		server.processRunStore, err = azdorunstore.New(ctx)
		if err != nil {
			return nil, fmt.Errorf("create release store: %w", err)
		}
	}
	server.runs = processrun.New(ctx, server.processes, server.processRunStore)
	server.history = server.runs.History()
	return server, nil
}

// LaunchURL adds the one-time session token to baseURL. Visiting this URL establishes an HTTP-only
// session cookie and immediately redirects to a clean URL without the token.
func (s *Server) LaunchURL(baseURL string) (string, error) {
	return s.localSession.LaunchURL(baseURL)
}

// Handler returns the HTTP handler for the local UI.
func (s *Server) Handler() http.Handler {
	assets, err := fs.Sub(webFiles, "web")
	if err != nil {
		panic(fmt.Sprintf("create embedded web filesystem: %v", err))
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.handlePage)
	mux.HandleFunc("GET /processes", s.handlePage)
	mux.HandleFunc("GET /processes/{id}", s.handleProcessPage)
	mux.HandleFunc("POST /processes/{id}", s.handleProcessPage)
	mux.Handle("GET /assets/", http.StripPrefix("/assets/", http.FileServer(http.FS(assets))))
	mux.HandleFunc("GET /api/health", func(response http.ResponseWriter, _ *http.Request) {
		response.Header().Set("Cache-Control", "no-store")
		response.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /dashboard", s.handleDashboard)
	mux.HandleFunc("GET /releases/open", s.handleOpenRelease)
	mux.HandleFunc("GET /releases/{id}", s.handleReleasePage)
	mux.HandleFunc("POST /releases/{id}", s.handleReleasePage)
	mux.HandleFunc("GET /releases/{id}/events", s.handleReleaseEvents)
	mux.HandleFunc("GET /api/releases/{id}/export", s.handleExportRelease)
	mux.HandleFunc("POST /api/releases/{id}/import", s.handleImportRelease)
	return s.localSession.Protect(mux)
}

func (s *Server) handlePage(response http.ResponseWriter, request *http.Request) {
	if request.URL.Path == "/processes" {
		renderPage(response, http.StatusOK, "processes.html", struct {
			pageHeader
			Processes []webview.ProcessSummary
		}{pageHeader{s.brand, s.instructionsURL}, s.processes.Summaries()})
		return
	}
	renderPage(response, http.StatusOK, "index.html", s.dashboardPage())
}

func (s *Server) dashboardPage() dashboardPage {
	var historyQueryURL string
	if linker, ok := s.processRunStore.(runstore.QueryLinker); ok {
		historyQueryURL = linker.QueryURL()
	}
	return dashboardPage{
		pageHeader:      pageHeader{s.brand, s.instructionsURL},
		HistoryQueryURL: historyQueryURL,
		HistoryRows:     processrun.DashboardRecentLimit,
	}
}

func (s *Server) handleProcessPage(response http.ResponseWriter, request *http.Request) {
	id := request.PathValue("id")
	process, ok := s.processes.Lookup(id)
	if !ok {
		http.NotFound(response, request)
		return
	}
	page := processPage{
		pageHeader: pageHeader{s.brand, s.instructionsURL},
		Process:    process,
	}
	var plan processrun.RunPlan
	var actionErr error
	if request.Method == http.MethodPost {
		if !readPageForm(response, request) {
			return
		}
		switch request.PostForm.Get("action") {
		case "prepare":
			page.Inputs = make(map[string]string, len(process.Inputs))
			for _, input := range process.Inputs {
				page.Inputs[input.ID] = strings.TrimSpace(request.PostForm.Get(input.ID))
			}
			encoded, err := json.Marshal(page.Inputs)
			if err != nil {
				http.Error(response, err.Error(), http.StatusInternalServerError)
				return
			}
			plan, actionErr = s.runs.Prepare(request.Context(), id, encoded)
		case "start":
			start := webview.ReleaseStartRequest{
				PlanDigest: request.PostForm.Get("digest"), Confirmed: request.PostForm.Get("confirmed") == "yes",
			}
			recordID, err := s.runs.Start(request.Context(), id, start)
			if err == nil {
				http.Redirect(response, request, fmt.Sprintf("/releases/%d", recordID), http.StatusSeeOther)
				return
			}
			actionErr = err
			plan, _ = s.runs.Current(id)
		default:
			http.Error(response, "unknown release action", http.StatusBadRequest)
			return
		}
	} else {
		plan, _ = s.runs.Current(id)
	}
	page.Preflight, _ = s.runs.Preflight(request.Context(), id)
	page.RunPlan = plan
	page.Progress = summarizeProgress(plan.Graph)
	status := http.StatusOK
	if actionErr != nil {
		status = processRunErrorStatus(actionErr)
		page.Error = actionErr.Error()
		var runErr *processrun.Error
		if errors.As(actionErr, &runErr) {
			page.ErrorInput = runErr.InputID
		}
	}
	renderPage(response, status, "process.html", page)
}

func (s *Server) handleOpenRelease(response http.ResponseWriter, request *http.Request) {
	page := struct {
		pageHeader
		ID      string
		Invalid bool
	}{pageHeader: pageHeader{s.brand, s.instructionsURL}}
	status := http.StatusOK
	query := request.URL.Query()
	if query.Has("id") {
		page.ID = strings.TrimSpace(query.Get("id"))
		if id, err := strconv.Atoi(page.ID); err == nil && id > 0 {
			http.Redirect(response, request, fmt.Sprintf("/releases/%d", id), http.StatusSeeOther)
			return
		}
		page.Invalid = true
		status = http.StatusBadRequest
	}
	renderPage(response, status, "open-release.html", page)
}

func (s *Server) handleReleasePage(response http.ResponseWriter, request *http.Request) {
	id, ok := releaseRecordID(response, request)
	if !ok || (request.Method == http.MethodPost && !readPageForm(response, request)) {
		return
	}
	view, err := s.history.View(request.Context(), id)
	if err != nil {
		http.Error(response, err.Error(), processRunErrorStatus(err))
		return
	}
	page := releasePage{
		pageHeader: pageHeader{s.brand, s.instructionsURL},
		Release:    view,
		Progress:   releaseProgress(view),
	}
	status := http.StatusOK
	if request.Method == http.MethodPost {
		revision, err := strconv.Atoi(request.PostForm.Get("revision"))
		switch {
		case !view.CanResume:
			page.Error, status = "This release is not available to resume.", http.StatusConflict
		case err != nil || revision <= 0:
			page.Error, status = "A reviewed release revision is required.", http.StatusBadRequest
		default:
			start := webview.ReleaseStartRequest{
				PlanDigest: request.PostForm.Get("digest"), Confirmed: request.PostForm.Get("confirmed") == "yes",
				Revision: revision, RecordID: id,
			}
			recordID, err := s.runs.Resume(request.Context(), view.Record.View.ProcessID, start)
			if err == nil {
				http.Redirect(response, request, fmt.Sprintf("/releases/%d", recordID), http.StatusSeeOther)
				return
			}
			page.Error, status = err.Error(), processRunErrorStatus(err)
		}
	}
	if request.URL.Query().Get("snapshot") == "1" {
		snapshot, err := s.history.Snapshot(request.Context(), id)
		if err != nil {
			page.SnapshotError = err.Error()
			if status == http.StatusOK {
				status = processRunErrorStatus(err)
			}
		} else {
			page.Snapshot = &snapshot
		}
	}
	renderPage(response, status, "release.html", page)
}

func (s *Server) handleReleaseEvents(response http.ResponseWriter, request *http.Request) {
	id, ok := releaseRecordID(response, request)
	if !ok {
		return
	}
	flusher, ok := response.(http.Flusher)
	if !ok {
		http.Error(response, "streaming is unsupported", http.StatusInternalServerError)
		return
	}
	ctx := request.Context()
	response.Header().Set("Content-Type", "text/event-stream")
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	var last string
	for {
		view, err := s.history.View(ctx, id)
		if err != nil {
			if ctx.Err() == nil {
				writeReleaseEvent(response, flusher, "progress-error", err.Error())
			}
			return
		}
		var rendered bytes.Buffer
		page := releasePage{Release: view, Progress: releaseProgress(view)}
		if err := pages.ExecuteTemplate(&rendered, "release-progress", page); err != nil {
			writeReleaseEvent(response, flusher, "progress-error", err.Error())
			return
		}
		html := rendered.String()
		if html != last && !writeReleaseEvent(response, flusher, "progress", html) {
			return
		}
		last = html
		if !page.StreamsProgress() {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Server) handleDashboard(response http.ResponseWriter, request *http.Request) {
	page := s.dashboardPage()
	dashboard := s.history.Dashboard(request.Context())
	page.DashboardResponse = &dashboard
	response.Header().Set("Cache-Control", "no-store")
	renderPage(response, http.StatusOK, "dashboard-lists", page)
}

func (s *Server) handleExportRelease(response http.ResponseWriter, request *http.Request) {
	id, ok := releaseRecordID(response, request)
	if !ok {
		return
	}
	record, err := s.history.Export(request.Context(), id)
	if err != nil {
		writeProcessRunError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, record)
}

func (s *Server) handleImportRelease(response http.ResponseWriter, request *http.Request) {
	if !localserver.SameOrigin(request) {
		writeError(response, http.StatusForbidden, "request origin does not match the release UI")
		return
	}
	id, ok := releaseRecordID(response, request)
	if !ok {
		return
	}
	var imported webview.ReleaseRecordExport[*runstore.State]
	if err := decodeJSONLimit(response, request, &imported, maxReleaseRecordImportSize); err != nil {
		writeError(response, http.StatusBadRequest, err.Error())
		return
	}
	updated, err := s.history.Import(request.Context(), id, imported)
	if err != nil {
		writeProcessRunError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, updated)
}

// ListenAndServe runs the release UI on a loopback address until ctx is canceled or the HTTP
// server stops. The ready callback receives the one-time launch URL after the listener starts.
func ListenAndServe(ctx context.Context, address string, ready func(string), options ...Option) error {
	if ctx == nil {
		return errors.New("server context is nil")
	}
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return fmt.Errorf("listen on %q: %w", address, err)
	}
	defer listener.Close()

	tcpAddress, ok := listener.Addr().(*net.TCPAddr)
	if !ok || !tcpAddress.IP.IsLoopback() {
		return fmt.Errorf("refusing to serve release UI on non-loopback address %q", listener.Addr())
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	ui, err := New(ctx, options...)
	if err != nil {
		return err
	}
	launchURL, err := ui.LaunchURL("http://" + listener.Addr().String())
	if err != nil {
		return err
	}

	httpServer := &http.Server{
		Handler:           ui.Handler(),
		ReadHeaderTimeout: readHeaderTimeout,
		IdleTimeout:       idleTimeout,
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
	}
	serverResult := make(chan error, 1)
	go func() {
		serverResult <- httpServer.Serve(listener)
	}()
	if ready != nil {
		ready(launchURL)
	}

	var serveErr error
	select {
	case <-ctx.Done():
	case err := <-serverResult:
		if !errors.Is(err, http.ErrServerClosed) {
			serveErr = fmt.Errorf("serve release UI: %w", err)
		}
	}

	cancel()
	shutdownCtx, stopShutdown := context.WithTimeout(context.Background(), shutdownTimeout)
	defer stopShutdown()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		serveErr = errors.Join(serveErr, fmt.Errorf("shut down release UI: %w", err))
	}
	return errors.Join(serveErr, ui.runs.Shutdown(shutdownCtx))
}

func writeReleaseEvent(response http.ResponseWriter, flusher http.Flusher, event, data string) bool {
	if _, err := fmt.Fprintf(response, "event: %s\ndata: %s\n\n", event, strings.ReplaceAll(strings.ReplaceAll(data, "\r", ""), "\n", "\ndata: ")); err != nil {
		return false
	}
	flusher.Flush()
	return true
}

func decodeJSONLimit(response http.ResponseWriter, request *http.Request, target any, limit int64) error {
	request.Body = http.MaxBytesReader(response, request.Body, limit)
	decoder := json.NewDecoder(request.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return fmt.Errorf("decode request: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("request must contain one JSON value")
	}
	return nil
}

func writeJSON(response http.ResponseWriter, status int, value any) {
	response.Header().Set("Content-Type", "application/json; charset=utf-8")
	response.WriteHeader(status)
	_ = json.NewEncoder(response).Encode(value)
}

func writeError(response http.ResponseWriter, status int, message string) {
	writeJSON(response, status, map[string]string{"error": message})
}

func writeProcessRunError(response http.ResponseWriter, request *http.Request, err error) {
	status := processRunErrorStatus(err)
	if status == http.StatusNotFound {
		http.NotFound(response, request)
		return
	}
	if status != http.StatusBadRequest {
		writeError(response, status, err.Error())
		return
	}
	var runErr *processrun.Error
	result := map[string]string{"error": err.Error(), "kind": "input"}
	if errors.As(err, &runErr) && runErr.InputID != "" {
		result["inputId"] = runErr.InputID
	}
	writeJSON(response, status, result)
}

func processRunErrorStatus(err error) int {
	var runErr *processrun.Error
	if !errors.As(err, &runErr) {
		return http.StatusInternalServerError
	}
	switch runErr.Kind {
	case processrun.ErrorNotFound:
		return http.StatusNotFound
	case processrun.ErrorInvalid:
		return http.StatusBadRequest
	case processrun.ErrorConflict:
		return http.StatusConflict
	case processrun.ErrorPrecondition:
		return http.StatusPreconditionFailed
	case processrun.ErrorStore:
		return http.StatusBadGateway
	default:
		return http.StatusInternalServerError
	}
}

func releaseRecordID(response http.ResponseWriter, request *http.Request) (int, bool) {
	id, err := strconv.Atoi(request.PathValue("id"))
	if err != nil || id <= 0 {
		writeError(response, http.StatusBadRequest, "release record ID must be a positive integer")
		return 0, false
	}
	return id, true
}
