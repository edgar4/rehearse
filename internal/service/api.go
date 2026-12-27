// SPDX-License-Identifier: Apache-2.0

package service

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/edgar4/thawtest/internal/history"
	"github.com/edgar4/thawtest/internal/journal"
	"github.com/edgar4/thawtest/internal/planner"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

const prefix = "/api/v1alpha1"

type apiError struct {
	Code      spec.Code `json:"code"`
	Message   string    `json:"message"`
	RequestID string    `json:"requestId"`
}

func (s *Server) fail(w http.ResponseWriter, _ *http.Request, status int, code spec.Code, message string) {
	send(w, status, apiError{code, message, strings.ToLower(rand.Text()[:12])})
}

func send(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func statusOf(err error) int {
	switch {
	case errors.Is(err, errBusy), errors.Is(err, errStopped), errors.Is(err, journal.ErrActive):
		return http.StatusConflict
	case errors.Is(err, errNoPlan), errors.Is(err, journal.ErrNoRun):
		return http.StatusNotFound
	}
	switch spec.CodeOf(err) {
	case spec.CodeConfigInvalid:
		return http.StatusBadRequest
	case spec.CodeReferenceInvalid, spec.CodeVersionUnsupported, spec.CodePolicyDenied, spec.CodeCapabilityUnavailable, spec.CodeEvidenceUnknown:
		return http.StatusUnprocessableEntity
	}
	return http.StatusInternalServerError
}

func publicError(err error) *spec.Error {
	if e, ok := errors.AsType[*spec.Error](err); ok {
		return e
	}
	return spec.NewError(spec.CodeAdapterError, "an internal error occurred")
}

func (s *Server) api(mux *http.ServeMux) {
	handle := func(pattern string, f func(http.ResponseWriter, *http.Request) (int, any, error)) {
		method, path, _ := strings.Cut(pattern, " ")
		mux.HandleFunc(method+" "+prefix+path, func(w http.ResponseWriter, r *http.Request) {
			if !s.allowed(r) {
				s.fail(w, r, http.StatusUnauthorized, spec.CodePolicyDenied, "a valid access token is needed")
				return
			}
			status, v, err := f(w, r)
			if err != nil {
				e := publicError(err)
				s.fail(w, r, statusOf(err), e.Code, e.Message)
			} else if v != nil {
				send(w, status, v)
			}
		})
	}
	handle("GET /plans", func(_ http.ResponseWriter, r *http.Request) (int, any, error) {
		v, err := s.planViews()
		return 200, map[string]any{"plans": v}, err
	})
	handle("GET /plans/{id}", func(_ http.ResponseWriter, r *http.Request) (int, any, error) {
		v, err := s.planView(r.PathValue("id"))
		return 200, v, err
	})
	handle("POST /plans/{id}/runs", func(_ http.ResponseWriter, r *http.Request) (int, any, error) {
		key := r.Header.Get("Idempotency-Key")
		if len(key) > 200 {
			return 0, nil, spec.NewError(spec.CodeConfigInvalid, "the idempotency key is too long")
		}
		id, err := s.Service.Start(r.PathValue("id"), key)
		return http.StatusAccepted, map[string]string{"runId": id}, err
	})
	handle("GET /runs", func(_ http.ResponseWriter, r *http.Request) (int, any, error) {
		v, err := s.runPage(r)
		return 200, v, err
	})
	handle("GET /runs/{id}", func(_ http.ResponseWriter, r *http.Request) (int, any, error) {
		v, err := s.runView(r.PathValue("id"))
		return 200, v, err
	})
	handle("GET /runs/{id}/events", func(w http.ResponseWriter, r *http.Request) (int, any, error) {
		return 0, nil, s.stream(w, r)
	})
	handle("POST /runs/{id}/cancel", func(_ http.ResponseWriter, r *http.Request) (int, any, error) {
		return http.StatusAccepted, map[string]string{"runId": r.PathValue("id")}, s.Service.Cancel(r.PathValue("id"))
	})
	handle("POST /runs/{id}/cleanup", func(_ http.ResponseWriter, r *http.Request) (int, any, error) {
		var body struct {
			Confirm string `json:"confirm"`
		}
		if err := decode(r, &body); err != nil {
			return 0, nil, err
		}
		if body.Confirm != r.PathValue("id") {
			return 0, nil, spec.NewError(spec.CodeConfigInvalid, "repeat the run ID in confirm; cleanup deletes the restored data of this run")
		}
		left, err := s.Service.Engine.Cleanup(context.WithoutCancel(r.Context()), body.Confirm, false)
		return 200, map[string]any{"runId": left.RunID, "removed": left.Resource != ""}, err
	})
	handle("GET /adapters", func(http.ResponseWriter, *http.Request) (int, any, error) {
		return 200, map[string]any{"adapters": s.adapterViews()}, nil
	})
	handle("GET /schedules", func(http.ResponseWriter, *http.Request) (int, any, error) {
		v, err := s.scheduleViews()
		return 200, map[string]any{"schedules": v}, err
	})
	handle("PUT /schedules/{id}", func(_ http.ResponseWriter, r *http.Request) (int, any, error) {
		var body Schedule
		if err := decode(r, &body); err != nil {
			return 0, nil, err
		}
		if err := s.setSchedule(r.PathValue("id"), body); err != nil {
			return 0, nil, err
		}
		v, err := s.planView(r.PathValue("id"))
		return 200, v, err
	})
	if s.Metrics {
		mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, r *http.Request) {
			if !s.allowed(r) {
				s.fail(w, r, http.StatusUnauthorized, spec.CodePolicyDenied, "a valid access token is needed")
				return
			}
			s.metrics(w)
		})
	}
	mux.HandleFunc(prefix+"/", func(w http.ResponseWriter, r *http.Request) {
		s.fail(w, r, http.StatusNotFound, spec.CodeReferenceInvalid, "there is no such resource")
	})
}

