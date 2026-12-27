// SPDX-License-Identifier: Apache-2.0

// Package report turns the evidence of a run into one outcome.
package report

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/edgar4/thawtest/internal/journal"
	"github.com/edgar4/thawtest/pkg/spec"
	"github.com/edgar4/thawtest/schemas"
)

const (
	ExitPassed       = 0
	ExitFailed       = 1
	ExitError        = 3
	ExitObjective    = 4
	ExitSafety       = 5
	ExitInconclusive = 6
	ExitCancelled    = 130
)

// maxCauses is the limit in the report schema.
const maxCauses = 1024

var outcomes = map[int]spec.Outcome{
	ExitPassed: spec.OutcomePassed, ExitFailed: spec.OutcomeFailed, ExitObjective: spec.OutcomeFailed,
	ExitError: spec.OutcomeError, ExitSafety: spec.OutcomeError,
	ExitInconclusive: spec.OutcomeInconclusive, ExitCancelled: spec.OutcomeCancelled,
}

// Evidence is everything that was observed. Tasks without a result were never
// reached.
type Evidence struct {
	Lock       *journal.Lock
	Points     []spec.RecoveryPoint
	Results    map[string]spec.TaskResult
	Causes     []spec.Error // failures that do not belong to a step or check
	VerifiedAt time.Time    // when the last required check passed, or zero
	FinishedAt time.Time
	Cleanup    spec.CleanupResult
	// Interrupted means that nobody saw how the run ended.
	Interrupted bool
}

// exitOf gives the exit code that a single failure leads to.
func exitOf(code spec.Code) int {
	switch code {
	case spec.CodeOK:
		return ExitPassed
	case spec.CodeUnsafePath, spec.CodePolicyDenied, spec.CodeCapabilityUnavailable:
		return ExitSafety
	case spec.CodeCancelled:
		return ExitCancelled
	case spec.CodeAssertionFailed, spec.CodeIntegrityMismatch:
		return ExitFailed
	case spec.CodeEvidenceUnknown:
		return ExitInconclusive
	case spec.CodeObjectiveMissed:
		return ExitObjective
	}
	return ExitError
}

// precedence lists exit codes from the most to the least important.
var precedence = []int{ExitSafety, ExitError, ExitCancelled, ExitFailed, ExitObjective, ExitInconclusive, ExitPassed}

func rank(exit int) int { return slices.Index(precedence, exit) }

// Build evaluates the evidence. Anything unknown stays unknown: only complete
// and positive evidence leads to exit 0.
func Build(e Evidence) *spec.Report {
	l := e.Lock
	r := &spec.Report{
		SchemaVersion: spec.ReportVersion, RunID: l.RunID,
		PlanName: l.Plan.Metadata.Name, PlanSHA256: l.PlanSHA256, PolicySHA256: l.PolicySHA256,
		EngineVersion: l.EngineVersion, Platform: l.Platform, Scope: l.Plan.Spec.Scope,
		StartedAt: l.AcceptedAt.UTC(), FinishedAt: e.FinishedAt.UTC(), Adapters: l.Adapters,
		RecoveryTarget: l.Target, RecoveryPoints: append([]spec.RecoveryPoint{}, e.Points...), Cleanup: e.Cleanup,
		Safety:      spec.SafetyResult{Status: spec.SafetySatisfied, Capabilities: l.Capabilities},
		Limitations: limitations(l), Causes: []spec.Error{},
	}
	if r.Cleanup.RemainingResourceIDs == nil {
		r.Cleanup.RemainingResourceIDs = []string{}
	}
	exit := ExitPassed
	add := func(cause spec.Error) {
		if x := exitOf(cause.Code); rank(x) < rank(exit) {
			exit = x
		}
		r.Causes = append(r.Causes, cause)
	}
	for _, c := range e.Causes {
		add(c)
	}

	verified := true
	collect := func(stage string, tasks []journal.Task) []spec.TaskResult {
		out := []spec.TaskResult{}
		for _, t := range tasks {
			res, ok := e.Results[t.ID]
			if !ok {
				res = spec.TaskResult{Status: spec.StatusSkipped, Code: spec.CodeEvidenceUnknown, Message: "not reached"}
			}
			res.ID, res.Adapter, res.Category, res.Required = t.ID, t.Adapter, t.Category, t.Required
			out = append(out, res)
			if res.Status == spec.StatusPassed {
				continue
			}
			cause := spec.Error{Code: res.Code, Message: res.Message, Stage: stage, TaskID: t.ID}
			if t.Required || exitOf(res.Code) == ExitSafety {
				verified = verified && !t.Required
				add(cause)
			} else {
				r.Limitations = append(r.Limitations, fmt.Sprintf("Optional check %s did not pass (%s).", t.ID, res.Code))
			}
		}
		return out
	}
	r.Steps = collect("restore", l.Steps)
	r.Checks = collect("verify", l.Checks)
	verified = verified && !e.VerifiedAt.IsZero()

	var target spec.Objectives
	if l.Plan.Spec.Objectives != nil {
		target = *l.Plan.Spec.Objectives
	}
	var took *int64
	if verified {
		took = milliseconds(e.VerifiedAt.Sub(l.AcceptedAt))
	}
	r.RecoveryDurationMs = took
	r.Objectives.RTO = objective(target.RTO, took)
	r.Objectives.RPO = objective(target.RPO, pointAge(l, e.Points))
	r.Objectives.Skew = objective(target.Skew, skew(l, e.Points))
	for _, o := range r.Objectives.Set() {
		switch {
		case o.Status == spec.StatusUnknown:
			add(spec.Error{Code: spec.CodeEvidenceUnknown, Stage: "objective", Message: "the " + o.Name + " cannot be determined"})
		case o.Status == spec.StatusFailed:
			add(spec.Error{Code: spec.CodeObjectiveMissed, Stage: "objective", Message: "the " + o.Name + " is longer than the plan allows"})
		}
	}
	if r.Cleanup.Status == spec.CleanupIncomplete {
		add(spec.Error{Code: spec.CodeCleanupIncomplete, Stage: "cleanup", Message: "some resources of this run could not be removed"})
	}
	if exit != ExitInconclusive {
		r.Causes = slices.DeleteFunc(r.Causes, func(c spec.Error) bool { return c.Code == spec.CodeEvidenceUnknown })
	}
	slices.SortStableFunc(r.Causes, func(a, b spec.Error) int { return rank(exitOf(a.Code)) - rank(exitOf(b.Code)) })
	r.Causes = r.Causes[:min(len(r.Causes), maxCauses)]
	switch {
	case exit == ExitSafety:
		r.Safety.Status = spec.SafetyViolation
	case e.Interrupted:
		r.Safety.Status = spec.SafetyUnknown
	}
	r.ExitCode, r.Outcome = exit, outcomes[exit]
	return r
}

