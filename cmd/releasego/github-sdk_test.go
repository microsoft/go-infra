// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/microsoft/go-infra/buildmodel/buildassets"
	"github.com/microsoft/go-infra/subcmd"
)

type githubTestTransport func(*http.Request) (*http.Response, error)

func (f githubTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func newReleaseGitHubServer(t *testing.T, handler http.HandlerFunc) {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			t.Error("missing GitHub authorization")
		}
		if r.URL.Path != "/graphql" && r.Header.Get("X-GitHub-Api-Version") != "2022-11-28" {
			t.Error("REST API version changed unexpectedly")
		}
		handler(w, r)
	}))
	t.Cleanup(s.Close)
	u, err := url.Parse(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	base := s.Client().Transport
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	// Commands construct their own clients. Intercept both REST API and
	// upload requests so no test can contact GitHub or publish anything.
	http.DefaultTransport = githubTestTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "api.github.com" && r.URL.Host != "uploads.github.com" {
			return nil, errors.New("unexpected external request in release test")
		}
		r = r.Clone(r.Context())
		r.URL.Scheme, r.URL.Host = u.Scheme, u.Host
		return base.RoundTrip(r)
	})
}

func releaseGitHubJSON(t *testing.T, w http.ResponseWriter, status int, body string) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := io.WriteString(w, body); err != nil {
		t.Error(err)
	}
}

func runGitHubCommand(t *testing.T, handler func(subcmd.ParseFunc) error, args ...string) error {
	t.Helper()
	old, usage := flag.CommandLine, flag.Usage
	defer func() { flag.CommandLine, flag.Usage = old, usage }()
	flag.CommandLine = flag.NewFlagSet(t.Name(), flag.ContinueOnError)
	flag.CommandLine.SetOutput(io.Discard)
	flag.Usage = func() {}
	return handler(func() error {
		return flag.CommandLine.Parse(append([]string{"-github-pat=test-token"}, args...))
	})
}

func TestGitHubTagRequest(t *testing.T) {
	var created atomic.Bool
	newReleaseGitHubServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/repos/o/r/git/refs" {
			t.Errorf("unexpected tag request: %s %s", r.Method, r.URL.Path)
		}
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil || !reflect.DeepEqual(body, map[string]any{"ref": "refs/tags/v1.26.1-1", "sha": "commit-sha"}) {
			t.Errorf("wrong tag payload: %v", body)
		}
		created.Store(true)
		releaseGitHubJSON(t, w, http.StatusCreated, `{"ref":"refs/tags/v1.26.1-1","object":{"sha":"commit-sha"}}`)
	})
	if err := runGitHubCommand(t, handleTag, "-repo=o/r", "-tag=v1.26.1-1", "-commit=commit-sha"); err != nil {
		t.Fatal(err)
	}
	if !created.Load() {
		t.Fatal("tag was not created")
	}
}

