// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/edgar4/thawtest/internal/engine"
	"github.com/edgar4/thawtest/internal/planner"
	"github.com/edgar4/thawtest/internal/policy"
	"github.com/edgar4/thawtest/pkg/spec"
)

// Service runs one plan at a time.
type Service struct {
	Engine *engine.Engine
	Plans  Plans
	// Load reads a plan file and checks it against the installed adapters.
	Load   func(file string) (*planner.Plan, error)
	Notify *Notifier // nil if off
	Now    func() time.Time
	Log    *slog.Logger

	mu     sync.Mutex
	active *activeRun
	closed bool
	keys   []idempotencyKey

	broken map[string]bool // plans whose schedule cannot be read
}

type activeRun struct {
	plan, key, runID string
	cancel           context.CancelFunc
	decided          chan struct{} // closed once the run is accepted or refused
	done             chan struct{}
}

type idempotencyKey struct{ plan, key, runID string }

const maxKeys = 1000

var (
	errBusy    = spec.NewError(spec.CodePolicyDenied, "another run is active; only one can run at a time")
	errStopped = spec.NewError(spec.CodeCancelled, "the service is stopping")
	errChanged = spec.NewError(spec.CodePolicyDenied, "the plan file or an adapter changed after the plan was registered; review it and register it again")
)

// Ready checks everything about a registered plan that can change. Load reads
// a plan file and checks it against the installed adapters.
func (p Plans) Ready(id string, load func(file string) (*planner.Plan, error)) (*planner.Plan, *policy.Host, error) {
	r, err := p.Get(id)
	if err != nil {
		return nil, nil, err
	}
	plan, err := load(r.File)
	if err != nil {
		return nil, nil, err
	}
	if plan.Digest != r.SHA256 || !maps.Equal(pluginsOf(plan), r.Plugins) {
		return nil, nil, errChanged
	}
	h, err := policy.New(r.File, r.Approvals)
	if err != nil {
		return nil, nil, err
	}
	return plan, h, engine.Admit(plan, h)
}

// pluginsOf maps the plugins that a plan uses to the digests of their
// manifests, which name the digests of their programs.
func pluginsOf(p *planner.Plan) map[string]string {
	out := map[string]string{}
	for _, a := range p.Adapters {
		if a.SHA256 != "" {
			out[a.Name] = a.ManifestSHA256
		}
	}
	return out
}

// Start begins a run and returns once it is accepted or refused. The same key
// returns the same run.
func (s *Service) Start(id, key string) (string, error) {
	s.mu.Lock()
	if key != "" {
		for _, k := range s.keys {
			if k.key == key {
				s.mu.Unlock()
				if k.plan != id {
					return "", spec.NewError(spec.CodeConfigInvalid, "the idempotency key was already used for another plan")
				}
				return k.runID, nil
			}
		}
	}
	if s.closed {
		s.mu.Unlock()
		return "", errStopped
	}
	if a := s.active; a != nil {
		s.mu.Unlock()
		if key == "" || a.key != key {
			return "", errBusy
		}
		// The first request with this key is still being checked.
		<-a.decided
		return s.Start(id, key)
	}
	ctx, cancel := context.WithCancel(context.Background())
	a := &activeRun{plan: id, key: key, cancel: cancel, decided: make(chan struct{}), done: make(chan struct{})}
	defer close(a.decided)
	s.active = a
	s.mu.Unlock()

	accepted := make(chan string, 1)
	refused := make(chan error, 1)
	go func() {
		defer close(a.done)
		defer cancel()
		p, h, err := s.Plans.Ready(id, s.Load)
		if err == nil {
			var r *spec.Report
			var started string
			r, err = s.Engine.Run(ctx, p, h, func(runID string) {
				started = runID
				s.Notify.begin(runID, id)
				accepted <- runID
			})
			s.Notify.finish(started, id, r, err)
		}
		s.mu.Lock()
		s.active = nil
		s.mu.Unlock()
		if err != nil {
			refused <- err
			s.Log.Error("the run did not produce a report", "plan", id, "reason", safe(err))
		}
	}()
	select {
	case runID := <-accepted:
		s.mu.Lock()
		a.runID = runID
		if key != "" {
			s.keys = append(s.keys, idempotencyKey{id, key, runID})
			s.keys = s.keys[max(0, len(s.keys)-maxKeys):]
		}
		s.mu.Unlock()
		return runID, nil
	case err := <-refused:
		return "", err
	}
}