func decode(r *http.Request, v any) error {
	b, err := io.ReadAll(r.Body)
	if err != nil || jsonv2.Unmarshal(b, v, jsonv2.RejectUnknownMembers(true)) != nil {
		return spec.NewError(spec.CodeConfigInvalid, "the body is not the expected JSON")
	}
	return nil
}

func (s *Server) setSchedule(id string, x Schedule) error {
	return s.Service.Plans.SetSchedule(id, x, s.Service.Now())
}

type planView struct {
	ID           string           `json:"id"`
	Status       string           `json:"status"` // ready, or why it cannot run
	Scope        string           `json:"scope,omitempty"`
	SHA256       string           `json:"sha256"`
	Environment  string           `json:"environment,omitempty"`
	Sources      []taskView       `json:"sources,omitempty"`
	Steps        []taskView       `json:"steps,omitempty"`
	Checks       []taskView       `json:"checks,omitempty"`
	Capabilities []string         `json:"requiredCapabilities,omitempty"`
	Objectives   *spec.Objectives `json:"objectives,omitempty"`
	Schedule     *scheduleView    `json:"schedule,omitempty"`
	Last         *history.Entry   `json:"lastRun,omitempty"`
	Overdue      bool             `json:"overdue"` // no run has passed since it was last due
}

// taskView leaves the config out, because it can contain paths and names.
type taskView struct {
	ID       string `json:"id"`
	Adapter  string `json:"adapter"`
	Optional bool   `json:"optional,omitempty"`
}

type scheduleView struct {
	Plan string `json:"plan"`
	Schedule
	Next *time.Time  `json:"next"`
	Last *occurrence `json:"last"`
}

