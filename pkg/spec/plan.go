// SPDX-License-Identifier: Apache-2.0

// Package spec is the data model of recovery plans, reports and adapter
// manifests.
package spec

import (
	"encoding/json"
	"time"
)

const (
	APIVersion         = "thawtest/v1alpha3"
	APIVersionV1Alpha2 = "thawtest/v1alpha2"
	APIVersionV1Alpha1 = "thawtest/v1alpha1"
	PlanKind           = "RecoveryPlan"

	ScopeData        = "data"
	ScopeApplication = "application"

	WorkloadData    = "data-only"
	WorkloadTrusted = "trusted-workload"
)

type RecoveryPlan struct {
	APIVersion string   `json:"apiVersion"`
	Kind       string   `json:"kind"`
	Metadata   Metadata `json:"metadata"`
	Spec       PlanSpec `json:"spec"`
}

type Metadata struct {
	Name        string            `json:"name"`
	Description string            `json:"description,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
}

type PlanSpec struct {
	Scope       string      `json:"scope"`
	Sources     []Source    `json:"sources"`
	Environment Environment `json:"environment"`
	Steps       []Step      `json:"steps"`
	Checks      []Check     `json:"checks"`
	// ExternalDependencies are systems that the application needs and that this
	// plan does not restore. The report names them.
	ExternalDependencies []ExternalDependency `json:"externalDependencies,omitempty"`
	// RecoveryPoint is the moment to which all sources are restored. Without it,
	// each source gives its newest one.
	RecoveryPoint *TargetPoint `json:"recoveryPoint,omitempty"`
	Objectives    *Objectives  `json:"objectives,omitempty"`
	Policies      Policies     `json:"policies"`
	Cleanup       Cleanup      `json:"cleanup"`
	Outputs       []string     `json:"outputs,omitempty"`
}

type Source struct {
	ID      string          `json:"id"`
	Adapter string          `json:"adapter"`
	Version string          `json:"version,omitempty"`
	Config  json.RawMessage `json:"config"`
}

type Environment struct {
	Adapter string          `json:"adapter"`
	Version string          `json:"version,omitempty"`
	Config  json.RawMessage `json:"config"`
}

type Step struct {
	ID        string          `json:"id"`
	Adapter   string          `json:"adapter"`
	Version   string          `json:"version,omitempty"`
	Config    json.RawMessage `json:"config"`
	DependsOn []string        `json:"dependsOn"`
	Timeout   Duration        `json:"timeout,omitempty"`
}

type Check struct {
	ID      string          `json:"id"`
	Adapter string          `json:"adapter"`
	Version string          `json:"version,omitempty"`
	Config  json.RawMessage `json:"config"`
	// DependsOn is empty for a check that runs after all steps.
	DependsOn []string `json:"dependsOn,omitempty"`
	Required  *bool    `json:"required,omitempty"`
	Timeout   Duration `json:"timeout,omitempty"`
}

// IsRequired reports whether the check must pass; checks are required unless
// the plan says otherwise.
func (c Check) IsRequired() bool { return c.Required == nil || *c.Required }

type ExternalDependency struct {
	Name string `json:"name"`
	Step string `json:"step,omitempty"` // starts a stand-in
}

// TargetPoint has either a time or an age.
type TargetPoint struct {
	Time string   `json:"time,omitempty"`
	Age  Duration `json:"age,omitempty"`
}

// At is the moment that is meant if the run is accepted now.
func (t *TargetPoint) At(now time.Time) (*time.Time, error) {
	if t == nil {
		return nil, nil
	}
	at := now.Add(-t.Age.Std())
	if t.Time != "" {
		var err error
		if at, err = time.Parse(time.RFC3339, t.Time); err != nil {
			return nil, NewError(CodeConfigInvalid, "recoveryPoint.time must be an RFC 3339 time")
		}
	}
	at = at.UTC()
	return &at, nil
}

type Objectives struct {
	RTO Duration `json:"rto,omitempty"`
	RPO Duration `json:"rpo,omitempty"`
	// Skew is how far the recovery points of the sources may lie apart.
	Skew Duration `json:"skew,omitempty"`
}

type Policies struct {
	Workload             string   `json:"workload"`
	ProductionAccess     string   `json:"productionAccess"`
	RequiredCapabilities []string `json:"requiredCapabilities"`
	MaxDuration          Duration `json:"maxDuration"`
	CleanupTimeout       Duration `json:"cleanupTimeout,omitempty"`
	MaxBytes             int64    `json:"maxBytes"`
	MaxFiles             int64    `json:"maxFiles"`
	MaxParallel          int      `json:"maxParallel,omitempty"`
}

type Cleanup struct {
	Strategy string `json:"strategy"`
}

// SourceMetadata is what an operator states about one backup.
type SourceMetadata struct {
	PointID     string `json:"pointId"`
	RecoveredAt string `json:"recoveredAt,omitempty"`
	SHA256      string `json:"sha256,omitempty"`
	// ConsistencyGroup is the same for all backups of one coordinated snapshot.
	ConsistencyGroup string `json:"consistencyGroup,omitempty"`
}

const (
	BackupFull        = "full"
	BackupIncremental = "incremental"
	BackupLog         = "log"
)

// BackupCatalog is what an operator states about backups that build on each
// other.
type BackupCatalog struct {
	Version string         `json:"version"`
	Backups []CatalogEntry `json:"backups"`
}

type CatalogEntry struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	// Parent is the backup that an incremental one builds on, or the log
	// directly before a log.
	Parent string `json:"parent,omitempty"`
	// FirstLog is the first log to replay after restoring this backup.
	FirstLog string `json:"firstLog,omitempty"`
	Path     string `json:"path"` // relative to the catalog
	// RecoveredAt says that every change until then is in the backup, or in the
	// log and those before it.
	RecoveredAt      time.Time `json:"recoveredAt"`
	SHA256           string    `json:"sha256"`
	SizeBytes        int64     `json:"sizeBytes"`
	ConsistencyGroup string    `json:"consistencyGroup,omitempty"`
}
