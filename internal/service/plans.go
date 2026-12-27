// SPDX-License-Identifier: Apache-2.0

// Package service runs registered plans on request or on a schedule, and
// serves the local API and dashboard.
package service

import (
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	_ "time/tzdata" // Windows has no time zone names of its own

	"github.com/edgar4/thawtest/internal/journal"
	"github.com/edgar4/thawtest/internal/planner"
	"github.com/edgar4/thawtest/internal/policy"
	"github.com/edgar4/thawtest/pkg/spec"
)

// Registered is a plan that the operator approved for later runs. The file is
// read again for every run, and must still have the approved content.
type Registered struct {
	ID        string            `json:"id"`
	File      string            `json:"file"`
	SHA256    string            `json:"sha256"`
	Plugins   map[string]string `json:"plugins"`
	Approvals policy.Approvals  `json:"approvals"`
	Schedule  *Schedule         `json:"schedule,omitempty"`
	AddedAt   time.Time         `json:"addedAt"`
}

type Schedule struct {
	Cron     string `json:"cron"`
	Timezone string `json:"timezone"`
	Enabled  bool   `json:"enabled"`
}

// occurrence is the last time that a schedule came due. It is stored before
// the run starts, so that a restart cannot start it twice.
type occurrence struct {
	Key      string    `json:"key"`
	Timezone string    `json:"timezone"`
	At       time.Time `json:"at"`
	Result   string    `json:"result"` // started, skipped or refused
	Detail   string    `json:"detail"`
}

// Plans is the set of registered plans in a state folder.
type Plans struct{ Store *journal.Store }

var planID = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)

var errNoPlan = spec.NewError(spec.CodeReferenceInvalid, "no plan with this name is registered")

func planFile(id string) string       { return "plans/" + id + ".json" }
func occurrenceFile(id string) string { return "schedules/" + id + ".json" }

func (p Plans) write(name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err == nil {
		err = p.Store.WriteFile(name, b)
	}
	if err != nil {
		return spec.NewError(spec.CodeJournalError, "the registered plans cannot be written")
	}
	return nil
}

// Register approves a plan as it is now.
func (p Plans) Register(plan *planner.Plan, file string, a policy.Approvals, s *Schedule, now time.Time) error {
	id := plan.Recovery.Metadata.Name
	return p.change(func() error {
		if err := p.add(Registered{ID: id, File: file, SHA256: plan.Digest, Plugins: pluginsOf(plan), Approvals: a, Schedule: s, AddedAt: now.UTC()}); err != nil {
			return err
		}
		if _, err := p.last(id); err != nil {
			return p.Store.RemoveFile(occurrenceFile(id))
		}
		return nil
	})
}

// SetSchedule keeps everything else that was approved.
func (p Plans) SetSchedule(id string, s Schedule) error {
	return p.change(func() error {
		r, err := p.Get(id)
		if err != nil {
			return err
		}
		r.Schedule = &s
		return p.add(r)
	})
}

// change keeps other processes from changing registrations at the same time.
func (p Plans) change(f func() error) error {
	for range 100 {
		l, err := p.Store.Exclusive("plans")
		if err == nil {
			defer l.Close()
			return f()
		}
		if !errors.Is(err, journal.ErrActive) {
			return err
		}
		time.Sleep(50 * time.Millisecond)
	}
	return spec.NewError(spec.CodeJournalError, "another process is changing the registered plans")
}

func (p Plans) add(r Registered) error {
	if !planID.MatchString(r.ID) || !filepath.IsAbs(r.File) {
		return spec.NewError(spec.CodeConfigInvalid, "the plan cannot be registered")
	}
	if r.Schedule != nil {
		if err := r.Schedule.check(); err != nil {
			return err
		}
	}
	return p.write(planFile(r.ID), r)
}

func (s *Schedule) check() error {
	if s.Timezone == "" {
		s.Timezone = "UTC"
	}
	_, err := parseCron(s.Cron, s.Timezone)
	return err
}

func (p Plans) Get(id string) (Registered, error) {
	var r Registered
	if !planID.MatchString(id) {
		return r, errNoPlan
	}
	b, err := p.Store.ReadFile(planFile(id))
	if errors.Is(err, fs.ErrNotExist) {
		return r, errNoPlan
	}
	if err != nil || json.Unmarshal(b, &r) != nil || r.ID != id {
		return r, spec.NewError(spec.CodeJournalError, "the registration of the plan is damaged; register it again")
	}
	return r, nil
}

// List leaves out damaged registrations, which can therefore never run.
func (p Plans) List() ([]Registered, error) {
	names, err := p.Store.FileNames("plans")
	if err != nil {
		return nil, spec.NewError(spec.CodeJournalError, "the registered plans cannot be read")
	}
	out := []Registered{}
	for _, name := range names {
		if id, ok := strings.CutSuffix(name, ".json"); ok {
			if r, err := p.Get(id); err == nil {
				out = append(out, r)
			}
		}
	}
	slices.SortFunc(out, func(a, b Registered) int { return strings.Compare(a.ID, b.ID) })
	return out, nil
}

func (p Plans) Remove(id string) error {
	return p.change(func() error { return p.remove(id) })
}

func (p Plans) remove(id string) error {
	if _, err := p.Get(id); spec.CodeOf(err) == spec.CodeReferenceInvalid {
		return err
	}
	if err := errors.Join(p.Store.RemoveFile(planFile(id)), p.Store.RemoveFile(occurrenceFile(id))); err != nil {
		return spec.NewError(spec.CodeJournalError, "the registration cannot be removed")
	}
	return nil
}

func (p Plans) last(id string) (occurrence, error) {
	var o occurrence
	b, err := p.Store.ReadFile(occurrenceFile(id))
	if errors.Is(err, fs.ErrNotExist) {
		return o, nil
	}
	if err != nil || json.Unmarshal(b, &o) != nil {
		return o, spec.NewError(spec.CodeJournalError, "the last run of the schedule is unknown; register the plan again")
	}
	return o, nil
}
