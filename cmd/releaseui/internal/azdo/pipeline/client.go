// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

// Package pipeline adapts the Azure DevOps Build SDK and provides the few additional REST
// operations needed by release UI workflows. It does not log tokens or authorization headers.
package pipeline

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/microsoft/azure-devops-go-api/azuredevops/v7"
	azdobuild "github.com/microsoft/azure-devops-go-api/azuredevops/v7/build"
	"github.com/microsoft/go-infra/azdo"
)

const (
	maxResponseSize   = 4 << 20
	sdkRequestTimeout = 3 * time.Minute
)

// TokenProvider acquires an Azure DevOps bearer token when a request is made.
type TokenProvider interface {
	Token(context.Context) (string, error)
}

// HTTPDoer is implemented by *http.Client and hermetic test clients.
type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

// Client accesses one Azure DevOps project.
type Client struct {
	baseURL        string
	project        string
	http           HTTPDoer
	tokens         TokenProvider
	newBuildClient func(context.Context) (buildClient, string, error)
}

type buildClient interface {
	GetDefinition(context.Context, azdobuild.GetDefinitionArgs) (*azdobuild.BuildDefinition, error)
	GetBuildTimeline(context.Context, azdobuild.GetBuildTimelineArgs) (*azdobuild.Timeline, error)
}

// Build is the release UI's stable view of an Azure Pipelines run.
type Build struct {
	ID                 int
	DefinitionID       int
	Status             string
	Result             string
	WebURL             string
	SourceBranch       string
	SourceVersion      string
	Parameters         map[string]string
	TemplateParameters map[string]any
}

// BuildFailure identifies one failed leaf in an Azure Pipelines run.
type BuildFailure struct {
	Path    string
	Message string
}

// Definition is the allowlist-relevant metadata of an Azure Pipeline definition.
type Definition struct {
	Name          string
	QueueStatus   string
	DefaultBranch string
	Repository    string
	YAMLPath      string
}

// RunState is the normalized lifecycle of an Azure Pipelines run.
type RunState string

const (
	RunStateWaiting   RunState = "waiting"
	RunStateRunning   RunState = "running"
	RunStateSucceeded RunState = "succeeded"
	RunStateFailed    RunState = "failed"
	RunStateCanceled  RunState = "canceled"
)

// HTTPError reports a non-success response without exposing authorization data.
type HTTPError struct {
	StatusCode int
	Method     string
	URL        string
	Body       string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("Azure DevOps request %s %s returned %d: %s", e.Method, e.URL, e.StatusCode, e.Body)
}

// NewClient validates and creates a client.
func NewClient(baseURL, project string, httpClient HTTPDoer, tokens TokenProvider) (*Client, error) {
	parsed, err := url.Parse(strings.TrimRight(baseURL, "/"))
	if err != nil || parsed.Scheme != "https" && parsed.Scheme != "http" || parsed.Host == "" {
		return nil, fmt.Errorf("invalid Azure DevOps base URL %q", baseURL)
	}
	if project == "" {
		return nil, errors.New("azure DevOps project must not be empty")
	}
	if httpClient == nil {
		return nil, errors.New("azure DevOps HTTP client must not be nil")
	}
	if tokens == nil {
		return nil, errors.New("azure DevOps token provider must not be nil")
	}
	client := &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		project: project,
		http:    httpClient,
		tokens:  tokens,
	}
	client.newBuildClient = client.createBuildClient
	return client, nil
}

// Get returns one pipeline run.
func (c *Client) Get(ctx context.Context, buildID int) (*Build, error) {
	if buildID <= 0 {
		return nil, errors.New("build ID must be positive")
	}
	endpoint := c.buildsURL(nil) + "/" + strconv.Itoa(buildID) + "?api-version=7.1"
	var response apiBuild
	if err := c.getJSON(ctx, endpoint, &response); err != nil {
		return nil, err
	}
	return response.build()
}

// GetFailures returns concise failure details from a completed pipeline run.
func (c *Client) GetFailures(ctx context.Context, buildID int) ([]BuildFailure, error) {
	if buildID <= 0 {
		return nil, errors.New("build ID must be positive")
	}
	client, token, err := c.newBuildClient(ctx)
	if err != nil {
		return nil, fmt.Errorf("create Azure DevOps Build client: %w", redactError(err, token))
	}
	timeline, err := client.GetBuildTimeline(ctx, azdobuild.GetBuildTimelineArgs{
		Project: &c.project, BuildId: &buildID,
	})
	if err != nil {
		return nil, fmt.Errorf("get Azure DevOps build %d timeline: %w", buildID, redactError(err, token))
	}
	if timeline == nil || timeline.Records == nil {
		return []BuildFailure{}, nil
	}
	return timelineFailures(*timeline.Records), nil
}

