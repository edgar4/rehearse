// SPDX-License-Identifier: Apache-2.0

package report

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/edgar4/thawtest/internal/journal"
	"github.com/edgar4/thawtest/pkg/spec"
)

var accepted = time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)

func evidence() Evidence {
	sha := strings.Repeat("a", 64)
	at := accepted.Add(-time.Hour)
	ok := spec.TaskResult{Status: spec.StatusPassed, Code: spec.CodeOK}
	return Evidence{
		Lock: &journal.Lock{
			RunID: "run-x", AcceptedAt: accepted, EngineVersion: "dev", Platform: "linux/amd64", PlanSHA256: sha, PolicySHA256: sha,
			Adapters:     []spec.LockedAdapter{{Name: "filesystem", Kind: "source", Version: "0.1.0", SHA256: sha}},
			Capabilities: []string{"limits.bytes"},
			Steps:        []journal.Task{{ID: "extract", Adapter: "archive.extract", Category: "data", Required: true}},
			Checks:       []journal.Task{{ID: "must", Adapter: "file.exists", Category: "data", Required: true}, {ID: "may", Adapter: "file.exists", Category: "data"}},
			Plan: &spec.RecoveryPlan{Metadata: spec.Metadata{Name: "demo"}, Spec: spec.PlanSpec{
				Scope: "data", Sources: []spec.Source{{ID: "files"}}, Objectives: &spec.Objectives{RTO: 10_000, RPO: 7_200_000}}},
		},
		Points:     []spec.RecoveryPoint{{SourceID: "files", PointID: "p", RecoveredAt: &at, Provenance: "test", SHA256: &sha}},
		Results:    map[string]spec.TaskResult{"extract": ok, "must": ok, "may": ok},
		VerifiedAt: accepted.Add(2 * time.Second), FinishedAt: accepted.Add(3 * time.Second),
		Cleanup: spec.CleanupResult{Status: spec.CleanupCompleted},
	}
}

func set(id string, status spec.Status, code spec.Code) func(*Evidence) {
	return func(e *Evidence) { e.Results[id] = spec.TaskResult{Status: status, Code: code, Message: "m"} }
}

func cause(code spec.Code) func(*Evidence) {
	return func(e *Evidence) { e.Causes = append(e.Causes, spec.Error{Code: code, Message: "m", Stage: "test"}) }
}

func point(at *time.Time) func(*Evidence) {
	return func(e *Evidence) { e.Points[0].RecoveredAt = at }
}

func ago(d time.Duration) *time.Time { t := accepted.Add(-d); return &t }

func dirty(e *Evidence) {
	e.Cleanup = spec.CleanupResult{Status: spec.CleanupIncomplete, RemainingResourceIDs: []string{"workspace"}}
}

var (
	unsafe       = set("must", spec.StatusError, spec.CodeUnsafePath)
	broken       = cause(spec.CodeAdapterError)
	cancelled    = cause(spec.CodeCancelled)
	failed       = set("must", spec.StatusFailed, spec.CodeAssertionFailed)
	old          = point(ago(3 * time.Hour))
	inconclusive = point(nil)
)

