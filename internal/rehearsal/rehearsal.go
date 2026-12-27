// SPDX-License-Identifier: Apache-2.0

// Package rehearsal runs registered plans on several machines as one test.
// Each machine keeps its own approvals, runs its own plan and cleans up.
package rehearsal

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/edgar4/thawtest/internal/config"
	"github.com/edgar4/thawtest/internal/journal"
	"github.com/edgar4/thawtest/internal/report"
	"github.com/edgar4/thawtest/pkg/spec"
)

// maxReports leaves room for the indentation of the stored report, which can
// only be read up to 64 MiB.
const maxReports = 16 << 20

type Runner struct {
	Store    *journal.Store
	Machines map[string]Machine
	Version  string
	Now      func() time.Time
	Log      io.Writer
}

// Check finds mistakes before anything starts. It returns the members in an
// order in which they could run.
func Check(r *spec.Rehearsal, machines map[string]Machine) ([]spec.Member, error) {
	members := map[string]bool{}
	for _, m := range r.Spec.Members {
		if members[m.ID] {
			return nil, invalid("member %q is defined twice", m.ID)
		}
		members[m.ID] = true
		if _, ok := machines[m.Machine]; !ok {
			return nil, invalid("member %q runs on the machine %q; say where that is with --machine %s=ssh://user@host", m.ID, m.Machine, m.Machine)
		}
	}
	for _, m := range r.Spec.Members {
		for _, dep := range m.DependsOn {
			if !members[dep] {
				return nil, invalid("member %q depends on the unknown member %q", m.ID, dep)
			}
		}
	}
	left, done, out := slices.Clone(r.Spec.Members), map[string]bool{}, []spec.Member{}
	for len(left) > 0 {
		i := next(left, done)
		if i < 0 {
			return nil, invalid("the members depend on each other in a circle")
		}
		out = append(out, left[i])
		done[left[i].ID] = true
		left = slices.Delete(left, i, i+1)
	}
	return out, nil
}

// next finds the first member whose dependencies are all done.
func next(left []spec.Member, done map[string]bool) int {
	return slices.IndexFunc(left, func(m spec.Member) bool {
		return !slices.ContainsFunc(m.DependsOn, func(dep string) bool { return !done[dep] })
	})
}

// Target is the moment that was asked for, or else the one in the definition.
func Target(def *spec.Rehearsal, target *time.Time, now time.Time) (*time.Time, error) {
	var err error
	if target == nil {
		target, err = def.Spec.RecoveryPoint.At(now)
	}
	if err == nil && target != nil && target.After(now) {
		err = invalid("the recovery point is in the future")
	}
	return target, err
}

