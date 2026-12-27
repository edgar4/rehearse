// SPDX-License-Identifier: Apache-2.0

// Package history lists runs quickly. Its index is only a cache: the journal
// decides, and the index can be deleted at any time.
package history

import (
	"encoding/json"
	"slices"
	"sync"
	"time"

	"github.com/edgar4/thawtest/internal/journal"
	"github.com/edgar4/thawtest/pkg/spec"
)

const (
	indexFile    = "index.json"
	indexVersion = 3
)

// States that are not an outcome.
const (
	StateActive  = "active"
	StateDamaged = "damaged"
)

type Entry struct {
	RunID       string     `json:"runId"`
	Plan        string     `json:"plan"`
	PlanSHA256  string     `json:"-"` // not part of the API
	Scope       string     `json:"scope"`
	StartedAt   time.Time  `json:"startedAt"`
	FinishedAt  *time.Time `json:"finishedAt"`
	State       string     `json:"state"` // an outcome, active or damaged
	ExitCode    *int       `json:"exitCode"`
	DurationMs  *int64     `json:"recoveryDurationMs"`
	BackupAgeMs *int64     `json:"backupAgeMs"`
	Leftovers   bool       `json:"leftovers"`
}

type cached struct {
	Stamp      string `json:"stamp"`
	PlanSHA256 string `json:"planSha256"`
	Entry      Entry  `json:"entry"`
}

type index struct {
	Version int               `json:"version"`
	Runs    map[string]cached `json:"runs"`
}

var mu sync.Mutex

// List returns all runs, the newest first.
func List(s *journal.Store) ([]Entry, error) {
	mu.Lock()
	defer mu.Unlock()
	ids, err := s.List()
	if err != nil {
		return nil, err
	}
	old := index{}
	if b, err := s.ReadFile(indexFile); err != nil || json.Unmarshal(b, &old) != nil || old.Version != indexVersion {
		old = index{}
	}
	fresh := index{indexVersion, map[string]cached{}}
	changed := len(old.Runs) != len(ids)
	out := make([]Entry, 0, len(ids))
	for _, id := range ids {
		stamp := s.Stamp(id)
		c, ok := old.Runs[id]
		if !ok || c.Stamp != stamp || stamp == "" {
			e := load(s, id)
			c = cached{stamp, e.PlanSHA256, e}
			changed = true
		}
		c.Entry.PlanSHA256 = c.PlanSHA256
		fresh.Runs[id] = c
		out = append(out, c.Entry)
	}
	if changed {
		if b, err := json.Marshal(fresh); err == nil {
			// A failure only makes the next listing slower.
			s.WriteFile(indexFile, b)
		}
	}
	slices.SortFunc(out, func(a, b Entry) int {
		if c := b.StartedAt.Compare(a.StartedAt); c != 0 {
			return c
		}
		if a.RunID < b.RunID {
			return -1
		}
		return 1
	})
	return out, nil
}

func load(s *journal.Store, id string) Entry {
	e := Entry{RunID: id, State: StateDamaged}
	st, err := s.Load(id)
	if st == nil {
		return e
	}
	e.Plan, e.PlanSHA256, e.Scope, e.StartedAt = st.Lock.Plan.Metadata.Name, st.Lock.PlanSHA256, st.Lock.Plan.Spec.Scope, st.Lock.AcceptedAt
	if err != nil {
		return e
	}
	e.State = StateActive
	if r := st.Report; r != nil {
		e.State, e.ExitCode, e.FinishedAt = string(r.Outcome), &r.ExitCode, &r.FinishedAt
		e.DurationMs, e.BackupAgeMs = r.RecoveryDurationMs, r.Objectives.RPO.ObservedMs
		if e.BackupAgeMs != nil && r.RecoveryTarget != nil {
			// The RPO counts from the recovery point, the age from the run.
			age := *e.BackupAgeMs + r.StartedAt.Sub(*r.RecoveryTarget).Milliseconds()
			e.BackupAgeMs = &age
		}
		e.Leftovers = st.Leftovers()
	}
	return e
}

// Prune deletes the records of finished runs that started before the given
// time. Runs that left something behind are kept, because cleanup needs them.
func Prune(s *journal.Store, before time.Time, dryRun bool) ([]string, error) {
	all, err := List(s)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range all {
		if e.ExitCode == nil || e.Leftovers || !e.StartedAt.Before(before) {
			continue
		}
		if !dryRun {
			if err := s.Delete(e.RunID); err != nil {
				return out, err
			}
		}
		out = append(out, e.RunID)
	}
	return out, nil
}

// Outcomes lists every value that State can have.
var Outcomes = []string{string(spec.OutcomePassed), string(spec.OutcomeFailed), string(spec.OutcomeError), string(spec.OutcomeInconclusive), string(spec.OutcomeCancelled), StateActive, StateDamaged}