func safe(err error) string {
	if e, ok := errors.AsType[*spec.Error](err); ok {
		return e.Error()
	}
	return "an internal error"
}

// Cancel asks an active run to stop. Asking twice, or after its end, is fine.
func (s *Service) Cancel(runID string) error {
	s.mu.Lock()
	if a := s.active; a != nil && a.runID == runID {
		a.cancel()
		s.mu.Unlock()
		return nil
	}
	s.mu.Unlock()
	st, err := s.Engine.Store.Load(runID)
	if err != nil {
		return err
	}
	if st.Report == nil {
		return spec.NewError(spec.CodePolicyDenied, "the run belongs to another process; stop it there")
	}
	return nil
}

func (s *Service) current() (plan, runID string, done <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil {
		return "", "", nil
	}
	return s.active.plan, s.active.runID, s.active.done
}

// Close refuses new runs, cancels the active one, waits for its cleanup and
// tries to send what is left.
func (s *Service) Close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	a := s.active
	s.mu.Unlock()
	if a != nil {
		a.cancel()
		<-a.done
	}
	s.Notify.close()
}

// Schedule starts plans when they come due until ctx ends. Occurrences that
// pass while the program or the machine is not running are reported, but not
// made up for.
func (s *Service) Schedule(ctx context.Context) {
	from := s.Now().UTC().Truncate(time.Minute)
	var waiting []dueRun
	s.missed(from, true)
	for {
		now := s.Now().UTC().Truncate(time.Minute)
		if now.Sub(from) > 2*time.Minute || now.Before(from.Add(-time.Minute)) {
			s.Log.Warn("the clock jumped, so schedules in between were not run")
			s.missed(now, false)
			from = now
		}
		for ; !from.After(now); from = from.Add(time.Minute) {
			waiting = s.collect(from, waiting)
		}
		var done <-chan struct{}
		for len(waiting) > 0 {
			if _, _, done = s.current(); done != nil {
				break
			}
			if s.scheduled(waiting[0]) {
				waiting = waiting[1:]
			}
		}
		wait := time.NewTimer(from.Sub(s.Now()))
		select {
		case <-ctx.Done():
			wait.Stop()
			return
		case <-done:
			wait.Stop()
		case <-wait.C:
		}
	}
}

// dueRun waits for the runs before it.
type dueRun struct {
	plan string
	occurrence
}

// collect records every plan that is due in this minute before it starts.
func (s *Service) collect(minute time.Time, waiting []dueRun) []dueRun {
	plans, damaged, err := s.Plans.all()
	if err != nil {
		s.Log.Error("schedules cannot be read", "reason", safe(err))
		return waiting
	}
	broken := map[string]bool{}
	report := func(id, detail string) {
		broken[id] = true
		if !s.broken[id] {
			s.Log.Error("a schedule is not run", "plan", id, "reason", detail)
			s.Notify.notRun(id, occurrence{At: minute, Result: "damaged"}, spec.CodeJournalError)
		}
	}
	for _, id := range damaged {
		report(id, "its registration is damaged; register it again")
	}
	defer func() { s.broken = broken }()
	running, _, _ := s.current()
	for _, p := range plans {
		if p.Schedule == nil || !p.Schedule.Enabled {
			continue
		}
		c, err := parseCron(p.Schedule.Cron, p.Schedule.Timezone)
		if err != nil {
			report(p.ID, safe(err))
			continue
		}
		key, due := c.due(minute)
		if !due {
			continue
		}
		last, err := s.Plans.last(p.ID)
		if err != nil {
			// It may have run in this minute already. Later ones are certain again.
			s.notStarted(p.ID, occurrence{key, p.Schedule.Timezone, minute, "refused", "the last run of the schedule was not known"}, spec.CodeOf(err))
			continue
		}
		if !minute.After(last.At) || last.Timezone == p.Schedule.Timezone && key <= last.Key {
			continue
		}
		o := occurrence{Key: key, Timezone: p.Schedule.Timezone, At: minute, Result: "started"}
		if running == p.ID || slices.ContainsFunc(waiting, func(w dueRun) bool { return w.plan == p.ID }) {
			o.Result, o.Detail = "skipped", "the previous run was still active"
			s.notStarted(p.ID, o, "")
			continue
		}
		if err := s.Plans.write(occurrenceFile(p.ID), o); err != nil {
			o.Result, o.Detail = "refused", safe(err)
			s.notStarted(p.ID, o, spec.CodeOf(err))
			continue
		}
		waiting = append(waiting, dueRun{p.ID, o})
	}
	return waiting
}