// Run starts every member as soon as those it depends on have passed. A
// machine runs one member at a time. The stored report is complete at any
// moment, so an interrupted rehearsal shows what was started where.
func (r *Runner) Run(user context.Context, def *spec.Rehearsal, target *time.Time, announce func(id string)) (*spec.RehearsalReport, error) {
	order, err := Check(def, r.Machines)
	if err != nil {
		return nil, err
	}
	start := r.Now()
	if target, err = Target(def, target, start); err != nil {
		return nil, err
	}
	digest, err := config.Digest(def)
	if err != nil {
		return nil, err
	}
	e := report.RehearsalEvidence{ID: "rehearsal-" + strings.ToLower(rand.Text()), SHA256: digest, EngineVersion: r.Version, Rehearsal: def, Target: target, StartedAt: start}
	at := map[string]int{}
	for i, m := range def.Spec.Members {
		at[m.ID] = i
		e.Results = append(e.Results, spec.MemberResult{ID: m.ID, Machine: m.Machine, Plan: m.Plan, Status: spec.StatusSkipped, Code: spec.CodeEvidenceUnknown, Message: "not reached"})
	}
	active, err := r.Store.Exclusive(e.ID)
	if err != nil {
		return nil, err
	}
	defer active.Close()
	unfinished := []spec.Error{{Code: spec.CodeJournalError, Stage: "run", Message: "the rehearsal is still running, or was interrupted"}}
	if _, err := r.save(e, unfinished); err != nil {
		return nil, err
	}
	announce(e.ID)

	ctx, cancel := context.WithTimeout(user, def.Spec.Policies.MaxDuration.Std()-r.Now().Sub(start))
	defer cancel()
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	log := &shared{w: r.Log}
	// Rounded up, so that an objective is never met by rounding.
	since := func() *int64 { ms := int64((r.Now().Sub(start) + time.Millisecond - 1) / time.Millisecond); return &ms }
	type update struct {
		member spec.Member
		at     *int64
		runID  string
		result *spec.MemberResult
	}
	accepted, size := map[string]*int64{}, 0
	updates := make(chan update)
	running, passed, busy := 0, map[string]bool{}, map[string]bool{}
	// Nothing goes on if it cannot be recorded.
	record := func() {
		if _, err := r.save(e, unfinished); err != nil && context.Cause(ctx) == nil {
			e.Causes = append(e.Causes, spec.Error{Code: spec.CodeJournalError, Stage: "run", Message: "the progress could not be recorded"})
			stop(err)
		}
	}
	for {
		for ctx.Err() == nil {
			i := slices.IndexFunc(order, func(m spec.Member) bool {
				return !busy[r.Machines[m.Machine].Address] && next([]spec.Member{m}, passed) == 0
			})
			if i < 0 {
				break
			}
			m := order[i]
			order = slices.Delete(order, i, i+1)
			res := &e.Results[at[m.ID]]
			res.Status, res.Message, res.StartedAfterMs = spec.StatusUnknown, "started, but its result is unknown", since()
			if record(); ctx.Err() != nil {
				res.Status, res.Message, res.StartedAfterMs = spec.StatusSkipped, "not started", nil
				break
			}
			running++
			busy[r.Machines[m.Machine].Address] = true
			go func() {
				result := r.Machines[m.Machine].run(ctx, m, target, log, func(runID string) { updates <- update{m, since(), runID, nil} })
				updates <- update{m, since(), "", &result}
			}()
		}
		if running == 0 {
			break
		}
		u := <-updates
		res := &e.Results[at[u.member.ID]]
		if u.result == nil {
			// The run was accepted at most this late.
			res.RunID, accepted[u.member.ID] = u.runID, u.at
			record()
			continue
		}
		running--
		// After a lost connection, the run could still be active there.
		busy[r.Machines[u.member.Machine].Address] = u.result.Code == spec.CodeMachineUnavailable
		if x := u.result.Report; x != nil {
			b, err := json.Marshal(x)
			if size += len(b); err != nil || size > maxReports {
				tooLarge := failed(spec.CodeLimitExceeded, "the reports of all members are too large together; this one is only on its machine")
				u.result = &tooLarge
			} else if begun := accepted[u.member.ID]; x.RecoveryDurationMs != nil && begun != nil {
				ms := min(*begun+*x.RecoveryDurationMs, *u.at)
				res.VerifiedAfterMs = &ms
			}
		}
		res.Status, res.Code, res.Message, res.Report = u.result.Status, u.result.Code, u.result.Message, u.result.Report
		passed[u.member.ID] = res.Status == spec.StatusPassed
		record()
	}

	rest := spec.MemberResult{Status: spec.StatusSkipped, Code: spec.CodeEvidenceUnknown, Message: "not run because a member that it depends on did not pass"}
	switch {
	case user.Err() != nil:
		rest = spec.MemberResult{Status: spec.StatusCancelled, Code: spec.CodeCancelled, Message: "cancelled by the user"}
		e.Causes = append(e.Causes, spec.Error{Code: rest.Code, Message: rest.Message, Stage: "run"})
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		rest = failed(spec.CodeTimeout, "the time limit of the rehearsal was reached")
		e.Causes = append(e.Causes, spec.Error{Code: rest.Code, Message: rest.Message, Stage: "run"})
	case ctx.Err() != nil:
		rest.Message = "not run because the progress could not be recorded"
	}
	for _, m := range order {
		res := &e.Results[at[m.ID]]
		res.Status, res.Code, res.Message = rest.Status, rest.Code, rest.Message
		if ctx.Err() == nil && busy[r.Machines[m.Machine].Address] {
			res.Message = "not run because its machine did not answer before"
		}
	}
	return r.save(e, nil)
}

func (r *Runner) save(e report.RehearsalEvidence, more []spec.Error) (*spec.RehearsalReport, error) {
	e.FinishedAt = r.Now()
	e.Causes = slices.Concat(more, e.Causes)
	rep := report.BuildRehearsal(e)
	b, err := report.EncodeRehearsal(rep)
	if err != nil {
		return nil, spec.NewError(spec.CodeJournalError, "the report could not be produced")
	}
	if err := r.Store.WriteFile(file(e.ID), b); err != nil {
		return nil, spec.NewError(spec.CodeJournalError, "the report cannot be written")
	}
	return rep, nil
}

// shared lets several members write whole lines to one log.
type shared struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *shared) Write(b []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(b)
}
