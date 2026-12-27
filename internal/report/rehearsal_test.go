// SPDX-License-Identifier: Apache-2.0

package report

import (
	"strings"
	"testing"
	"time"

	"github.com/edgar4/thawtest/pkg/spec"
)

func TestOutcomeOfARehearsal(t *testing.T) {
	passed := func(id string, age time.Duration, verified int64) spec.MemberResult {
		e := evidence()
		e.Points[0].RecoveredAt = ago(age)
		started := int64(1)
		r := Build(e)
		return spec.MemberResult{ID: id, Machine: "m", Plan: "p", Status: spec.StatusPassed, Code: spec.CodeOK, RunID: "run-" + strings.Repeat("a", 26), Report: r, StartedAfterMs: &started, VerifiedAfterMs: &verified}
	}
	// The second machine started an hour later and has a backup from in between.
	later := passed("b", -30*time.Minute, 9000)
	later.Report.StartedAt = accepted.Add(time.Hour)
	wrongClock := passed("b", -time.Minute, 9000)
	lost := spec.MemberResult{ID: "b", Machine: "m", Plan: "p", Status: spec.StatusError, Code: spec.CodeMachineUnavailable, Message: "x"}
	skipped := spec.MemberResult{ID: "c", Machine: "m", Plan: "p", Status: spec.StatusSkipped, Code: spec.CodeEvidenceUnknown, Message: "x"}
	missed := passed("b", time.Hour, 7000)
	missed.Status, missed.Code = spec.StatusFailed, spec.CodeObjectiveMissed
	const minute = 60_000
	for name, tt := range map[string]struct {
		goals   spec.Objectives
		members []spec.MemberResult
		exit    int
		took    int64
	}{
		"passed":              {spec.Objectives{RTO: 9000, RPO: 61 * minute, Skew: minute}, []spec.MemberResult{passed("a", time.Hour, 9000), passed("b", 61*time.Minute, 5000)}, 0, 9000},
		"too slow":            {spec.Objectives{RTO: 8999}, []spec.MemberResult{passed("a", time.Hour, 9000), passed("b", time.Hour, 5000)}, 4, 9000},
		"too far apart":       {spec.Objectives{Skew: minute - 1}, []spec.MemberResult{passed("a", time.Hour, 9000), passed("b", 61*time.Minute, 5000)}, 4, 9000},
		"too old":             {spec.Objectives{RPO: 60 * minute, Skew: minute}, []spec.MemberResult{passed("a", time.Hour, 9000), passed("b", 61*time.Minute, 5000)}, 4, 9000},
		"made meanwhile":      {spec.Objectives{RPO: 60 * minute, Skew: 90 * minute}, []spec.MemberResult{passed("a", time.Hour, 9000), later}, 0, 9000},
		"wrong clock":         {spec.Objectives{Skew: 90 * minute}, []spec.MemberResult{passed("a", time.Hour, 9000), wrongClock}, 6, 9000},
		"no common age":       {spec.Objectives{RPO: 90 * minute}, []spec.MemberResult{passed("a", time.Hour, 9000), passed("b", time.Hour, 5000)}, 6, 9000},
		"a member is missing": {spec.Objectives{RTO: 9000, RPO: 61 * minute, Skew: minute}, []spec.MemberResult{passed("a", time.Hour, 9000), lost, skipped}, 3, -1},
		"objective of one":    {spec.Objectives{}, []spec.MemberResult{passed("a", time.Hour, 9000), missed}, 4, 9000},
		"only skipped":        {spec.Objectives{}, []spec.MemberResult{passed("a", time.Hour, 9000), skipped}, 6, -1},
	} {
		def := &spec.Rehearsal{Metadata: spec.Metadata{Name: "x"}, Spec: spec.RehearsalSpec{Objectives: &tt.goals}}
		r := BuildRehearsal(RehearsalEvidence{ID: "rehearsal-" + strings.Repeat("a", 26), SHA256: strings.Repeat("a", 64), EngineVersion: "test", Rehearsal: def,
			StartedAt: accepted, FinishedAt: accepted.Add(time.Minute), Results: tt.members})
		took := int64(-1)
		if r.RecoveryDurationMs != nil {
			took = *r.RecoveryDurationMs
		}
		if r.ExitCode != tt.exit || took != tt.took {
			t.Errorf("%s: exit %d after %d ms, causes %v", name, r.ExitCode, took, r.Causes)
		}
		if _, err := EncodeRehearsal(r); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
