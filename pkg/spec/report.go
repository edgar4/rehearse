// SPDX-License-Identifier: Apache-2.0

package spec

import (
	"slices"
	"time"
)

const ReportVersion = "1alpha2"

type Outcome string

const (
	OutcomePassed       Outcome = "passed"
	OutcomeFailed       Outcome = "failed"
	OutcomeError        Outcome = "error"
	OutcomeCancelled    Outcome = "cancelled"
	OutcomeInconclusive Outcome = "inconclusive"
)

type Status string

const (
	StatusPassed        Status = "passed"
	StatusFailed        Status = "failed"
	StatusError         Status = "error"
	StatusSkipped       Status = "skipped"
	StatusCancelled     Status = "cancelled"
	StatusUnknown       Status = "unknown"
	StatusNotApplicable Status = "not-applicable"

	CleanupCompleted  = "completed"
	CleanupIncomplete = "incomplete"
	CleanupNotNeeded  = "not-needed"

	SafetySatisfied = "satisfied"
	SafetyViolation = "violation"
	SafetyUnknown   = "unknown"
)

type Report struct {
	SchemaVersion string          `json:"schemaVersion"`
	RunID         string          `json:"runId"`
	PlanName      string          `json:"planName"`
	PlanSHA256    string          `json:"planSha256"`
	PolicySHA256  string          `json:"policySha256"`
	EngineVersion string          `json:"engineVersion"`
	Platform      string          `json:"platform"`
	Scope         string          `json:"scope"`
	Outcome       Outcome         `json:"outcome"`
	StartedAt     time.Time       `json:"startedAt"`
	FinishedAt    time.Time       `json:"finishedAt"`
	Adapters      []LockedAdapter `json:"adapters"`
	// RecoveryTarget is the moment that was asked for.
	RecoveryTarget     *time.Time       `json:"recoveryTarget,omitempty"`
	RecoveryPoints     []RecoveryPoint  `json:"recoveryPoints"`
	Steps              []TaskResult     `json:"steps"`
	Checks             []TaskResult     `json:"checks"`
	Objectives         ObjectiveResults `json:"objectives"`
	RecoveryDurationMs *int64           `json:"recoveryDurationMs"`
	Cleanup            CleanupResult    `json:"cleanup"`
	Safety             SafetyResult     `json:"safety"`
	Limitations        []string         `json:"limitations"`
	Causes             []Error          `json:"causes"`
	ExitCode           int              `json:"exitCode"`
}

type LockedAdapter struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

type RecoveryPoint struct {
	SourceID         string     `json:"sourceId"`
	PointID          string     `json:"pointId"`
	RecoveredAt      *time.Time `json:"recoveredAt"`
	Provenance       string     `json:"provenance"`
	SHA256           *string    `json:"sha256"`
	SizeBytes        int64      `json:"sizeBytes"`
	ConsistencyGroup *string    `json:"consistencyGroup,omitempty"`
	FetchDurationMs  *int64     `json:"fetchDurationMs,omitempty"`
	// Parts are the backups and logs that lead to this point, oldest first.
	Parts []PointPart `json:"parts,omitempty"`
}

type PointPart struct {
	ID          string    `json:"id"`
	Type        string    `json:"type"`
	RecoveredAt time.Time `json:"recoveredAt"`
	SHA256      string    `json:"sha256"`
	SizeBytes   int64     `json:"sizeBytes"`
}

type TaskResult struct {
	ID         string `json:"id"`
	Adapter    string `json:"adapter"`
	Status     Status `json:"status"`
	DurationMs int64  `json:"durationMs"`
	Code       Code   `json:"code"`
	Message    string `json:"message,omitempty"`
	Required   bool   `json:"required"`
	Category   string `json:"category"`
}

type ObjectiveResults struct {
	RTO ObjectiveResult `json:"rto"`
	RPO ObjectiveResult `json:"rpo"`
	// Skew is new in 1alpha2.
	Skew ObjectiveResult `json:"skew,omitzero"`
}

type NamedObjective struct {
	ID, Name string
	ObjectiveResult
}

// Set lists the objectives that the plan has.
func (o ObjectiveResults) Set() []NamedObjective {
	return slices.DeleteFunc([]NamedObjective{{"rto", "recovery time", o.RTO}, {"rpo", "backup age", o.RPO}, {"skew", "recovery point spread", o.Skew}},
		func(x NamedObjective) bool { return x.Status == StatusNotApplicable || x.Status == "" })
}

type ObjectiveResult struct {
	Status     Status `json:"status"`
	TargetMs   *int64 `json:"targetMs"`
	ObservedMs *int64 `json:"observedMs"`
}

type CleanupResult struct {
	Status               string   `json:"status"`
	DurationMs           int64    `json:"durationMs"`
	RemainingResourceIDs []string `json:"remainingResourceIds"`
}

type SafetyResult struct {
	Status       string   `json:"status"`
	Capabilities []string `json:"capabilities"`
}
