// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package pipeline

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	azdobuild "github.com/microsoft/azure-devops-go-api/azuredevops/v7/build"
)

type staticToken string

func (t staticToken) Token(context.Context) (string, error) { return string(t), nil }

type fakeBuildClient struct {
	getDefinition func(context.Context, azdobuild.GetDefinitionArgs) (*azdobuild.BuildDefinition, error)
	getTimeline   func(context.Context, azdobuild.GetBuildTimelineArgs) (*azdobuild.Timeline, error)
}

func (f fakeBuildClient) GetDefinition(ctx context.Context, args azdobuild.GetDefinitionArgs) (*azdobuild.BuildDefinition, error) {
	return f.getDefinition(ctx, args)
}

func (f fakeBuildClient) GetBuildTimeline(ctx context.Context, args azdobuild.GetBuildTimelineArgs) (*azdobuild.Timeline, error) {
	return f.getTimeline(ctx, args)
}

func TestListRecent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet || request.URL.Query().Get("definitions") != "1023" || request.URL.Query().Get("$top") != "50" {
			t.Fatalf("unexpected query: %s", request.URL.RawQuery)
		}
		_, _ = response.Write([]byte(`{"value":[` +
			`{"id":11,"status":"notStarted","queueTime":"2026-07-28T12:00:00Z",` +
			`"definition":{"id":1023},"sourceBranch":"refs/heads/microsoft/main",` +
			`"sourceVersion":"81ce9afc2b75ec4e153dd15fc3c7539b12024945",` +
			`"templateParameters":{"publishRepoPrefix":"public/"}}` +
			`]}`))
	}))
	defer server.Close()
	client, err := NewClient(server.URL, "internal", server.Client(), staticToken("test-token"))
	if err != nil {
		t.Fatal(err)
	}
	builds, err := client.ListRecent(context.Background(), 1023)
	if err != nil {
		t.Fatal(err)
	}
	if len(builds) != 1 || builds[0].ID != 11 {
		t.Fatalf("builds = %#v, want ID 11", builds)
	}
	build := builds[0]
	if build.DefinitionID != 1023 || build.TemplateParameters["publishRepoPrefix"] != "public/" ||
		build.SourceBranch != "refs/heads/microsoft/main" || build.SourceVersion == "" {

		t.Fatalf("build metadata = %#v", build)
	}
}

func TestGetFailures(t *testing.T) {
	stageID := uuid.New()
	jobID := uuid.New()
	taskID := uuid.New()
	otherID := uuid.New()
	typeStage, typeJob, typeTask := "Stage", "Job", "Task"
	nameStage, nameJob, nameTask, nameOther := "Build", "Linux arm32", "Build Images", "Cleanup"
	failed := azdobuild.TaskResultValues.Failed
	succeeded := azdobuild.TaskResultValues.Succeeded
	warning := azdobuild.IssueTypeValues.Warning
	errorIssue := azdobuild.IssueTypeValues.Error
	retrying := "retrying"
	message := "PowerShell  exited\nwith code 1"
	client, err := NewClient("https://example.invalid", "internal", http.DefaultClient, staticToken("test-token"))
	if err != nil {
		t.Fatal(err)
	}
	client.newBuildClient = func(context.Context) (buildClient, string, error) {
		return fakeBuildClient{getTimeline: func(_ context.Context, args azdobuild.GetBuildTimelineArgs) (*azdobuild.Timeline, error) {
			if args.Project == nil || *args.Project != "internal" || args.BuildId == nil || *args.BuildId != 888 {
				t.Fatalf("timeline args = %#v", args)
			}
			records := []azdobuild.TimelineRecord{
				{Id: &stageID, Type: &typeStage, Name: &nameStage, Result: &failed},
				{Id: &jobID, ParentId: &stageID, Type: &typeJob, Name: &nameJob, Result: &failed},
				{
					Id: &taskID, ParentId: &jobID, Type: &typeTask, Name: &nameTask, Result: &failed,
					Issues: &[]azdobuild.Issue{{Type: &warning, Message: &retrying}, {Type: &errorIssue, Message: &message}},
				},
				{Id: &otherID, ParentId: &jobID, Type: &typeTask, Name: &nameOther, Result: &succeeded},
			}
			return &azdobuild.Timeline{Records: &records}, nil
		}}, "test-token", nil
	}
	failures, err := client.GetFailures(context.Background(), 888)
	if err != nil {
		t.Fatal(err)
	}
	if len(failures) != 1 || failures[0].Path != "Build > Linux arm32 > Build Images" ||
		failures[0].Message != "PowerShell exited with code 1" {

		t.Fatalf("failures = %#v", failures)
	}
}