// GetDefinition returns read-only metadata used to verify an allowlisted pipeline target.
func (c *Client) GetDefinition(ctx context.Context, definitionID int) (*Definition, error) {
	if definitionID <= 0 {
		return nil, errors.New("pipeline definition ID must be positive")
	}
	client, token, err := c.newBuildClient(ctx)
	if err != nil {
		return nil, fmt.Errorf("create Azure DevOps Build client: %w", redactError(err, token))
	}
	response, err := client.GetDefinition(ctx, azdobuild.GetDefinitionArgs{
		Project: &c.project, DefinitionId: &definitionID,
	})
	if err != nil {
		return nil, fmt.Errorf("get Azure DevOps pipeline definition: %w", redactError(err, token))
	}
	if response == nil || response.Id == nil || *response.Id != definitionID {
		return nil, fmt.Errorf("azure DevOps returned an unexpected definition, expected %d", definitionID)
	}
	return &Definition{
		Name:          stringValue(response.Name),
		QueueStatus:   enumValue(response.QueueStatus),
		DefaultBranch: repositoryValue(response.Repository, func(repository *azdobuild.BuildRepository) *string { return repository.DefaultBranch }),
		Repository:    repositoryValue(response.Repository, func(repository *azdobuild.BuildRepository) *string { return repository.Name }),
		YAMLPath:      processString(response.Process, "yamlFilename"),
	}, nil
}

func (c *Client) createBuildClient(ctx context.Context) (buildClient, string, error) {
	token, err := c.tokens.Token(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("acquire Azure DevOps token: %w", err)
	}
	if token == "" {
		return nil, "", errors.New("azure DevOps token provider returned an empty token")
	}
	connection := azuredevops.NewAnonymousConnection(c.baseURL)
	connection.AuthorizationString = "Bearer " + token
	timeout := sdkRequestTimeout
	if httpClient, ok := c.http.(*http.Client); ok && httpClient.Timeout > 0 {
		timeout = httpClient.Timeout
	}
	connection.Timeout = &timeout
	client, err := azdo.NewBuildClient(ctx, connection)
	return client, token, err
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func enumValue[T ~string](value *T) string {
	if value == nil {
		return ""
	}
	return string(*value)
}

func repositoryValue(repository *azdobuild.BuildRepository, field func(*azdobuild.BuildRepository) *string) string {
	if repository == nil {
		return ""
	}
	return stringValue(field(repository))
}

func processString(process any, name string) string {
	fields, ok := process.(map[string]any)
	if !ok {
		return ""
	}
	value, _ := fields[name].(string)
	return value
}

func redactError(err error, token string) error {
	if err == nil || token == "" {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), token, "[REDACTED]"))
}

// ListRecent returns up to 50 recent runs of a pipeline, newest first.
func (c *Client) ListRecent(ctx context.Context, definitionID int) ([]*Build, error) {
	if definitionID <= 0 {
		return nil, errors.New("pipeline definition ID must be positive")
	}
	query := url.Values{
		"definitions": {strconv.Itoa(definitionID)},
		"queryOrder":  {"queueTimeDescending"},
		"$top":        {"50"},
		"api-version": {"7.1"},
	}
	var response struct {
		Value []apiBuild `json:"value"`
	}
	if err := c.getJSON(ctx, c.buildsURL(query), &response); err != nil {
		return nil, err
	}
	builds := make([]*Build, 0, len(response.Value))
	for _, candidate := range response.Value {
		build, err := candidate.build()
		if err != nil {
			return nil, err
		}
		builds = append(builds, build)
	}
	return builds, nil
}

// State normalizes Azure status and result values for UI workflows.
func (b *Build) State() (RunState, error) {
	switch b.Status {
	case "notStarted", "postponed", "none", "":
		return RunStateWaiting, nil
	case "inProgress", "cancelling":
		return RunStateRunning, nil
	case "completed":
		switch b.Result {
		case "succeeded", "partiallySucceeded":
			return RunStateSucceeded, nil
		case "canceled":
			return RunStateCanceled, nil
		case "failed", "none", "":
			return RunStateFailed, nil
		default:
			return "", fmt.Errorf("unknown completed build result %q", b.Result)
		}
	default:
		return "", fmt.Errorf("unknown build status %q", b.Status)
	}
}

func (c *Client) buildsURL(query url.Values) string {
	endpoint := c.baseURL + "/" + url.PathEscape(c.project) + "/_apis/build/builds"
	if len(query) != 0 {
		endpoint += "?" + query.Encode()
	}
	return endpoint
}

func (c *Client) getJSON(ctx context.Context, endpoint string, target any) error {
	return c.requestJSON(ctx, http.MethodGet, endpoint, nil, target)
}

