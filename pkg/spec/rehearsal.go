// SPDX-License-Identifier: Apache-2.0

package spec

import "time"

const (
	RehearsalVersion = "thawtest/v1alpha2"
	RehearsalKind    = "RecoveryRehearsal"
)

// Rehearsal runs registered plans on several machines as one test.
type Rehearsal struct {
	APIVersion string        `json:"apiVersion"`
	Kind       string        `json:"kind"`
	Metadata   Metadata      `json:"metadata"`
	Spec       RehearsalSpec `json:"spec"`
}

type RehearsalSpec struct {
	Members []Member `json:"members"`
	// RecoveryPoint replaces the one in the plans of all members.
	RecoveryPoint *TargetPoint      `json:"recoveryPoint,omitempty"`
	Objectives    *Objectives       `json:"objectives,omitempty"`
	Policies      RehearsalPolicies `json:"policies"`
}

type Member struct {
	ID string `json:"id"`
	// Machine is a name. The operator says where it is.
	Machine string `json:"machine"`
	Plan    string `json:"plan"`
	// SHA256 is the digest that the plan must have on the machine.
	SHA256    string   `json:"sha256,omitempty"`
	DependsOn []string `json:"dependsOn,omitempty"`
}

type RehearsalPolicies struct {
	MaxDuration Duration `json:"maxDuration"`
}

type RehearsalReport struct {
	SchemaVersion   string           `json:"schemaVersion"`
	RehearsalID     string           `json:"rehearsalId"`
	Name            string           `json:"name"`
	RehearsalSHA256 string           `json:"rehearsalSha256"`
	EngineVersion   string           `json:"engineVersion"`
	Platform        string           `json:"platform"`
	Outcome         Outcome          `json:"outcome"`
	StartedAt       time.Time        `json:"startedAt"`
	FinishedAt      time.Time        `json:"finishedAt"`
	RecoveryTarget  *time.Time       `json:"recoveryTarget,omitempty"`
	Members         []MemberResult   `json:"members"`
	Objectives      ObjectiveResults `json:"objectives"`
	// RecoveryDurationMs ends when the last member was verified.
	RecoveryDurationMs *int64   `json:"recoveryDurationMs"`
	Limitations        []string `json:"limitations"`
	Causes             []Error  `json:"causes"`
	ExitCode           int      `json:"exitCode"`
}

type MemberResult struct {
	ID      string `json:"id"`
	Machine string `json:"machine"`
	Plan    string `json:"plan"`
	Status  Status `json:"status"`
	Code    Code   `json:"code"`
	Message string `json:"message,omitempty"`
	// StartedAfterMs and VerifiedAfterMs count from the start of the rehearsal
	// on the clock of the machine that coordinates it.
	StartedAfterMs  *int64 `json:"startedAfterMs,omitempty"`
	VerifiedAfterMs *int64 `json:"verifiedAfterMs,omitempty"`
	RunID           string `json:"runId,omitempty"`
	// Report is what the machine reported about its run.
	Report *Report `json:"report,omitempty"`
}