func TestGetFailuresRedactsToken(t *testing.T) {
	client, err := NewClient("https://example.invalid", "internal", http.DefaultClient, staticToken("secret-token"))
	if err != nil {
		t.Fatal(err)
	}
	client.newBuildClient = func(context.Context) (buildClient, string, error) {
		return fakeBuildClient{getTimeline: func(context.Context, azdobuild.GetBuildTimelineArgs) (*azdobuild.Timeline, error) {
			return nil, errors.New("secret-token denied")
		}}, "secret-token", nil
	}
	_, err = client.GetFailures(context.Background(), 888)
	if err == nil || strings.Contains(err.Error(), "secret-token") || !strings.Contains(err.Error(), "[REDACTED]") {
		t.Fatalf("error = %v, want redacted error", err)
	}
}

func TestGetDefinition(t *testing.T) {
	client, err := NewClient("https://example.invalid", "internal", http.DefaultClient, staticToken("test-token"))
	if err != nil {
		t.Fatal(err)
	}
	client.newBuildClient = func(context.Context) (buildClient, string, error) {
		return fakeBuildClient{getDefinition: func(_ context.Context, args azdobuild.GetDefinitionArgs) (*azdobuild.BuildDefinition, error) {
			if args.Project == nil || *args.Project != "internal" || args.DefinitionId == nil || *args.DefinitionId != 1023 {
				t.Fatalf("definition args = %#v", args)
			}
			id := 1023
			name := "microsoft-go-images (official)"
			queueStatus := azdobuild.DefinitionQueueStatusValues.Enabled
			defaultBranch := "refs/heads/microsoft/main"
			repositoryName := "microsoft-go-images"
			return &azdobuild.BuildDefinition{
				Id: idPointer(id), Name: &name, QueueStatus: &queueStatus,
				Process:    map[string]any{"yamlFilename": "eng/pipeline/go-docker-rolling-internal-pipeline.yml"},
				Repository: &azdobuild.BuildRepository{DefaultBranch: &defaultBranch, Name: &repositoryName},
			}, nil
		}}, "test-token", nil
	}
	definition, err := client.GetDefinition(context.Background(), 1023)
	if err != nil {
		t.Fatal(err)
	}
	if definition.QueueStatus != "enabled" ||
		definition.DefaultBranch != "refs/heads/microsoft/main" || definition.Repository != "microsoft-go-images" ||
		definition.YAMLPath != "eng/pipeline/go-docker-rolling-internal-pipeline.yml" {

		t.Fatalf("definition = %#v", definition)
	}
}