func (c *Client) requestJSON(ctx context.Context, method, endpoint string, body []byte, target any) error {
	token, err := c.tokens.Token(ctx)
	if err != nil {
		return fmt.Errorf("acquire Azure DevOps token: %w", err)
	}
	if token == "" {
		return errors.New("azure DevOps token provider returned an empty token")
	}
	request, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("create Azure DevOps request: %w", err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", "application/json")
	if body != nil {
		request.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	response, err := c.http.Do(request)
	if err != nil {
		return fmt.Errorf("send Azure DevOps request: %w", err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(io.LimitReader(response.Body, maxResponseSize+1))
	if err != nil {
		return fmt.Errorf("read Azure DevOps response: %w", err)
	}
	if len(data) > maxResponseSize {
		return fmt.Errorf("azure DevOps response exceeds %d bytes", maxResponseSize)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		responseBody := strings.TrimSpace(string(data))
		responseBody = strings.ReplaceAll(responseBody, token, "[REDACTED]")
		return &HTTPError{
			StatusCode: response.StatusCode,
			Method:     method,
			URL:        endpoint,
			Body:       responseBody,
		}
	}
	if err := json.Unmarshal(data, target); err != nil {
		return fmt.Errorf("decode Azure DevOps response: %w", err)
	}
	return nil
}

type apiBuild struct {
	ID                 int            `json:"id"`
	Status             string         `json:"status"`
	Result             string         `json:"result"`
	SourceBranch       string         `json:"sourceBranch"`
	SourceVersion      string         `json:"sourceVersion"`
	Parameters         string         `json:"parameters"`
	TemplateParameters map[string]any `json:"templateParameters"`
	Definition         struct {
		ID int `json:"id"`
	} `json:"definition"`
	Links json.RawMessage `json:"_links"`
}

func timelineFailures(records []azdobuild.TimelineRecord) []BuildFailure {
	byID := make(map[string]azdobuild.TimelineRecord, len(records))
	for _, record := range records {
		if record.Id != nil {
			byID[record.Id.String()] = record
		}
	}

	var failed []azdobuild.TimelineRecord
	for _, typeName := range []string{"task", "job", "stage"} {
		for _, record := range records {
			if strings.EqualFold(stringValue(record.Type), typeName) &&
				strings.EqualFold(enumValue(record.Result), string(azdobuild.TaskResultValues.Failed)) {

				failed = append(failed, record)
			}
		}
		if len(failed) != 0 {
			break
		}
	}

	result := make([]BuildFailure, 0, len(failed))
	seen := make(map[string]struct{}, len(failed))
	for _, record := range failed {
		failure := BuildFailure{Path: timelineFailurePath(record, byID)}
		if record.Issues != nil {
			for _, issue := range *record.Issues {
				if !strings.EqualFold(enumValue(issue.Type), string(azdobuild.IssueTypeValues.Error)) {
					continue
				}
				failure.Message = strings.Join(strings.Fields(stringValue(issue.Message)), " ")
				if failure.Message != "" {
					break
				}
			}
		}
		key := failure.Path + "\x00" + failure.Message
		if failure.Path == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		result = append(result, failure)
	}
	sort.Slice(result, func(left, right int) bool { return result[left].Path < result[right].Path })
	return result
}

func timelineFailurePath(record azdobuild.TimelineRecord, byID map[string]azdobuild.TimelineRecord) string {
	var reversed []string
	visited := make(map[string]struct{})
	for {
		id := ""
		if record.Id != nil {
			id = record.Id.String()
		}
		if id != "" {
			if _, ok := visited[id]; ok {
				break
			}
			visited[id] = struct{}{}
		}
		switch strings.ToLower(stringValue(record.Type)) {
		case "stage", "job", "task":
			if name := stringValue(record.Name); name != "" {
				reversed = append(reversed, name)
			}
		}
		parentID := ""
		if record.ParentId != nil {
			parentID = record.ParentId.String()
		}
		parent, ok := byID[parentID]
		if !ok {
			break
		}
		record = parent
	}
	path := make([]string, len(reversed))
	for index := range reversed {
		path[len(reversed)-1-index] = reversed[index]
	}
	return strings.Join(path, " > ")
}

func (b apiBuild) build() (*Build, error) {
	if b.ID <= 0 {
		return nil, errors.New("azure DevOps response has no build ID")
	}
	parameters, err := decodeParameters(b.Parameters)
	if err != nil {
		return nil, fmt.Errorf("decode build %d parameters: %w", b.ID, err)
	}
	return &Build{
		ID:                 b.ID,
		DefinitionID:       b.Definition.ID,
		Status:             b.Status,
		Result:             b.Result,
		WebURL:             decodeWebURL(b.Links),
		SourceBranch:       b.SourceBranch,
		SourceVersion:      b.SourceVersion,
		Parameters:         parameters,
		TemplateParameters: b.TemplateParameters,
	}, nil
}

func decodeParameters(parameters string) (map[string]string, error) {
	result := make(map[string]string)
	if parameters == "" {
		return result, nil
	}
	var values map[string]json.RawMessage
	if err := json.Unmarshal([]byte(parameters), &values); err != nil {
		return nil, err
	}
	for name, raw := range values {
		var value string
		if err := json.Unmarshal(raw, &value); err == nil {
			result[name] = value
			continue
		}
		var wrapped struct {
			Value string `json:"value"`
		}
		if err := json.Unmarshal(raw, &wrapped); err != nil || wrapped.Value == "" {
			continue
		}
		result[name] = wrapped.Value
	}
	return result, nil
}

func decodeWebURL(links json.RawMessage) string {
	var value struct {
		Web struct {
			Href string `json:"href"`
		} `json:"web"`
	}
	if err := json.Unmarshal(links, &value); err != nil {
		return ""
	}
	return value.Web.Href
}