func TestGitHubReleaseDayIssueRequest(t *testing.T) {
	var created, pinned atomic.Bool
	newReleaseGitHubServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues":
			var body struct {
				Title, Body string
				Labels      []string
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || !strings.HasSuffix(body.Title, " releases: 1.26.1-1, 1.27.0-1") || !strings.Contains(body.Body, "/cc @runner") || !reflect.DeepEqual(body.Labels, []string{"Area-Release"}) {
				t.Errorf("wrong release issue payload: %+v", body)
			}
			created.Store(true)
			releaseGitHubJSON(t, w, http.StatusCreated, `{"number":42,"node_id":"I_tracker","html_url":"https://github.com/o/r/issues/42"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			query := readReleaseIssuePinQuery(t, r)
			if strings.Contains(query, "repository(owner:") {
				releaseGitHubJSON(t, w, http.StatusOK, noPinnedIssuesResponse)
				return
			}
			if !created.Load() {
				t.Error("attempted to pin before creating the tracker")
			}
			if strings.Contains(query, "mutation") {
				if !strings.Contains(query, "updateIssuePin: pinIssue(") {
					t.Errorf("unexpected mutation: %s", query)
				}
				pinned.Store(true)
				releaseGitHubJSON(t, w, http.StatusOK, `{"data":{"updateIssuePin":{"issue":{"id":"I_tracker","isPinned":true}}}}`)
			} else {
				releaseGitHubJSON(t, w, http.StatusOK, `{"data":{"node":{"id":"I_tracker","state":"OPEN","isPinned":false,"repository":{"pinnedIssues":{"totalCount":2}}}}}`)
			}
		default:
			t.Errorf("unexpected issue request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	if err := runGitHubCommand(t, handleCreateReleaseDayIssue, "-repo=o/r", "-releases=1.27.0-1,1.26.1-1", "-notify=runner"); err != nil {
		t.Fatal(err)
	}
	if !created.Load() || !pinned.Load() {
		t.Fatal("release tracking issue was not created and pinned")
	}
}

func TestGitHubCreatePatchRelease(t *testing.T) {
	for _, tc := range []struct {
		name    string
		module  string
		minor   bool
		wantTag string
		wantErr string
	}{
		{name: "default root", wantTag: "v0.0.18"},
		{name: "root minor", module: ".", minor: true, wantTag: "v0.1.0"},
		{name: "nested patch", module: "goinstallscript", wantTag: "goinstallscript/v1.3.11"},
		{name: "nested minor", module: "goinstallscript", minor: true, wantTag: "goinstallscript/v1.4.0"},
		{name: "telemetry", module: "telemetry", wantTag: "telemetry/v0.1.3"},
		{name: "nested config", module: "telemetry/config", wantTag: "telemetry/config/v0.2.4"},
		{name: "signgo command", module: "cmd/signgo", wantTag: "cmd/signgo/v0.1.1"},
		{name: "no stable release", module: "assets", wantErr: "no published stable release"},
		{name: "invalid module", module: "eng", wantErr: "unsupported module"},
	} {
		for _, dryRun := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/dry=%v", tc.name, dryRun), func(t *testing.T) {
				var created atomic.Bool
				var pages atomic.Int32
				newReleaseGitHubServer(t, func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r":
						releaseGitHubJSON(t, w, 200, `{"default_branch":"main"}`)
					case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/releases":
						pages.Add(1)
						if r.URL.Query().Get("page") == "" {
							w.Header().Set("Link", `<https://api.github.com/repos/o/r/releases?page=2>; rel="next"`)
							releaseGitHubJSON(t, w, 200, `[
							{"tag_name":"goinstallscript/v1.3.9"},
							{"tag_name":"v0.0.17"},
							{"tag_name":"cmd/signgo/v0.1.0"},
							{"tag_name":"telemetry/config/v0.2.3"},
							{"tag_name":"telemetry/v0.1.2"},
							{"tag_name":"goinstallscript/v9.0.0","draft":true},
							{"tag_name":"v9.0.0","prerelease":true},
							{"tag_name":"assets/v0.1.0-rc.1"},
							{"tag_name":"assets/v0.1.0","draft":true}
						]`)
						} else {
							if r.URL.Query().Get("page") != "2" {
								t.Errorf("unexpected release page: %s", r.URL.RawQuery)
							}
							releaseGitHubJSON(t, w, 200, `[
							{"tag_name":"goinstallscript/v1.3.10"},
							{"tag_name":"goinstallscript/v2.0.0-rc.1"},
							{"tag_name":"goinstallscript/v8.0.0","prerelease":true},
							{"tag_name":"goinstallscript/v9.0.0+build"},
							{"tag_name":"v0.0.9"},
							{"tag_name":"telemetry/config/v0.2.2"}
						]`)
						}
					case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/releases":
						var body map[string]any
						if json.NewDecoder(r.Body).Decode(&body) != nil || !reflect.DeepEqual(body, map[string]any{
							"tag_name": tc.wantTag, "name": tc.wantTag, "target_commitish": "main", "generate_release_notes": true,
						}) {

							t.Errorf("wrong patch release payload: %v", body)
						}
						created.Store(true)
						releaseGitHubJSON(t, w, 201, fmt.Sprintf(`{"id":8,"tag_name":%q,"html_url":%q}`, tc.wantTag, "https://github.com/o/r/releases/tag/"+tc.wantTag))
					default:
						t.Errorf("unexpected release request: %s %s", r.Method, r.URL.Path)
						http.NotFound(w, r)
					}
				})
				args := []string{"-repo=o/r", fmt.Sprintf("-dry-run=%v", dryRun), fmt.Sprintf("-minor=%v", tc.minor)}
				if tc.module != "" {
					args = append(args, "-module="+tc.module)
				}
				err := runGitHubCommand(t, handleCreateGoInfraPatch, args...)
				if tc.wantErr != "" {
					if err == nil || !strings.Contains(err.Error(), tc.wantErr) || created.Load() {
						t.Fatalf("release created=%v, error=%v, want error containing %q", created.Load(), err, tc.wantErr)
					}
					return
				}
				if err != nil || created.Load() == dryRun || pages.Load() != 2 {
					t.Fatalf("release created=%v, dryRun=%v, pages=%v, error=%v", created.Load(), dryRun, pages.Load(), err)
				}
			})
		}
	}
}

