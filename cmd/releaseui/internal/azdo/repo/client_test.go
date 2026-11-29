// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package repo

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	azdogit "github.com/microsoft/azure-devops-go-api/azuredevops/v7/git"
)

type staticToken string

func (t staticToken) Token(context.Context) (string, error) { return string(t), nil }

type fakeGitClient struct {
	getCommit func(context.Context, azdogit.GetCommitArgs) (*azdogit.GitCommit, error)
	getItem   func(context.Context, azdogit.GetItemArgs) (*azdogit.GitItem, error)
	getRefs   func(context.Context, azdogit.GetRefsArgs) (*azdogit.GetRefsResponseValue, error)
}

func (f *fakeGitClient) GetCommit(ctx context.Context, args azdogit.GetCommitArgs) (*azdogit.GitCommit, error) {
	if f.getCommit == nil {
		return nil, errors.New("unexpected GetCommit call")
	}
	return f.getCommit(ctx, args)
}

func (f *fakeGitClient) GetItem(ctx context.Context, args azdogit.GetItemArgs) (*azdogit.GitItem, error) {
	if f.getItem == nil {
		return nil, errors.New("unexpected GetItem call")
	}
	return f.getItem(ctx, args)
}

func (f *fakeGitClient) GetRefs(ctx context.Context, args azdogit.GetRefsArgs) (*azdogit.GetRefsResponseValue, error) {
	if f.getRefs == nil {
		return nil, errors.New("unexpected GetRefs call")
	}
	return f.getRefs(ctx, args)
}

func newTestClient(t *testing.T, sdk *fakeGitClient) *Client {
	t.Helper()
	client, err := NewClient("https://example.invalid", "internal", "microsoft-go-images", staticToken("test-token"))
	if err != nil {
		t.Fatal(err)
	}
	client.newGitClient = func(context.Context) (gitClient, string, error) {
		return sdk, "test-token", nil
	}
	return client
}

func pointer[T any](value T) *T { return &value }

func TestGetJSONFileAtCommit(t *testing.T) {
	const commit = "81ce9afc2b75ec4e153dd15fc3c7539b12024945"
	client := newTestClient(t, &fakeGitClient{getItem: func(_ context.Context, args azdogit.GetItemArgs) (*azdogit.GitItem, error) {
		if args.Project == nil || *args.Project != "internal" || args.RepositoryId == nil || *args.RepositoryId != "microsoft-go-images" ||
			args.Path == nil || *args.Path != "/src/microsoft/versions.json" || args.VersionDescriptor == nil ||
			args.VersionDescriptor.Version == nil || *args.VersionDescriptor.Version != commit ||
			args.VersionDescriptor.VersionType == nil || *args.VersionDescriptor.VersionType != azdogit.GitVersionTypeValues.Commit ||
			args.IncludeContent == nil || !*args.IncludeContent {

			t.Fatalf("item args = %#v", args)
		}
		return &azdogit.GitItem{Content: pointer(`{"1.26":{"version":"1.26.5","revision":"2"}}`)}, nil
	}})
	var model map[string]struct {
		Version  string `json:"version"`
		Revision string `json:"revision"`
	}
	if err := client.GetJSONFileAtCommit(context.Background(), "/src/microsoft/versions.json", commit, &model); err != nil {
		t.Fatal(err)
	}
	if model["1.26"].Version != "1.26.5" || model["1.26"].Revision != "2" {
		t.Fatalf("model = %#v", model)
	}
}