// milliseconds rounds up, so that an objective is never met by rounding. A
// negative duration means that the clock was changed and nothing is known.
func milliseconds(d time.Duration) *int64 {
	if d < 0 {
		return nil
	}
	ms := int64((d + time.Millisecond - 1) / time.Millisecond)
	return &ms
}

func objective(target spec.Duration, observed *int64) spec.ObjectiveResult {
	if target == 0 {
		return spec.ObjectiveResult{Status: spec.StatusNotApplicable}
	}
	t := int64(target)
	res := spec.ObjectiveResult{Status: spec.StatusUnknown, TargetMs: &t, ObservedMs: observed}
	if observed != nil {
		res.Status = spec.StatusPassed
		if *observed > t {
			res.Status = spec.StatusFailed
		}
	}
	return res
}

// skew is the time between the oldest and the newest recovery point.
func skew(l *journal.Lock, points []spec.RecoveryPoint) *int64 {
	if len(points) == 0 || len(points) != len(l.Plan.Spec.Sources) || slices.ContainsFunc(points, func(p spec.RecoveryPoint) bool { return p.RecoveredAt == nil }) {
		return nil
	}
	compare := func(a, b spec.RecoveryPoint) int { return a.RecoveredAt.Compare(*b.RecoveredAt) }
	return milliseconds(slices.MaxFunc(points, compare).RecoveredAt.Sub(*slices.MinFunc(points, compare).RecoveredAt))
}

// pointAge is what would be lost: the time from the oldest recovery point to
// the moment that was asked for, or else to the start of the run. Several
// sources only have a common age if they prove that they belong together, or
// if the plan limits how far they may lie apart.
func pointAge(l *journal.Lock, points []spec.RecoveryPoint) *int64 {
	if len(points) == 0 || len(points) != len(l.Plan.Spec.Sources) {
		return nil
	}
	reference := l.AcceptedAt
	if l.Target != nil {
		reference = *l.Target
	}
	limited := l.Plan.Spec.Objectives != nil && l.Plan.Spec.Objectives.Skew > 0
	oldest := points[0].RecoveredAt
	for _, p := range points {
		if p.RecoveredAt == nil || p.RecoveredAt.After(reference) {
			return nil
		}
		if len(points) > 1 && !limited && (p.ConsistencyGroup == nil || points[0].ConsistencyGroup == nil || *p.ConsistencyGroup != *points[0].ConsistencyGroup) {
			return nil
		}
		if p.RecoveredAt.Before(*oldest) {
			oldest = p.RecoveredAt
		}
	}
	return milliseconds(reference.Sub(*oldest))
}

func limitations(l *journal.Lock) []string {
	out := []string{"Only the checks listed in this report were made; anything else about the backup is unknown."}
	if l.Plan.Spec.Scope == spec.ScopeData {
		out = append(out, "Data was restored and checked; no application was started.")
	} else {
		out = append(out, "The application ran without any outside connection, so services that it needs elsewhere were not tested.",
			"Containers share the kernel of this machine; they are no protection against hostile images.")
	}
	for _, x := range l.Plan.Spec.ExternalDependencies {
		if x.Step == "" {
			out = append(out, "The external system "+x.Name+" was not available, so nothing that needs it was tested.")
		} else {
			out = append(out, "The external system "+x.Name+" was replaced by a stand-in (step "+x.Step+"), so the real one was not tested.")
		}
	}
	parallel := "Steps and checks ran one at a time."
	if n := l.Plan.Spec.Policies.MaxParallel; n > 1 && l.Plan.APIVersion != spec.APIVersionV1Alpha1 {
		parallel = fmt.Sprintf("Up to %d steps and checks could run at the same time.", n)
	}
	return append(out,
		"Backup times are taken from the backup source and were not verified independently.",
		parallel,
		"The recovery time was measured on this machine and does not predict a real recovery.")
}

// Encode renders the report and checks it against the published schema.
func Encode(r *spec.Report) ([]byte, error) {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := schemas.Validate(schemas.Report, b); err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}