func TestGitHubReleaseLifecycle(t *testing.T) {
	for _, tt := range []struct {
		name       string
		catalog    bool
		failUpload bool
	}{
		{"legacy", false, false},
		{"source catalog", true, false},
		{"upload failure", true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			assets := buildassets.BuildAssets{GoSrcURL: "https://example.invalid/go.src.tar.gz"}
			names := []string{"go.src.tar.gz", "go.src.tar.gz.sha256", "go.src.tar.gz.sig"}
			if tt.catalog {
				assets.GoSrcAuthenticodeCatalogURL = "https://example.invalid/catalogs/published.src.tar.gz.cat"
				names = append(names, "published.src.tar.gz.cat")
			}
			for _, name := range names {
				if err := os.WriteFile(filepath.Join(dir, name), []byte("artifact data"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			assetFile := filepath.Join(dir, "assets.json")
			data, err := json.Marshal(assets)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(assetFile, data, 0o600); err != nil {
				t.Fatal(err)
			}
			var created, published, deleted atomic.Bool
			var uploads atomic.Int32
			newReleaseGitHubServer(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/releases":
					var body map[string]any
					if json.NewDecoder(r.Body).Decode(&body) != nil || !reflect.DeepEqual(body, map[string]any{"tag_name": "v1.26.1-1", "name": "v1.26.1-1", "generate_release_notes": true, "draft": true}) {
						t.Errorf("wrong draft payload: %v", body)
					}
					created.Store(true)
					releaseGitHubJSON(t, w, 201, `{"id":8,"draft":true}`)
				case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/releases/8/assets":
					if !created.Load() || published.Load() || r.URL.Query().Get("name") == "" {
						t.Error("asset not uploaded to a draft release")
					}
					if tt.failUpload {
						releaseGitHubJSON(t, w, 500, `{"message":"upload failed"}`)
						return
					}
					uploads.Add(1)
					releaseGitHubJSON(t, w, 201, `{"id":9}`)
				case r.Method == http.MethodPatch && r.URL.Path == "/repos/o/r/releases/8":
					var body map[string]any
					if json.NewDecoder(r.Body).Decode(&body) != nil || !reflect.DeepEqual(body, map[string]any{"draft": false}) {
						t.Errorf("publish changed more than the draft flag: %v", body)
					}
					if int(uploads.Load()) != len(names)+1 {
						t.Error("release published before all assets were uploaded")
					}
					published.Store(true)
					releaseGitHubJSON(t, w, 200, `{"id":8,"draft":false,"html_url":"https://github.com/o/r/releases/tag/v1.26.1-1"}`)
				case r.Method == http.MethodDelete && r.URL.Path == "/repos/o/r/releases/8":
					deleted.Store(true)
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected release request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
				}
			})
			err = runGitHubCommand(t, handleRepoRelease, "-repo=o/r", "-tag=v1.26.1-1", "-build-dir="+dir, "-build-asset-json="+assetFile)
			if (err != nil) != tt.failUpload || !created.Load() || published.Load() == tt.failUpload || deleted.Load() != tt.failUpload {
				t.Fatalf("release state: created=%v published=%v deleted=%v error=%v", created.Load(), published.Load(), deleted.Load(), err)
			}
		})
	}
}

