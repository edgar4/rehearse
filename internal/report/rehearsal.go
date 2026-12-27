// SPDX-License-Identifier: Apache-2.0

package report

import (
	"encoding/json"
	"runtime"
	"slices"
	"time"

	"github.com/edgar4/thawtest/pkg/spec"
	"github.com/edgar4/thawtest/schemas"
)

// RehearsalEvidence is what the coordinating machine observed.
type RehearsalEvidence struct {
	ID, SHA256, EngineVersion string
	Rehearsal                 *spec.Rehearsal
	Target                    *time.Time
	StartedAt, FinishedAt     time.Time
	Results                   []spec.MemberResult // one for every member
	Causes                    []spec.Error        // failures that do not belong to a member
}

// BuildRehearsal evaluates the reports of all members together, by the same
// rules as a single run.
func BuildRehearsal(e RehearsalEvidence) *spec.RehearsalReport {
	r := &spec.RehearsalReport{
		SchemaVersion: spec.ReportVersion, RehearsalID: e.ID, Name: e.Rehearsal.Metadata.Name, RehearsalSHA256: e.SHA256,
		EngineVersion: e.EngineVersion, Platform: runtime.GOOS + "/" + runtime.GOARCH,
		StartedAt: e.StartedAt.UTC(), FinishedAt: e.FinishedAt.UTC(), RecoveryTarget: e.Target, Members: slices.Clone(e.Results),
		Limitations: []string{
			"Every member ran its own plan. The limitations in its report apply as well.",
			"The members were restored apart from each other and could not connect, so calls between them were not tested.",
			"The recovery time includes the connections to the machines, and the cleanup of members that others waited for.",
			"Backup times are taken from the backup sources and were not verified independently.",
		},
	}
	var v verdict
	for _, c := range e.Causes {
		v.add(c)
	}
	reference := e.StartedAt
	if e.Target != nil {
		reference = *e.Target
	}
	var points, aged []spec.RecoveryPoint
	var took int64
	verified := true
	for _, m := range e.Results {
		if m.Status != spec.StatusPassed {
			v.add(spec.Error{Code: m.Code, Message: m.Message, Stage: "member", TaskID: m.ID})
		}
		if m.Report == nil || m.VerifiedAfterMs == nil {
			verified = false
			continue
		}
		took = max(took, *m.VerifiedAfterMs)
		for _, p := range plausible(m.Report.RecoveryPoints, m.Report.StartedAt) {
			points = append(points, p)
			// A backup that was made while other members ran has the age 0.
			if e.Target == nil && p.RecoveredAt != nil && p.RecoveredAt.After(reference) {
				p.RecoveredAt = &reference
			}
			aged = append(aged, p)
		}
	}
	if verified {
		r.RecoveryDurationMs = &took
	} else {
		points, aged = nil, nil
	}
	goals := e.Rehearsal.Spec.Objectives
	r.Objectives = v.judge(goals, r.RecoveryDurationMs, pointAge(goals, reference, aged), skew(points))
	r.Causes = v.important()
	r.ExitCode, r.Outcome = v.exit, outcomes[v.exit]
	return r
}

// EncodeRehearsal renders the report and checks it against its schema.
func EncodeRehearsal(r *spec.RehearsalReport) ([]byte, error) {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := schemas.Validate(schemas.RehearsalReport, b); err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}