func TestVerifyCommit(t *testing.T) {
	const commit = "81ce9afc2b75ec4e153dd15fc3c7539b12024945"
	client := newTestClient(t, &fakeGitClient{getCommit: func(_ context.Context, args azdogit.GetCommitArgs) (*azdogit.GitCommit, error) {
		if args.CommitId == nil || *args.CommitId != commit || args.Project == nil || *args.Project != "internal" ||
			args.RepositoryId == nil || *args.RepositoryId != "microsoft-go-images" {

			t.Fatalf("commit args = %#v", args)
		}
		return &azdogit.GitCommit{CommitId: pointer(strings.ToUpper(commit))}, nil
	}})
	if err := client.VerifyCommit(context.Background(), commit); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyCommitWithSDKClient(t *testing.T) {
	const commit = "81ce9afc2b75ec4e153dd15fc3c7539b12024945"
	for _, outage := range []bool{false, true} {
		t.Run(fmt.Sprintf("outage=%t", outage), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
				if request.Header.Get("Authorization") != "Bearer test-token" {
					t.Error("SDK request did not use the configured bearer token")
					response.WriteHeader(http.StatusUnauthorized)
					return
				}
				if request.Header.Get("X-TFS-FedAuthRedirect") != "Suppress" {
					t.Error("SDK request did not suppress sign-in redirects")
				}
				response.Header().Set("Content-Type", "application/json")
				switch {
				case request.Method == http.MethodOptions && request.URL.Path == "/_apis":
					fmt.Fprint(response, `{"count":2,"value":[
						{"id":"e81700f7-3be2-46de-8624-2eb35882fcaa","area":"location","resourceName":"resourceAreas","routeTemplate":"_apis/resourceAreas/{areaId}","minVersion":"1.0","maxVersion":"7.1","releasedVersion":"7.1","resourceVersion":1},
						{"id":"c2570c3b-5b3f-41b8-98bf-5407bfde8d58","area":"git","resourceName":"commits","routeTemplate":"{project}/_apis/git/repositories/{repositoryId}/commits/{commitId}","minVersion":"1.0","maxVersion":"7.1","releasedVersion":"7.1","resourceVersion":1}
					]}`)
				case request.Method == http.MethodGet && request.URL.Path == "/_apis/resourceAreas":
					fmt.Fprint(response, `{"count":0,"value":[]}`)
				case request.Method == http.MethodGet && request.URL.Path == "/internal/_apis/git/repositories/microsoft-go-images/commits/"+commit:
					if outage {
						response.Header().Set("Content-Type", "text/html")
						response.WriteHeader(http.StatusServiceUnavailable)
						fmt.Fprint(response, "<html>maintenance window: test-token</html>")
						return
					}
					fmt.Fprintf(response, `{"commitId":%q}`, commit)
				default:
					t.Errorf("unexpected SDK request: %s %s", request.Method, request.URL.Path)
					http.NotFound(response, request)
				}
			}))
			defer server.Close()
			client, err := NewClient(server.URL, "internal", "microsoft-go-images", staticToken("test-token"))
			if err != nil {
				t.Fatal(err)
			}
			err = client.VerifyCommit(t.Context(), commit)
			if outage {
				if err == nil || !strings.Contains(err.Error(), "maintenance window") ||
					strings.Contains(err.Error(), "test-token") || !strings.Contains(err.Error(), "[REDACTED]") {

					t.Fatalf("error = %v, want redacted outage details", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestGetBranchTip(t *testing.T) {
	const commit = "81ce9afc2b75ec4e153dd15fc3c7539b12024945"
	client := newTestClient(t, &fakeGitClient{getRefs: func(_ context.Context, args azdogit.GetRefsArgs) (*azdogit.GetRefsResponseValue, error) {
		if args.Filter == nil || *args.Filter != "heads/microsoft/main" {
			t.Fatalf("refs args = %#v", args)
		}
		return &azdogit.GetRefsResponseValue{Value: []azdogit.GitRef{{
			Name: pointer("refs/heads/microsoft/main"), ObjectId: pointer(strings.ToUpper(commit)),
		}}}, nil
	}})
	tip, err := client.GetBranchTip(context.Background(), "refs/heads/microsoft/main")
	if err != nil {
		t.Fatal(err)
	}
	if tip.Name != "refs/heads/microsoft/main" || tip.ObjectID != commit {
		t.Fatalf("tip = %#v", tip)
	}
}

func TestGetBranchTipRejectsUnexpectedResponse(t *testing.T) {
	for _, test := range []struct {
		name  string
		value []azdogit.GitRef
	}{
		{name: "missing"},
		{name: "ambiguous", value: []azdogit.GitRef{
			{Name: pointer("refs/heads/microsoft/main"), ObjectId: pointer("81ce9afc2b75ec4e153dd15fc3c7539b12024945")},
			{Name: pointer("refs/heads/microsoft/main-old"), ObjectId: pointer("2ef65db89e42942c24e3d8f0b8a8eb52bc86857a")},
		}},
		{name: "wrong ref", value: []azdogit.GitRef{{
			Name: pointer("refs/heads/main"), ObjectId: pointer("81ce9afc2b75ec4e153dd15fc3c7539b12024945"),
		}}},
		{name: "malformed commit", value: []azdogit.GitRef{{
			Name: pointer("refs/heads/microsoft/main"), ObjectId: pointer("not-a-commit"),
		}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := newTestClient(t, &fakeGitClient{getRefs: func(context.Context, azdogit.GetRefsArgs) (*azdogit.GetRefsResponseValue, error) {
				return &azdogit.GetRefsResponseValue{Value: test.value}, nil
			}})
			if _, err := client.GetBranchTip(context.Background(), "microsoft/main"); err == nil {
				t.Fatal("unexpected branch response was accepted")
			}
		})
	}
}

func TestGetJSONFileAtCommitRedactsToken(t *testing.T) {
	client := newTestClient(t, &fakeGitClient{getItem: func(context.Context, azdogit.GetItemArgs) (*azdogit.GitItem, error) {
		return nil, errors.New("denied test-token")
	}})
	err := client.GetJSONFileAtCommit(context.Background(), "/src/microsoft/versions.json", "81ce9afc2b75ec4e153dd15fc3c7539b12024945", &map[string]any{})
	if err == nil || strings.Contains(err.Error(), "test-token") || !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("error = %v", err)
	}
}