func TestOutcomes(t *testing.T) {
	for name, tt := range map[string]struct {
		change []func(*Evidence)
		exit   int
		rto    spec.Status
		rpo    spec.Status
	}{
		"all good":                 {nil, 0, "passed", "passed"},
		"required check failed":    {[]func(*Evidence){failed}, 1, "unknown", "passed"},
		"required check error":     {[]func(*Evidence){set("must", spec.StatusError, spec.CodeAdapterError)}, 3, "unknown", "passed"},
		"required check skipped":   {[]func(*Evidence){func(e *Evidence) { delete(e.Results, "must") }}, 6, "unknown", "passed"},
		"optional check failed":    {[]func(*Evidence){set("may", spec.StatusFailed, spec.CodeAssertionFailed)}, 0, "passed", "passed"},
		"optional check error":     {[]func(*Evidence){set("may", spec.StatusError, spec.CodeTimeout)}, 0, "passed", "passed"},
		"optional check is unsafe": {[]func(*Evidence){set("may", spec.StatusError, spec.CodeUnsafePath)}, 5, "passed", "passed"},
		"step timed out":           {[]func(*Evidence){set("extract", spec.StatusError, spec.CodeTimeout)}, 3, "unknown", "passed"},
		"limit exceeded":           {[]func(*Evidence){set("extract", spec.StatusError, spec.CodeLimitExceeded)}, 3, "unknown", "passed"},
		"damaged backup":           {[]func(*Evidence){cause(spec.CodeIntegrityMismatch)}, 1, "passed", "passed"},
		"cleanup incomplete":       {[]func(*Evidence){dirty}, 3, "passed", "passed"},
		"backup too old":           {[]func(*Evidence){old}, 4, "passed", "failed"},
		"backup exactly old":       {[]func(*Evidence){point(ago(2 * time.Hour))}, 0, "passed", "passed"},
		"a moment too old":         {[]func(*Evidence){point(ago(2*time.Hour + 1))}, 4, "passed", "failed"},
		"backup time unknown":      {[]func(*Evidence){inconclusive}, 6, "passed", "unknown"},
		"backup from the future":   {[]func(*Evidence){point(ago(-1))}, 6, "passed", "unknown"},
		"backup from just now":     {[]func(*Evidence){point(ago(0))}, 0, "passed", "passed"},
		"no backup found":          {[]func(*Evidence){func(e *Evidence) { e.Points = nil }}, 6, "passed", "unknown"},
		"too slow":                 {[]func(*Evidence){func(e *Evidence) { e.VerifiedAt = accepted.Add(11 * time.Second) }}, 4, "failed", "passed"},
		"clock went backwards":     {[]func(*Evidence){func(e *Evidence) { e.VerifiedAt = accepted.Add(-time.Second) }}, 6, "unknown", "passed"},
		"no objectives":            {[]func(*Evidence){inconclusive, func(e *Evidence) { e.Lock.Plan.Spec.Objectives = nil }}, 0, "not-applicable", "not-applicable"},
	} {
		e := evidence()
		for _, c := range tt.change {
			c(&e)
		}
		r := Build(e)
		if r.ExitCode != tt.exit || r.Objectives.RTO.Status != tt.rto || r.Objectives.RPO.Status != tt.rpo {
			t.Errorf("%s: exit %d rto %s rpo %s, want %d %s %s", name, r.ExitCode, r.Objectives.RTO.Status, r.Objectives.RPO.Status, tt.exit, tt.rto, tt.rpo)
		}
		if _, err := Encode(r); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if r.ExitCode != 0 && (len(r.Causes) == 0 || exitOf(r.Causes[0].Code) != r.ExitCode) {
			t.Errorf("%s: the first cause does not explain exit %d: %v", name, r.ExitCode, r.Causes)
		}
	}
}

func TestPrecedenceOfEveryPair(t *testing.T) {
	order := []struct {
		exit   int
		change func(*Evidence)
	}{{5, unsafe}, {3, broken}, {130, cancelled}, {1, failed}, {4, old}, {6, inconclusive}}
	for i, high := range order {
		for _, low := range order[i:] {
			e := evidence()
			low.change(&e)
			high.change(&e)
			if high.exit == 4 && low.exit == 6 {
				e.Points[0].RecoveredAt = ago(time.Hour)
				e.VerifiedAt = accepted.Add(time.Minute)
				inconclusive(&e)
			}
			if high.exit == 5 && low.exit == 1 {
				set("extract", spec.StatusFailed, spec.CodeIntegrityMismatch)(&e)
			}
			if got := Build(e).ExitCode; got != high.exit {
				t.Errorf("%d with %d gave %d", high.exit, low.exit, got)
			}
		}
	}
}