func (s *Server) view(p Registered, runs []history.Entry) planView {
	v := planView{ID: p.ID, SHA256: p.SHA256, Status: "ready", Schedule: s.scheduleView(p)}
	if i := slices.IndexFunc(runs, func(r history.Entry) bool { return r.Plan == p.ID }); i >= 0 {
		v.Last = &runs[i]
	}
	v.Overdue = p.overdue(p.lastPassed(runs), s.Service.Now())
	plan, _, err := s.Service.Plans.Ready(p.ID, s.Service.Load)
	if err != nil {
		v.Status = publicError(err).Message
		return v
	}
	v.describe(plan)
	return v
}

// ran tells whether a run belongs to the plan as it is registered now.
func (r Registered) ran(e history.Entry) bool { return e.Plan == r.ID && e.PlanSHA256 == r.SHA256 }

func (r Registered) lastPassed(runs []history.Entry) *history.Entry {
	i := slices.IndexFunc(runs, func(e history.Entry) bool { return r.ran(e) && e.State == string(spec.OutcomePassed) })
	if i < 0 {
		return nil
	}
	return &runs[i]
}

func (r Registered) overdue(passed *history.Entry, now time.Time) bool {
	if r.Schedule == nil || !r.Schedule.Enabled {
		return false
	}
	c, err := parseCron(r.Schedule.Cron, r.Schedule.Timezone)
	if err != nil {
		return true
	}
	since := r.scheduledSince()
	if passed != nil && passed.StartedAt.After(since) {
		since = passed.StartedAt
	}
	const grace = time.Hour
	next := c.next(since)
	return !next.IsZero() && now.After(next.Add(grace))
}

func (v *planView) describe(p *planner.Plan) {
	x := p.Recovery.Spec
	v.Scope, v.Environment, v.Capabilities, v.Objectives = x.Scope, x.Environment.Adapter, p.Capabilities, x.Objectives
	for _, t := range x.Sources {
		v.Sources = append(v.Sources, taskView{ID: t.ID, Adapter: t.Adapter})
	}
	for _, t := range p.Tasks {
		if !t.Check {
			v.Steps = append(v.Steps, taskView{ID: t.ID, Adapter: t.Adapter})
		}
	}
	for _, t := range x.Checks {
		v.Checks = append(v.Checks, taskView{ID: t.ID, Adapter: t.Adapter, Optional: !t.IsRequired()})
	}
}

func (s *Server) planViews() ([]planView, error) {
	plans, err := s.Service.Plans.List()
	if err != nil {
		return nil, err
	}
	runs, err := history.List(s.Service.Engine.Store)
	if err != nil {
		return nil, err
	}
	out := []planView{}
	for _, p := range plans {
		out = append(out, s.view(p, runs))
	}
	return out, nil
}

func (s *Server) planView(id string) (*planView, error) {
	p, err := s.Service.Plans.Get(id)
	if err != nil {
		return nil, err
	}
	runs, err := history.List(s.Service.Engine.Store)
	if err != nil {
		return nil, err
	}
	v := s.view(p, runs)
	return &v, nil
}

func (s *Server) scheduleView(p Registered) *scheduleView {
	if p.Schedule == nil {
		return nil
	}
	v := &scheduleView{Plan: p.ID, Schedule: *p.Schedule}
	if o, err := s.Service.Plans.last(p.ID); err == nil && o.Key != "" {
		v.Last = &o
	}
	if next := p.Schedule.Next(s.Service.Now()).UTC(); !next.IsZero() {
		v.Next = &next
	}
	return v
}

func (s *Server) scheduleViews() ([]*scheduleView, error) {
	plans, err := s.Service.Plans.List()
	out := []*scheduleView{}
	for _, p := range plans {
		if v := s.scheduleView(p); v != nil {
			out = append(out, v)
		}
	}
	return out, err
}

type adapterView struct {
	Name     string   `json:"name"`
	Kind     sdk.Kind `json:"kind"`
	Version  string   `json:"version"`
	Plugin   bool     `json:"plugin"`
	Provides []string `json:"provides"`
	Requires []string `json:"requires"`
}