func TestGitHubUpdateDLRequests(t *testing.T) {
	var updated, pull atomic.Bool
	var mutations atomic.Int32
	assetJSON := `{"version":"1.26.1-1"}`
	oldUpdateDLRepo := updateDLRepo
	t.Cleanup(func() { updateDLRepo = oldUpdateDLRepo })
	updateDLRepo = func(update dlRepoUpdate) error {
		if update.RepoURL != "https://github.com/o/dl.git" || update.Auther == nil {
			t.Errorf("unexpected repository URL or missing authentication: %q", update.RepoURL)
		}
		if update.Auther != nil {
			u, err := url.Parse(update.Auther.InsertAuth(update.RepoURL))
			if err != nil {
				t.Fatal(err)
			}
			password, ok := u.User.Password()
			if u.User.Username() != "_" || !ok || password != "test-token" {
				t.Error("Git URL did not include the supplied PAT")
			}
		}
		if update.DryRun || update.KeepClone {
			t.Errorf("unexpected run modes: dryRun=%v keepClone=%v", update.DryRun, update.KeepClone)
		}
		if !strings.HasPrefix(update.Branch, "dev/auto-sync-dl/msgo-1.26.1-1/") || update.Title == "" {
			t.Errorf("unexpected branch or title: branch=%q title=%q", update.Branch, update.Title)
		}
		if len(update.Releases) != 1 || update.Releases[0].Version != "1.26.1-1" || string(update.Releases[0].AssetsJSON) != assetJSON {
			t.Errorf("unexpected releases: %+v", update.Releases)
		}
		updated.Store(true)
		return nil
	}
	newReleaseGitHubServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/releases/releases/tags/v1.26.1-1":
			releaseGitHubJSON(t, w, 200, `{"assets":[{"id":9,"name":"assets.json"}]}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/releases/releases/assets/9":
			if _, err := io.WriteString(w, assetJSON); err != nil {
				t.Error(err)
			}
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/dl/pulls":
			var body struct{ Head, Base, Title, Body string }
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.Base != "main" || !strings.HasPrefix(body.Head, "dev/auto-sync-dl/msgo-1.26.1-1/") || body.Title == "" || body.Body == "" {
				t.Errorf("wrong PR payload: %+v", body)
			}
			pull.Store(true)
			releaseGitHubJSON(t, w, 201, `{"number":42,"node_id":"PR_node","html_url":"https://github.com/o/lab/pull/42"}`)
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			mutations.Add(1)
			releaseGitHubJSON(t, w, 200, `{"data":{}}`)
		default:
			t.Errorf("unexpected update-dl request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	if err := runGitHubCommand(t, updateDL, "-repo=o/dl", "-go-repo=o/releases", "-versions=1.26.1-1", "-github-reviewer-pat=reviewer-token"); err != nil {
		t.Fatal(err)
	}
	if !updated.Load() || !pull.Load() || mutations.Load() != 2 {
		t.Fatal("update-dl did not complete its release workflow")
	}
}

func TestGitHubUpdateDLDryRunRequests(t *testing.T) {
	for _, token := range []string{"", "test-token"} {
		t.Run("token="+token, func(t *testing.T) {
			oldTransport, oldUpdate := http.DefaultTransport, updateDLRepo
			t.Cleanup(func() {
				http.DefaultTransport, updateDLRepo = oldTransport, oldUpdate
			})
			http.DefaultTransport = githubTestTransport(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet {
					t.Fatalf("dry run attempted %s request", r.Method)
				}
				var body string
				switch r.URL.Path {
				case "/repos/o/releases/releases/tags/v1.26.1-1":
					body = `{"assets":[{"id":9,"name":"assets.json"}]}`
				case "/repos/o/releases/releases/assets/9":
					body = `{"version":"1.26.1-1"}`
				default:
					t.Fatalf("unexpected request: %s", r.URL)
				}
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body:       io.NopCloser(strings.NewReader(body)),
					Request:    r,
				}, nil
			})
			updated := false
			updateDLRepo = func(update dlRepoUpdate) error {
				updated = true
				if !update.DryRun || (update.Auther == nil) != (token == "") {
					t.Error("dry run did not preserve the supplied authentication")
				}
				if update.Auther != nil {
					u, err := url.Parse(update.Auther.InsertAuth(update.RepoURL))
					if err != nil {
						t.Fatal(err)
					}
					password, ok := u.User.Password()
					if !ok || password != token {
						t.Error("dry run Git URL did not include the supplied PAT")
					}
				}
				return nil
			}
			if err := runGitHubCommand(t, updateDL, "-n", "-repo=o/dl", "-go-repo=o/releases",
				"-versions=1.26.1-1", "-github-pat="+token); err != nil {
				t.Fatal(err)
			}
			if !updated {
				t.Fatal("dry run did not update the repository")
			}
		})
	}
}