func TestSeveralSourcesNeedProofThatTheyBelongTogether(t *testing.T) {
	group, other := "g", "h"
	for name, tt := range map[string]struct {
		a, b *string
		exit int
	}{
		"no proof": {nil, nil, 6}, "one only": {&group, nil, 6}, "different": {&group, &other, 6}, "same": {&group, &group, 0},
	} {
		e := evidence()
		e.Lock.Plan.Spec.Sources = append(e.Lock.Plan.Spec.Sources, spec.Source{ID: "more"})
		e.Points = append(e.Points, e.Points[0])
		e.Points[0].ConsistencyGroup, e.Points[1].ConsistencyGroup = tt.a, tt.b
		if r := Build(e); r.ExitCode != tt.exit {
			t.Errorf("%s: exit %d, want %d", name, r.ExitCode, tt.exit)
		}
	}
}

func TestRecoveryPointsAreComparedWithTheTarget(t *testing.T) {
	const minute = 60_000
	for name, tt := range map[string]struct {
		target    *time.Time
		a, b      *time.Time
		skew      spec.Duration
		exit      int
		age, away int64
	}{
		"close together":  {nil, ago(time.Hour), ago(61 * time.Minute), 5 * minute, 0, 61 * minute, minute},
		"far apart":       {nil, ago(time.Hour), ago(70 * time.Minute), 5 * minute, 4, 70 * minute, 10 * minute},
		"unknown time":    {nil, ago(time.Hour), nil, 5 * minute, 6, -1, -1},
		"near the target": {ago(24 * time.Hour), ago(25 * time.Hour), ago(25 * time.Hour), minute, 0, 60 * minute, 0},
		"far from it":     {ago(24 * time.Hour), ago(27 * time.Hour), ago(27 * time.Hour), minute, 4, 180 * minute, 0},
		"after it":        {ago(24 * time.Hour), ago(23 * time.Hour), ago(25 * time.Hour), 24 * 60 * minute, 6, -1, 120 * minute},
	} {
		e := evidence()
		e.Lock.Target = tt.target
		e.Lock.Plan.Spec.Sources = append(e.Lock.Plan.Spec.Sources, spec.Source{ID: "more"})
		e.Lock.Plan.Spec.Objectives.Skew = tt.skew
		e.Points = append(e.Points, e.Points[0])
		e.Points[0].RecoveredAt, e.Points[1].RecoveredAt = tt.a, tt.b
		r := Build(e)
		value := func(o spec.ObjectiveResult) int64 {
			if o.ObservedMs == nil {
				return -1
			}
			return *o.ObservedMs
		}
		if r.ExitCode != tt.exit || value(r.Objectives.RPO) != tt.age || value(r.Objectives.Skew) != tt.away {
			t.Errorf("%s: exit %d, age %d, skew %d", name, r.ExitCode, value(r.Objectives.RPO), value(r.Objectives.Skew))
		}
		if _, err := Encode(r); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestManyOptionalChecksFitIntoAReport(t *testing.T) {
	e := evidence()
	for i := range 1022 {
		id := fmt.Sprintf("c%d", i)
		e.Lock.Checks = append(e.Lock.Checks, journal.Task{ID: id, Adapter: "file.exists", Category: "data"})
		set(id, spec.StatusFailed, spec.CodeAssertionFailed)(&e)
	}
	r := Build(e)
	r.RunID = "run-" + strings.Repeat("a", 26)
	if _, err := Encode(r); err != nil || r.ExitCode != 0 || !slices.Contains(r.Limitations, "922 more optional checks did not pass.") {
		t.Errorf("%v, exit %d, %d limitations", err, r.ExitCode, len(r.Limitations))
	}
}

func TestDurationsAreRoundedUp(t *testing.T) {
	for d, want := range map[time.Duration]int64{0: 0, 1: 1, time.Millisecond: 1, time.Millisecond + 1: 2, math.MaxInt64: math.MaxInt64/1_000_000 + 1} {
		if got := milliseconds(d); got == nil || *got != want {
			t.Errorf("%d: %v", d, got)
		}
	}
	if milliseconds(-1) != nil {
		t.Error("a negative duration is known")
	}
}