func (s *Server) adapterViews() []adapterView {
	out := []adapterView{}
	for _, d := range s.Service.Engine.Registry.Descriptors() {
		out = append(out, adapterView{d.Name, d.Kind, d.Version, d.SHA256 != "", append([]string{}, d.Provides...), append([]string{}, d.Requires...)})
	}
	return out
}

type runPage struct {
	Runs []history.Entry `json:"runs"`
	Next string          `json:"next,omitempty"`
}

func (s *Server) runPage(r *http.Request) (*runPage, error) {
	q := r.URL.Query()
	bad := spec.NewError(spec.CodeConfigInvalid, "limit, cursor, plan or outcome is not valid")
	limit := 50
	if l := q.Get("limit"); l != "" {
		var err error
		if limit, err = strconv.Atoi(l); err != nil || limit < 1 || limit > 200 {
			return nil, bad
		}
	}
	plan, outcome := q.Get("plan"), q.Get("outcome")
	if plan != "" && !planID.MatchString(plan) || outcome != "" && !slices.Contains(history.Outcomes, outcome) {
		return nil, bad
	}
	all, err := history.List(s.Service.Engine.Store)
	if err != nil {
		return nil, err
	}
	if c := q.Get("cursor"); c != "" {
		id, err := base64.RawURLEncoding.DecodeString(c)
		i := slices.IndexFunc(all, func(e history.Entry) bool { return e.RunID == string(id) })
		if err != nil || i < 0 {
			return nil, bad
		}
		all = all[i+1:]
	}
	p := &runPage{Runs: []history.Entry{}}
	for _, e := range all {
		if plan != "" && e.Plan != plan || outcome != "" && e.State != outcome {
			continue
		}
		if len(p.Runs) == limit {
			p.Next = base64.RawURLEncoding.EncodeToString([]byte(p.Runs[limit-1].RunID))
			break
		}
		p.Runs = append(p.Runs, e)
	}
	return p, nil
}

// eventView leaves out the resource, whose token is a secret.
type eventView struct {
	Seq    int64               `json:"seq"`
	Time   time.Time           `json:"time"`
	Type   journal.EventType   `json:"type"`
	TaskID string              `json:"taskId,omitempty"`
	Result *spec.TaskResult    `json:"result,omitempty"`
	Point  *spec.RecoveryPoint `json:"point,omitempty"`
	Cause  *spec.Error         `json:"cause,omitempty"`
}

type runView struct {
	RunID     string       `json:"runId"`
	Plan      string       `json:"plan"`
	Active    bool         `json:"active"`
	Leftovers bool         `json:"leftovers"`
	Report    *spec.Report `json:"report"`
	Events    []eventView  `json:"events"`
}

func (s *Server) runView(id string) (*runView, error) {
	st, err := s.Service.Engine.Store.Load(id)
	if err != nil {
		return nil, err
	}
	v := &runView{RunID: id, Plan: st.Lock.Plan.Metadata.Name, Active: st.Report == nil, Leftovers: st.Leftovers(), Report: st.Report, Events: []eventView{}}
	for _, e := range st.Events {
		v.Events = append(v.Events, eventView{e.Seq, e.Time, e.Type, e.TaskID, e.Result, e.Point, e.Cause})
	}
	return v, nil
}

