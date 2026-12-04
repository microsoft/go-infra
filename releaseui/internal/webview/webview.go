// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

// Package webview defines the JSON models exchanged with the release UI browser.
package webview

import (
	"time"

	"github.com/microsoft/go-infra/releaseui/coordinator"
)

// Input describes one browser control.
type Input struct {
	// ID is the JSON object key accepted by Process.Prepare.
	ID string `json:"id"`

	// Type selects the browser control. The release UI currently accepts "number".
	Type string `json:"type"`

	// Label names the control.
	Label string `json:"label"`

	// Description explains the value expected from the operator.
	Description string `json:"description,omitempty"`

	// Placeholder is example text shown by an empty number input.
	Placeholder string `json:"placeholder,omitempty"`
}

// ReleaseSnapshotResponse contains the last saved process input and non-input state.
type ReleaseSnapshotResponse struct {
	Revision  int    `json:"revision"`
	InputJSON string `json:"inputJson"`
	StateJSON string `json:"stateJson"`
}

// DashboardResponse contains the release cards shown on the dashboard.
type DashboardResponse struct {
	// Ongoing contains releases until both the run has finished and the tracking item is closed.
	Ongoing []ReleaseSummary `json:"ongoing"`

	// Recent contains finished releases with closed tracking items.
	Recent []ReleaseSummary `json:"recent"`

	// RecentLimitReached indicates that the closed-record query reached its limit before grouping.
	RecentLimitReached bool `json:"recentLimitReached"`

	// TrackingError reports a failure to load one or more durable release records.
	TrackingError string `json:"trackingError,omitempty"`
}

// ReleaseSummary describes one release card on the dashboard.
type ReleaseSummary struct {
	// Mark is the short process label shown on the card.
	Mark string `json:"mark"`

	// Name is the release process name.
	Name string `json:"name"`

	// Detail provides process-specific status information.
	Detail string `json:"detail,omitempty"`

	// Status describes the release's current or final state.
	Status string `json:"status"`

	// SavedStatus preserves the last published outcome when the full view is unreadable.
	SavedStatus string `json:"savedStatus,omitempty"`

	// Closed reports the tracking item's state independently of the run outcome.
	Closed bool `json:"closed,omitempty"`

	// UpdatedAt is the last known change to the release.
	UpdatedAt time.Time `json:"updatedAt,omitzero"`

	// Href links to the release process page.
	Href string `json:"href"`

	// RecordID is the durable record's numeric identifier.
	RecordID int `json:"recordId,omitempty"`

	// RecordURL links to the record in its backing service.
	RecordURL string `json:"recordUrl,omitempty"`

	// Issue makes a record read-only without hiding its metadata or external run link.
	Issue *ReleaseIssue `json:"issue,omitempty"`
}

// ReleaseIssue explains why a record cannot be opened for execution.
type ReleaseIssue struct {
	// RecordState is the state reported by the backing service, not the external run.
	RecordState string `json:"recordState,omitempty"`

	// Message explains the problem without requiring knowledge of the storage format.
	Message string `json:"message"`

	// Guidance describes safe next steps for the operator.
	Guidance string `json:"guidance"`

	// Detail preserves the underlying error for troubleshooting.
	Detail string `json:"detail"`
}

// ProcessSummary describes one release process card.
type ProcessSummary struct {
	// ID is the stable identifier of the process opened by the card.
	ID string `json:"id"`

	// Name is the process name shown to the operator.
	Name string `json:"name"`

	// Mark is the short process label shown on the card.
	Mark string `json:"mark"`

	// Description summarizes what the process releases.
	Description string `json:"description"`

	// Href links to the process page.
	Href string `json:"href"`
}

// CheckStatus is the result of one preflight check.
type CheckStatus string

const (
	// CheckStatusPassed means the check found no readiness problem.
	CheckStatusPassed CheckStatus = "passed"

	// CheckStatusWarning means planning may continue but the operator should review the details.
	CheckStatusWarning CheckStatus = "warning"

	// CheckStatusUnavailable means the release cannot proceed.
	CheckStatusUnavailable CheckStatus = "unavailable"
)

// PreflightCheck describes one release-readiness check.
type PreflightCheck struct {
	// ID is the stable identifier of the check.
	ID string `json:"id"`

	// Name labels the check for the operator.
	Name string `json:"name"`

	// Status is the result of the check.
	Status CheckStatus `json:"status"`

	// Details explains the result.
	Details string `json:"details"`
}

// PreflightReport describes whether the selected process is ready to plan and execute.
type PreflightReport struct {
	// ExternalExecutionEnabled reports whether the prepared release may call external services.
	ExternalExecutionEnabled bool `json:"externalExecutionEnabled"`

	// PlanningEnabled reports whether the operator may prepare a release plan.
	PlanningEnabled bool `json:"planningEnabled"`

	// Checks contains the individual readiness results.
	Checks []PreflightCheck `json:"checks"`
}

// ReleaseStartRequest confirms that the operator reviewed a particular release plan.
type ReleaseStartRequest struct {
	// PlanDigest identifies the exact plan that the operator reviewed.
	PlanDigest string `json:"planDigest"`

	// Confirmed records the operator's approval of external actions.
	Confirmed bool `json:"confirmed"`

	// Revision is required when resuming an existing record.
	Revision int `json:"revision,omitempty"`
	RecordID int `json:"recordId,omitempty"`
}

// ReleaseViewResponse contains display data and whether the release can be resumed.
type ReleaseViewResponse[T any] struct {
	Record    T    `json:"record"`
	CanResume bool `json:"canResume"`
	// Status also distinguishes interrupted and stale records from running releases.
	Status string `json:"status"`
	// Live is present only for this record's local runner.
	Live *coordinator.Snapshot `json:"live,omitempty"`
	// UnsavedOutcome is the local final progress when saving the outcome failed.
	UnsavedOutcome *coordinator.Snapshot `json:"unsavedOutcome,omitempty"`
}

// ReleaseRecordExport is the portable representation of a durable release record.
type ReleaseRecordExport[R any] struct {
	// ID is the record's numeric identifier.
	ID int `json:"id"`

	// Revision is the optimistic concurrency revision of the record.
	Revision int `json:"revision"`

	// URL links to the record in its backing service.
	URL string `json:"url"`

	// Run contains the persisted release state.
	Run R `json:"run"`
}