func TestGetDefinitionWithSDKClient(t *testing.T) {
	for _, test := range []struct {
		name        string
		failurePath string
	}{
		{name: "definition"},
		{name: "discovery outage", failurePath: "/_apis/resourceAreas"},
		{name: "definition outage", failurePath: "/internal/_apis/build/definitions/1023"},
	} {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
				if request.Header.Get("Authorization") != "Bearer test-token" {
					t.Error("SDK request did not use the configured bearer token")
					response.WriteHeader(http.StatusUnauthorized)
					return
				}
				if request.Header.Get("X-TFS-FedAuthRedirect") != "Suppress" {
					t.Error("SDK request did not suppress sign-in redirects")
				}
				if request.URL.Path == test.failurePath {
					response.Header().Set("Content-Type", "text/html")
					response.WriteHeader(http.StatusServiceUnavailable)
					fmt.Fprint(response, "<html>maintenance window: test-token</html>")
					return
				}
				response.Header().Set("Content-Type", "application/json")
				switch {
				case request.Method == http.MethodOptions && request.URL.Path == "/_apis":
					fmt.Fprint(response, `{"count":2,"value":[
						{"id":"e81700f7-3be2-46de-8624-2eb35882fcaa","area":"location","resourceName":"resourceAreas","routeTemplate":"_apis/resourceAreas/{areaId}","minVersion":"1.0","maxVersion":"7.1","releasedVersion":"7.1","resourceVersion":1},
						{"id":"dbeaf647-6167-421a-bda9-c9327b25e2e6","area":"build","resourceName":"definitions","routeTemplate":"{project}/_apis/build/definitions/{definitionId}","minVersion":"2.0","maxVersion":"7.1","releasedVersion":"7.1","resourceVersion":7}
					]}`)
				case request.Method == http.MethodGet && request.URL.Path == "/_apis/resourceAreas":
					fmt.Fprint(response, `{"count":0,"value":[]}`)
				case request.Method == http.MethodGet && request.URL.Path == "/internal/_apis/build/definitions/1023":
					fmt.Fprint(response, `{"id":1023,"name":"microsoft-go-images (official)","queueStatus":"enabled","repository":{"defaultBranch":"refs/heads/microsoft/main","name":"microsoft-go-images"},"process":{"yamlFilename":"eng/pipeline/go-docker-rolling-internal-pipeline.yml"}}`)
				default:
					t.Errorf("unexpected SDK request: %s %s", request.Method, request.URL.Path)
					http.NotFound(response, request)
				}
			}))
			defer server.Close()
			client, err := NewClient(server.URL, "internal", server.Client(), staticToken("test-token"))
			if err != nil {
				t.Fatal(err)
			}
			definition, err := client.GetDefinition(t.Context(), 1023)
			if test.failurePath != "" {
				if err == nil || !strings.Contains(err.Error(), "maintenance window") ||
					strings.Contains(err.Error(), "test-token") || !strings.Contains(err.Error(), "[REDACTED]") {

					t.Fatalf("error = %v, want redacted outage details", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if definition.QueueStatus != "enabled" || definition.DefaultBranch != "refs/heads/microsoft/main" ||
				definition.Repository != "microsoft-go-images" ||
				definition.YAMLPath != "eng/pipeline/go-docker-rolling-internal-pipeline.yml" {

				t.Fatalf("definition = %#v", definition)
			}
		})
	}
}

func idPointer(value int) *int { return &value }

func TestRunState(t *testing.T) {
	for _, test := range []struct {
		status string
		result string
		want   RunState
	}{
		{status: "notStarted", want: RunStateWaiting},
		{status: "postponed", want: RunStateWaiting},
		{status: "inProgress", want: RunStateRunning},
		{status: "completed", result: "succeeded", want: RunStateSucceeded},
		{status: "completed", result: "partiallySucceeded", want: RunStateSucceeded},
		{status: "completed", result: "failed", want: RunStateFailed},
		{status: "completed", result: "canceled", want: RunStateCanceled},
	} {
		t.Run(test.status+"/"+test.result, func(t *testing.T) {
			got, err := (&Build{Status: test.status, Result: test.result}).State()
			if err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Fatalf("State = %q, want %q", got, test.want)
			}
		})
	}
}

func TestHTTPErrorDoesNotExposeToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		http.Error(response, "denied", http.StatusUnauthorized)
	}))
	defer server.Close()
	client, err := NewClient(server.URL, "internal", server.Client(), staticToken("secret-token"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Get(context.Background(), 123)
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusUnauthorized {
		t.Fatalf("error = %v, want HTTP 401", err)
	}
	if strings.Contains(err.Error(), "secret-token") {
		t.Fatalf("error exposed token: %v", err)
	}
}

func TestGetBadRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		response.WriteHeader(http.StatusBadRequest)
		_, _ = response.Write([]byte(`{"message":"invalid build"}`))
	}))
	defer server.Close()
	client, err := NewClient(server.URL, "internal", server.Client(), staticToken("test-token"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.Get(context.Background(), 123)
	var httpErr *HTTPError
	if !errors.As(err, &httpErr) || httpErr.StatusCode != http.StatusBadRequest {
		t.Fatalf("error = %v, want HTTP 400", err)
	}
	if !strings.Contains(httpErr.Body, "invalid build") {
		t.Fatalf("error body = %q", httpErr.Body)
	}
}

func TestMalformedSuccessResponse(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
		_, _ = response.Write([]byte(`{"id":`))
	}))
	defer server.Close()
	client, err := NewClient(server.URL, "internal", server.Client(), staticToken("test-token"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Get(context.Background(), 123); err == nil || !strings.Contains(err.Error(), "decode Azure DevOps response") {
		t.Fatalf("error = %v, want malformed response error", err)
	}
}
