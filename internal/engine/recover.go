// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"errors"

	"github.com/edgar4/thawtest/internal/journal"
	"github.com/edgar4/thawtest/internal/report"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

// Reconcile writes the missing report of every run that was interrupted. It
// looks at what those runs left behind but never deletes anything.
func (e *Engine) Reconcile(ctx context.Context) error {
	ids, err := e.Store.List()
	if err != nil {
		return err
	}
	for _, id := range ids {
		st, err := e.Store.Load(id)
		if err == nil && st.Report != nil {
			continue
		}
		if err == nil {
			err = e.reconcile(ctx, id)
		}
		if err != nil && !errors.Is(err, journal.ErrActive) {
			e.Log.Warn("an interrupted run cannot be explained", "run", id, "reason", err)
		}
	}
	return nil
}

func (e *Engine) reconcile(ctx context.Context, id string) error {
	j, st, err := e.Store.Resume(id, e.Now)
	if err != nil {
		return err
	}
	defer j.Close()
	if st.Report != nil || st.Damaged {
		return nil
	}
	ev := report.Evidence{
		Lock: st.Lock, Results: map[string]spec.TaskResult{}, FinishedAt: e.Now(), Interrupted: true,
		Causes:  []spec.Error{{Code: spec.CodeJournalError, Stage: "run", Message: "the run was interrupted before it finished"}},
		Cleanup: spec.CleanupResult{Status: spec.CleanupNotNeeded},
	}
	for _, x := range st.Events {
		switch {
		case x.Point != nil:
			ev.Points = append(ev.Points, *x.Point)
		case x.Result != nil:
			ev.Results[x.TaskID] = *x.Result
		case x.Cause != nil:
			ev.Causes = append(ev.Causes, *x.Cause)
		case x.Type == journal.EventIntent:
			ev.Cleanup.Status = spec.CleanupCompleted
		}
	}
	if res := st.Resource(); res != nil {
		owned, err := e.inspect(ctx, st.Lock, res)
		if err != nil || owned != sdk.OwnershipAbsent {
			ev.Cleanup.Status = spec.CleanupIncomplete
			ev.Cleanup.RemainingResourceIDs = []string{res.ID}
		}
	}
	e.Log.Warn("found an interrupted run", "run", id, "cleanup", ev.Cleanup.Status)
	return store(j, report.Build(ev), st.Lock)
}

func (e *Engine) environment(res *journal.Resource) (sdk.Environment, error) {
	a, err := e.Registry.Resolve(sdk.KindEnvironment, res.Adapter, "")
	if err != nil {
		return nil, spec.NewError(spec.CodeReferenceInvalid, "the environment adapter of this run is not installed, so its leftovers cannot be inspected")
	}
	return a.(sdk.Environment), nil
}

func (e *Engine) inspect(ctx context.Context, lock *journal.Lock, res *journal.Resource) (sdk.Ownership, error) {
	env, err := e.environment(res)
	if err != nil {
		return "", err
	}
	return env.Inspect(ctx, identity(lock, res))
}

// Leftover is what an inactive run left behind.
type Leftover struct {
	RunID     string
	Resource  string // empty if there is nothing
	Ownership sdk.Ownership
}

// Cleanup removes what an inactive run left behind, or only reports it.
func (e *Engine) Cleanup(ctx context.Context, id string, dryRun bool) (Leftover, error) {
	left := Leftover{RunID: id, Ownership: sdk.OwnershipAbsent}
	j, st, err := e.Store.Resume(id, e.Now)
	if err != nil {
		return left, err
	}
	defer j.Close()
	res := st.Resource()
	if res == nil {
		return left, nil
	}
	if left.Ownership, err = e.inspect(ctx, st.Lock, res); err != nil {
		if spec.CodeOf(err) != "" {
			return left, err
		}
		return left, spec.NewError(spec.CodeCleanupIncomplete, "the leftovers of this run cannot be inspected")
	}
	if left.Ownership != sdk.OwnershipAbsent {
		left.Resource = res.ID
	}
	if dryRun {
		return left, nil
	}
	env, err := e.environment(res)
	if err != nil {
		return left, err
	}
	if err := destroy(ctx, env, st.Lock, res); err != nil {
		if spec.CodeOf(err) != "" {
			return left, err
		}
		return left, spec.NewError(spec.CodeCleanupIncomplete, "the leftovers of this run could not be removed")
	}
	return left, j.Append(journal.Event{Type: journal.EventDestroyed, Resource: res})
}