// notStarted records and reports a scheduled run that does not happen.
func (s *Service) notStarted(id string, o occurrence, code spec.Code) {
	s.Log.Error("a scheduled run did not start", "plan", id, "due", o.At, "result", o.Result, "reason", o.Detail)
	s.record(id, o)
	s.Notify.notRun(id, o, code)
}

// record keeps a later occurrence, which can be over while an earlier one
// still waits.
func (s *Service) record(id string, o occurrence) {
	if last, err := s.Plans.last(id); err == nil && last.At.After(o.At) {
		return
	}
	if err := s.Plans.write(occurrenceFile(id), o); err != nil {
		s.Log.Error("the schedule cannot be recorded", "plan", id, "reason", safe(err))
	}
}

// missed reports the latest occurrence of every schedule that passed before
// the given time without a run. After a restart, that includes one that was
// recorded but whose run never began.
func (s *Service) missed(before time.Time, restarted bool) {
	plans, err := s.Plans.List()
	if err != nil {
		s.Log.Error("schedules cannot be read", "reason", safe(err))
		return
	}
	for _, p := range plans {
		if p.Schedule == nil || !p.Schedule.Enabled {
			continue
		}
		c, err := parseCron(p.Schedule.Cron, p.Schedule.Timezone)
		if err != nil {
			continue
		}
		last, err := s.Plans.last(p.ID)
		if err != nil {
			continue
		}
		o := occurrence{Timezone: p.Schedule.Timezone, Result: "missed", Detail: "the daemon or the machine was not running"}
		if restarted && last.Result == "started" && last.Detail == "" {
			o.Key, o.At = last.Key, last.At
		}
		from := p.scheduledSince()
		if last.At.After(from) {
			from = last.At
		}
		if from.IsZero() {
			continue
		}
		for due := c.next(from); !due.IsZero() && due.Before(before); due = c.next(due) {
			o.At = due
			o.Key, _ = c.due(due)
		}
		if o.Key != "" {
			s.notStarted(p.ID, o, "")
		}
	}
}

// scheduled starts a plan that came due. It is false if another run was
// quicker, so that the plan has to wait on.
func (s *Service) scheduled(d dueRun) bool {
	id, o := d.plan, d.occurrence
	if p, err := s.Plans.Get(id); err != nil || p.Schedule == nil || !p.Schedule.Enabled {
		// It was changed while the run was waiting.
		if err == nil {
			o.Result, o.Detail = "skipped", "the schedule was turned off"
			s.record(id, o)
		}
		return true
	}
	runID, err := s.Start(id, "")
	switch {
	case err == errBusy:
		return false
	case err == errStopped:
		return true // the next start of the service reports it
	case err != nil:
		o.Result, o.Detail = "refused", safe(err)
		s.notStarted(id, o, spec.CodeOf(err))
	default:
		o.Detail = runID
		s.record(id, o)
	}
	return true
}