// stream sends events until the run has its report.
func (s *Server) stream(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("id")
	after := int64(0)
	if h := r.Header.Get("Last-Event-ID"); h != "" {
		var err error
		if after, err = strconv.ParseInt(h, 10, 64); err != nil || after < 0 {
			return spec.NewError(spec.CodeConfigInvalid, "Last-Event-ID is not valid")
		}
	}
	v, err := s.runView(id)
	if err != nil {
		return err
	}
	s.mu.Lock()
	full := s.streams >= maxStreams
	if !full {
		s.streams++
	}
	s.mu.Unlock()
	if full {
		s.fail(w, r, http.StatusTooManyRequests, spec.CodeLimitExceeded, "too many event streams are open")
		return nil
	}
	defer func() { s.mu.Lock(); s.streams--; s.mu.Unlock() }()
	w.Header().Set("Content-Type", "text/event-stream")
	flush := http.NewResponseController(w)
	// The timeouts of the server are meant for short requests.
	flush.SetReadDeadline(time.Time{})
	end := time.After(30 * time.Minute)
	for {
		for _, e := range v.Events {
			if e.Seq <= after {
				continue
			}
			after = e.Seq
			b, err := json.Marshal(e)
			if err != nil {
				return nil
			}
			flush.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := fmt.Fprintf(w, "id: %d\nevent: %s\ndata: %s\n\n", e.Seq, e.Type, b); err != nil {
				return nil
			}
		}
		flush.Flush()
		if !v.Active {
			return nil
		}
		select {
		case <-r.Context().Done():
			return nil
		case <-end:
			return nil
		case <-time.After(300 * time.Millisecond):
		}
		if v, err = s.runView(id); err != nil {
			return nil
		}
	}
}

// metrics only has labels for registered plans, so their number is limited.
func (s *Server) metrics(w http.ResponseWriter) {
	plans, err := s.Service.Plans.List()
	if err == nil {
		var runs []history.Entry
		if runs, err = history.List(s.Service.Engine.Store); err == nil {
			w.Header().Set("Content-Type", "text/plain; version=0.0.4")
			writeMetrics(w, plans, runs)
			return
		}
	}
	http.Error(w, "the state cannot be read", http.StatusInternalServerError)
}

func writeMetrics(w io.Writer, plans []Registered, runs []history.Entry) {
	const maxPlans = 100
	plans = plans[:min(len(plans), maxPlans)]
	fmt.Fprint(w, "# HELP thawtest_runs Recorded runs of registered plans by outcome.\n# TYPE thawtest_runs gauge\n")
	last := map[string]history.Entry{}
	for _, p := range plans {
		count := map[string]int{}
		for _, r := range runs {
			if r.Plan == p.ID {
				count[r.State]++
				if _, seen := last[p.ID]; !seen && r.FinishedAt != nil {
					last[p.ID] = r
				}
			}
		}
		for _, o := range history.Outcomes {
			fmt.Fprintf(w, "thawtest_runs{plan=%q,outcome=%q} %d\n", p.ID, o, count[o])
		}
	}
	gauge := func(name, help string, value func(history.Entry) (float64, bool)) {
		fmt.Fprintf(w, "# HELP %s %s\n# TYPE %s gauge\n", name, help, name)
		for _, p := range plans {
			if r, ok := last[p.ID]; ok {
				if v, ok := value(r); ok {
					fmt.Fprintf(w, "%s{plan=%q} %s\n", name, p.ID, strconv.FormatFloat(v, 'f', -1, 64))
				}
			}
		}
	}
	seconds := func(ms *int64) (float64, bool) {
		if ms == nil {
			return 0, false
		}
		return float64(*ms) / 1000, true
	}
	gauge("thawtest_last_run_passed", "1 if the last finished run passed.", func(r history.Entry) (float64, bool) {
		if *r.ExitCode == 0 {
			return 1, true
		}
		return 0, true
	})
	gauge("thawtest_last_run_finished_timestamp_seconds", "When the last run finished.", func(r history.Entry) (float64, bool) { return float64(r.FinishedAt.Unix()), true })
	gauge("thawtest_last_recovery_duration_seconds", "Recovery time of the last run, if it was verified.", func(r history.Entry) (float64, bool) { return seconds(r.DurationMs) })
	gauge("thawtest_last_backup_age_seconds", "Age of the backup in the last run, if it is known.", func(r history.Entry) (float64, bool) { return seconds(r.BackupAgeMs) })
	left := 0
	for _, r := range runs {
		if r.Leftovers {
			left++
		}
	}
	fmt.Fprintf(w, "# HELP thawtest_leftovers Runs whose cleanup is incomplete.\n# TYPE thawtest_leftovers gauge\nthawtest_leftovers %d\n", left)
}
