// SPDX-License-Identifier: Apache-2.0

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/edgar4/thawtest/internal/adapters"
	"github.com/edgar4/thawtest/internal/builtin"
	"github.com/edgar4/thawtest/internal/config"
	"github.com/edgar4/thawtest/internal/engine"
	"github.com/edgar4/thawtest/internal/fixture"
	"github.com/edgar4/thawtest/internal/history"
	"github.com/edgar4/thawtest/internal/journal"
	"github.com/edgar4/thawtest/internal/planner"
	"github.com/edgar4/thawtest/internal/policy"
	"github.com/edgar4/thawtest/internal/registry"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

// heldStep waits until it may go on.
type heldStep struct {
	adapters.ArchiveExtract
	hold *chan struct{}
}

func (s heldStep) Run(ctx context.Context, r sdk.StepRequest) error {
	if *s.hold != nil {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-*s.hold:
		}
	}
	return s.ArchiveExtract.Run(ctx, r)
}

type lab struct {
	t    *testing.T
	dir  string
	id   string
	hold chan struct{}
	now  time.Time
	*Service
}

func newLab(t *testing.T) *lab {
	t.Helper()
	l := &lab{t: t, dir: t.TempDir(), now: time.Now()}
	b, err := fixture.Archive(fixture.Default)
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile("../../examples/filesystem.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.Write(filepath.Join(l.dir, "fixtures"), "backup", b, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(l.file(), text, 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := journal.Open(filepath.Join(l.dir, "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	list := builtin.All(store.WorkspaceDir())
	for i := range list {
		if list[i].Describe().Name == "archive.extract" {
			list[i] = heldStep{hold: &l.hold}
		}
	}
	reg, err := registry.New(list...)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	l.Service = &Service{
		Engine: &engine.Engine{Store: store, Registry: reg, Version: "test", BinarySHA256: strings.Repeat("a", 64), Now: time.Now, Log: log},
		Plans:  Plans{store}, Log: log, Now: func() time.Time { return l.now },
		Load: func(file string) (*planner.Plan, error) {
			b, err := os.ReadFile(file)
			if err != nil {
				return nil, err
			}
			r, err := config.Decode("p.yaml", b)
			if err != nil {
				return nil, err
			}
			return planner.Build(r, reg)
		},
	}
	t.Cleanup(l.Close)
	l.register(nil)
	return l
}

func (l *lab) file() string { return filepath.Join(l.dir, "p.yaml") }

func (l *lab) register(s *Schedule) {
	l.t.Helper()
	p, err := l.Load(l.file())
	if err != nil {
		l.t.Fatal(err)
	}
	l.id = p.Recovery.Metadata.Name
	if _, err := l.Plans.Register(p, l.file(), policy.Approvals{SourceRoots: []string{filepath.Join(l.dir, "fixtures")}}, s, l.now); err != nil {
		l.t.Fatal(err)
	}
}

func (l *lab) wait() {
	if _, _, done := l.current(); done != nil {
		<-done
	}
}

func TestRunsOfRegisteredPlans(t *testing.T) {
	l := newLab(t)
	l.hold = make(chan struct{})
	early := make(chan string)
	for range 4 {
		go func() {
			id, err := l.Start(l.id, "key")
			if err != nil {
				t.Error(err)
			}
			early <- id
		}()
	}
	id := <-early
	for range 3 {
		if other := <-early; other != id {
			t.Errorf("the same key started %s and %s", id, other)
		}
	}
	var err error
	if again, err := l.Start(l.id, "key"); err != nil || again != id {
		t.Errorf("same key: %s, %v", again, err)
	}
	if _, err := l.Start("other", "key"); spec.CodeOf(err) != spec.CodeConfigInvalid {
		t.Errorf("same key for another plan: %v", err)
	}
	if _, err := l.Start(l.id, ""); err != errBusy {
		t.Errorf("second run: %v", err)
	}
	close(l.hold)
	l.wait()
	if st, err := l.Engine.Store.Load(id); err != nil || st.Report == nil || st.Report.ExitCode != 0 {
		t.Fatalf("%+v, %v", st, err)
	}
	if err := l.Cancel(id); err != nil {
		t.Errorf("cancel after the end: %v", err)
	}

	l.hold = make(chan struct{})
	if id, err = l.Start(l.id, ""); err != nil {
		t.Fatal(err)
	}
	if err := l.Cancel(id); err != nil {
		t.Fatal(err)
	}
	l.wait()
	if st, err := l.Engine.Store.Load(id); err != nil || st.Report == nil || st.Report.ExitCode != 130 {
		t.Errorf("cancelled: %+v, %v", st, err)
	}

	l.hold = nil
	f, _ := os.OpenFile(l.file(), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("# a comment changes nothing\n")
	f.Close()
	if _, _, err := l.Plans.Ready(l.id, l.Load); err != nil {
		t.Errorf("comment: %v", err)
	}
	b, _ := os.ReadFile(l.file())
	os.WriteFile(l.file(), bytes.Replace(b, []byte("maxBytes: 1"), []byte("maxBytes: 2"), 1), 0o600)
	if _, err := l.Start(l.id, ""); err != errChanged {
		t.Errorf("changed plan: %v", err)
	}
	l.Close()
	if _, err := l.Start(l.id, ""); err != errStopped {
		t.Errorf("after close: %v", err)
	}
}

func TestSchedulesRunOnce(t *testing.T) {
	l := newLab(t)
	due := at(t, "2026-10-25T00:30:00Z") // 02:30 in Berlin, for the first time
	l.register(&Schedule{Cron: "30 2 * * *", Timezone: "Europe/Berlin", Enabled: true})
	if got := l.collect(due.Add(-time.Minute), nil); len(got) != 0 {
		t.Errorf("early: %v", got)
	}
	if got := l.collect(due, nil); len(got) != 1 {
		t.Fatalf("due: %v", got)
	}
	if got := l.collect(due, nil); len(got) != 0 {
		t.Errorf("a restart started it twice: %v", got)
	}
	if got := l.collect(due.Add(time.Hour), nil); len(got) != 0 {
		t.Errorf("the repeated hour started it twice: %v", got)
	}
	next := due.Add(25 * time.Hour)
	if got := l.collect(next, []dueRun{{plan: l.id}}); len(got) != 1 {
		t.Errorf("overlap: %v", got)
	}
	if o, _ := l.Plans.last(l.id); o.Result != "skipped" || !o.At.Equal(next) {
		t.Errorf("overlap was recorded as %+v", o)
	}
	l.register(&Schedule{Cron: "30 2 * * *", Timezone: "Europe/Berlin"})
	if got := l.collect(next.Add(24*time.Hour), nil); len(got) != 0 {
		t.Errorf("a disabled schedule: %v", got)
	}
}

func TestScheduler(t *testing.T) {
	l := newLab(t)
	l.register(&Schedule{Cron: "* * * * *", Timezone: "UTC", Enabled: true})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { l.Schedule(ctx); close(done) }()
	for range 200 {
		if o, _ := l.Plans.last(l.id); strings.HasPrefix(o.Detail, "run-") {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	<-done
	l.wait()
	runs, err := history.List(l.Engine.Store)
	if err != nil || len(runs) != 1 || runs[0].State != "passed" {
		t.Errorf("runs = %+v, %v", runs, err)
	}
}

func TestIndexIsOnlyACache(t *testing.T) {
	l := newLab(t)
	if _, err := l.Start(l.id, ""); err != nil {
		t.Fatal(err)
	}
	l.wait()
	want, _ := history.List(l.Engine.Store)
	index := filepath.Join(l.dir, "state", "index.json")
	for _, content := range []string{"", "{", `{"version": 99}`, "null"} {
		if err := os.WriteFile(index, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := history.List(l.Engine.Store); err != nil || len(got) != 1 || got[0].RunID != want[0].RunID || got[0].State != "passed" {
			t.Errorf("%q: %+v, %v", content, got, err)
		}
	}
	if ids, err := history.Prune(l.Engine.Store, time.Now().Add(-time.Hour), false); err != nil || len(ids) != 0 {
		t.Errorf("a recent run was pruned: %v, %v", ids, err)
	}
	if ids, err := history.Prune(l.Engine.Store, time.Now().Add(time.Hour), true); err != nil || len(ids) != 1 {
		t.Errorf("dry run: %v, %v", ids, err)
	}
	if ids, err := history.Prune(l.Engine.Store, time.Now().Add(time.Hour), false); err != nil || len(ids) != 1 {
		t.Errorf("prune: %v, %v", ids, err)
	}
	if got, err := history.List(l.Engine.Store); err != nil || len(got) != 0 {
		t.Errorf("after prune: %+v, %v", got, err)
	}
}

type client struct {
	*lab
	url    string
	server *Server
	cookie *http.Cookie
}

func serve(t *testing.T) *client {
	l := newLab(t)
	s := &Server{Service: l.Service, Version: "test", Metrics: true}
	listener, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- s.Serve(ctx, listener) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	c := &client{lab: l, url: "http://" + listener.Addr().String(), server: s}
	if r := c.do("GET", "/healthz", "", nil); r.status != 200 {
		t.Fatal(r)
	}
	return c
}

type response struct {
	status int
	body   string
	header http.Header
}

// do sends a request with "Name: value" headers.
func (c *client) do(method, path, body string, headers []string) response {
	c.t.Helper()
	req, err := http.NewRequest(method, c.url+path, strings.NewReader(body))
	if err != nil {
		c.t.Fatal(err)
	}
	for _, h := range headers {
		name, value, _ := strings.Cut(h, ": ")
		if name == "Host" {
			req.Host = value
		}
		req.Header.Set(name, value)
	}
	if c.cookie != nil {
		req.AddCookie(c.cookie)
	}
	res, err := http.DefaultTransport.RoundTrip(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	return response{res.StatusCode, string(b), res.Header}
}

func (c *client) token() []string {
	t, err := Token(c.Engine.Store)
	if err != nil {
		c.t.Fatal(err)
	}
	return []string{"Authorization: Bearer " + t}
}

func (c *client) login() (csrf string) {
	c.t.Helper()
	token := strings.TrimPrefix(c.token()[0], "Authorization: Bearer ")
	r := c.do("POST", "/login", url.Values{"token": {token}}.Encode(), form)
	set := (&http.Response{Header: r.header}).Cookies()
	if r.status != http.StatusSeeOther || len(set) != 1 || !set[0].HttpOnly || set[0].SameSite != http.SameSiteStrictMode {
		c.t.Fatalf("login: %+v", r)
	}
	c.cookie = set[0]
	for _, s := range c.server.sessions {
		csrf = s.csrf
	}
	return csrf
}

var form = []string{"Content-Type: application/x-www-form-urlencoded"}

func TestAPIAccess(t *testing.T) {
	c := serve(t)
	run := prefix + "/plans/" + c.id + "/runs"
	ok := c.token()
	for name, tt := range map[string]struct {
		method, path string
		headers      []string
		want         int
	}{
		"no token":             {"GET", prefix + "/runs", nil, 401},
		"no token, unknown":    {"GET", prefix + "/runs/x", nil, 401},
		"no token, change":     {"POST", run, nil, 401},
		"wrong token":          {"POST", run, []string{"Authorization: Bearer x"}, 401},
		"empty token":          {"POST", run, []string{"Authorization: Bearer "}, 401},
		"token in the query":   {"GET", prefix + "/runs?token=" + strings.TrimPrefix(ok[0], "Authorization: Bearer "), nil, 401},
		"metrics":              {"GET", "/metrics", nil, 401},
		"foreign host":         {"GET", prefix + "/runs", append([]string{"Host: evil.example"}, ok...), 403},
		"foreign host, health": {"GET", "/healthz", []string{"Host: evil.example"}, 403},
		"foreign origin":       {"POST", run, append([]string{"Origin: http://evil.example"}, ok...), 403},
		"null origin":          {"POST", run, append([]string{"Origin: null"}, ok...), 403},
		"other port":           {"POST", run, append([]string{"Origin: http://127.0.0.1:1"}, ok...), 403},
		"cross-site":           {"POST", run, append([]string{"Sec-Fetch-Site: cross-site", "Sec-Fetch-Mode: navigate"}, ok...), 403},
		"same-site fetch":      {"GET", prefix + "/runs", append([]string{"Sec-Fetch-Site: same-site", "Sec-Fetch-Mode: no-cors"}, ok...), 403},
		"good":                 {"GET", prefix + "/runs", ok, 200},
		"unknown run":          {"GET", prefix + "/runs/run-aaaaaaaaaaaaaaaaaaaaaaaaaa", ok, 404},
		"malformed run":        {"GET", prefix + "/runs/..%2F..%2Fservice-token", ok, 404},
		"unknown plan":         {"POST", prefix + "/plans/nope/runs", ok, 404},
		"path as plan":         {"GET", prefix + "/plans/..%2Fservice-token", ok, 404},
		"unknown resource":     {"GET", prefix + "/secrets", ok, 404},
		"bad limit":            {"GET", prefix + "/runs?limit=9999", ok, 400},
		"bad cursor":           {"GET", prefix + "/runs?cursor=zzz", ok, 400},
		"bad outcome":          {"GET", prefix + "/runs?outcome=great", ok, 400},
	} {
		r := c.do(tt.method, tt.path, "", tt.headers)
		if r.status != tt.want {
			t.Errorf("%s: %d %s, want %d", name, r.status, r.body, tt.want)
		}
		if r.header.Get("Access-Control-Allow-Origin") != "" || !strings.Contains(r.header.Get("Content-Security-Policy"), "default-src 'none'") {
			t.Errorf("%s: headers %v", name, r.header)
		}
	}
	if runs, _ := history.List(c.Engine.Store); len(runs) != 0 {
		t.Errorf("a refused request started a run: %+v", runs)
	}
}

func TestAPIRun(t *testing.T) {
	c := serve(t)
	ok := c.token()
	c.hold = make(chan struct{})
	r := c.do("POST", prefix+"/plans/"+c.id+"/runs", "", append([]string{"Idempotency-Key: a"}, ok...))
	var accepted struct{ RunID string }
	if json.Unmarshal([]byte(r.body), &accepted); r.status != 202 || accepted.RunID == "" {
		t.Fatalf("%+v", r)
	}
	if again := c.do("POST", prefix+"/plans/"+c.id+"/runs", "", append([]string{"Idempotency-Key: a"}, ok...)); again.body != r.body {
		t.Errorf("same key: %+v", again)
	}
	if r := c.do("POST", prefix+"/plans/"+c.id+"/runs", "", ok); r.status != 409 {
		t.Errorf("overlap: %+v", r)
	}
	path := prefix + "/runs/" + accepted.RunID
	time.AfterFunc(700*time.Millisecond, func() { close(c.hold) })
	stream := c.do("GET", path+"/events", "", ok)
	if !strings.HasPrefix(stream.body, "id: 1\n") || !strings.Contains(stream.body, "event: "+string(journal.EventCleanup)) {
		t.Errorf("stream = %s", stream.body)
	}
	if rest := c.do("GET", path+"/events", "", append([]string{"Last-Event-ID: 3"}, ok...)); !strings.HasPrefix(rest.body, "id: 4\n") {
		t.Errorf("resumed stream = %s", rest.body)
	}
	c.wait()
	detail := c.do("GET", path, "", ok)
	if !strings.Contains(detail.body, `"outcome":"passed"`) {
		t.Errorf("detail = %+v", detail)
	}
	st, _ := c.Engine.Store.Load(accepted.RunID)
	for _, secret := range append(tokens(st), c.dir) {
		if strings.Contains(detail.body+stream.body, secret) {
			t.Errorf("%q is in the answer", secret)
		}
	}
	if r := c.do("POST", path+"/cleanup", `{}`, ok); r.status != 400 {
		t.Errorf("cleanup without confirmation: %+v", r)
	}
	if r := c.do("POST", path+"/cleanup", `{"confirm": "`+accepted.RunID+`"}`, ok); r.status != 200 || !strings.Contains(r.body, `"removed":false`) {
		t.Errorf("cleanup: %+v", r)
	}
	sched := prefix + "/schedules/" + c.id
	for body, want := range map[string]int{
		`{"cron": "0 3 * * *", "timezone": "Europe/Berlin", "enabled": true}`: 200,
		`{"cron": "nonsense", "enabled": true}`:                               400,
		`{"cron": "0 3 * * *", "file": "/etc/passwd"}`:                        400,
		strings.Repeat(" ", maxBody+1) + `{}`:                                 400,
	} {
		if r := c.do("PUT", sched, body, ok); r.status != want {
			t.Errorf("%.60s: %+v", body, r)
		}
	}
	if err := c.Engine.Store.WriteFile(occurrenceFile(c.id), []byte("{")); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Plans.last(c.id); err == nil {
		t.Error("a damaged occurrence was accepted")
	}
	if p, _ := c.Plans.Get(c.id); p.Schedule == nil || p.Schedule.Timezone != "Europe/Berlin" || p.File != c.file() {
		t.Errorf("stored = %+v", p)
	}
	c.register(&Schedule{Cron: "0 3 * * *", Timezone: "UTC", Enabled: true})
	if _, err := c.Plans.last(c.id); err != nil {
		t.Errorf("registering again did not repair the schedule: %v", err)
	}
	for _, p := range []string{"/plans", "/plans/" + c.id, "/schedules", "/adapters", "/runs?limit=1&plan=" + c.id} {
		if r := c.do("GET", prefix+p, "", ok); r.status != 200 || strings.Contains(r.body, c.dir) {
			t.Errorf("%s: %+v", p, r)
		}
	}
	m := c.do("GET", "/metrics", "", ok)
	for _, want := range []string{`thawtest_runs{plan="` + c.id + `",outcome="passed"} 1`, `thawtest_last_run_passed{plan="` + c.id + `"} 1`, "thawtest_leftovers 0"} {
		if !strings.Contains(m.body, want) {
			t.Errorf("metrics have no %s:\n%s", want, m.body)
		}
	}
}

func tokens(st *journal.State) (out []string) {
	for _, e := range st.Events {
		if e.Resource != nil {
			out = append(out, e.Resource.Token)
		}
	}
	return out
}

func TestDashboard(t *testing.T) {
	c := serve(t)
	if r := c.do("GET", "/runs", "", nil); r.status != 303 || r.header.Get("Location") != "/login" {
		t.Errorf("without login: %+v", r)
	}
	csrf := c.login()
	c.register(&Schedule{Cron: "0 3 * * *", Timezone: "Europe/Berlin", Enabled: true})
	action := "/plans/" + c.id + "/run"
	for name, tt := range map[string]struct {
		body    string
		headers []string
		want    int
	}{
		"no csrf":     {"", form, 401},
		"wrong csrf":  {"csrf=x", form, 401},
		"csrf in url": {"", nil, 401},
		"cross-site":  {"csrf=" + csrf, append([]string{"Origin: http://evil.example"}, form...), 403},
	} {
		if r := c.do("POST", action+map[bool]string{true: "?csrf=" + csrf}[name == "csrf in url"], tt.body, tt.headers); r.status != tt.want {
			t.Errorf("%s: %+v", name, r)
		}
	}
	r := c.do("POST", action, "csrf="+csrf, form)
	if r.status != 303 || !strings.HasPrefix(r.header.Get("Location"), "/runs/run-") {
		t.Fatalf("run: %+v", r)
	}
	run := r.header.Get("Location")
	c.wait()
	for path, want := range map[string]string{
		"/": c.id, "/plans": c.id, "/plans/" + c.id: "Run now", "/runs": run, "/runs?outcome=failed": "no runs", run: "What this run does not show",
		"/schedules": "Europe/Berlin", "/adapters": "archive.extract",
	} {
		if r := c.do("GET", path, "", nil); r.status != 200 || !strings.Contains(r.body, want) || strings.Contains(r.body, "<script") || strings.Contains(r.body, c.dir) {
			t.Errorf("%s: %d\n%s", path, r.status, r.body)
		}
	}
	if r := c.do("GET", "/runs/run-nope", "", nil); r.status != 404 || !strings.Contains(r.body, "Not available") {
		t.Errorf("unknown run: %+v", r)
	}
	if r := c.do("POST", "/plans/"+c.id+"/schedule", url.Values{"csrf": {csrf}, "cron": {`"><script>alert(1)</script>`}}.Encode(), form); r.status != 400 || strings.Contains(r.body, "<script") {
		t.Errorf("bad schedule: %+v", r)
	}
	if r := c.do("POST", "/logout", "csrf="+csrf, form); r.status != 303 {
		t.Errorf("logout: %+v", r)
	}
	if r := c.do("GET", "/runs", "", nil); r.status != 303 {
		t.Errorf("after logout: %+v", r)
	}
}

func TestHostileTextIsEscaped(t *testing.T) {
	const evil = `<script>alert(1)</script><img src=x onerror=alert(1)>"'`
	s := &Server{Service: &Service{Log: slog.New(slog.DiscardHandler)}}
	task := spec.TaskResult{ID: evil, Adapter: evil, Status: evil, Message: evil, Category: evil}
	entry := history.Entry{RunID: evil, Plan: evil, State: evil}
	now := time.Now()
	for name, data := range map[string]any{
		"run.html": &runView{RunID: evil, Plan: evil, Active: true, Leftovers: true, Report: &spec.Report{Outcome: evil, Scope: evil, Checks: []spec.TaskResult{task}, Steps: []spec.TaskResult{task},
			Causes: []spec.Error{{Code: evil, Message: evil, TaskID: evil}}, Limitations: []string{evil}, RecoveryPoints: []spec.RecoveryPoint{{SourceID: evil, PointID: evil, Provenance: evil}}},
			Events: []eventView{{Type: evil, TaskID: evil, Result: &task}}},
		"overview.html":  &overview{Active: evil, Plans: []planView{{ID: evil, Status: evil, Scope: evil, Last: &entry}}, Leftovers: []history.Entry{entry}, Recent: []trend{{Plan: evil, Runs: []history.Entry{entry}}}},
		"plan.html":      &planView{ID: evil, Status: "ready", Scope: evil, Capabilities: []string{evil}, Checks: []taskView{{ID: evil, Adapter: evil}}, Schedule: &scheduleView{Schedule: Schedule{Cron: evil, Timezone: evil}}},
		"schedules.html": []*scheduleView{{Plan: evil, Schedule: Schedule{Cron: evil, Timezone: evil}, Last: &occurrence{Result: evil, Detail: evil, At: now, Timezone: evil}}},
		"adapters.html":  []adapterView{{Name: evil, Version: evil, Provides: []string{evil}}},
		"error.html":     nil,
	} {
		w := httptest.NewRecorder()
		s.render(w, 200, name, page{Title: evil, CSRF: evil, Problem: evil, Data: data})
		if body := w.Body.String(); w.Code != 200 || strings.Contains(body, "<script") || strings.Contains(body, "<img") || !strings.Contains(body, "&lt;script") {
			t.Errorf("%s: %d\n%s", name, w.Code, body)
		}
	}
}

func TestLoginIsLimited(t *testing.T) {
	c := serve(t)
	for range maxLogins {
		if r := c.do("POST", "/login", "token=x", form); r.status != 401 {
			t.Fatalf("%+v", r)
		}
	}
	token := strings.TrimPrefix(c.token()[0], "Authorization: Bearer ")
	if r := c.do("POST", "/login", "token="+token, form); r.status != 429 {
		t.Errorf("%+v", r)
	}
	c.now = c.now.Add(2 * time.Minute)
	c.login()
	c.now = c.now.Add(sessionTime)
	if r := c.do("GET", "/", "", nil); r.status != 303 {
		t.Errorf("expired session: %+v", r)
	}
}

func TestOnlyThisMachineIsServed(t *testing.T) {
	for _, a := range []string{"0.0.0.0:0", ":0", "[::]:0", "192.168.1.5:0", "example.com:0", "localhost:0", "127.0.0.1"} {
		if l, err := Listen(a); spec.CodeOf(err) != spec.CodePolicyDenied {
			t.Errorf("%s: %v", a, err)
			if l != nil {
				l.Close()
			}
		}
	}
}

type inbox struct {
	*httptest.Server
	mu         sync.Mutex
	down       bool
	choke      string // gets no answer
	bodies     []string
	signatures []string
}

func newInbox(t *testing.T) *inbox {
	in := &inbox{}
	in.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in.mu.Lock()
		defer in.mu.Unlock()
		if in.down {
			w.WriteHeader(500)
			return
		}
		b, _ := io.ReadAll(r.Body)
		if in.choke != "" && strings.Contains(string(b), in.choke) {
			panic(http.ErrAbortHandler)
		}
		in.bodies, in.signatures = append(in.bodies, string(b)), append(in.signatures, r.Header.Get("X-Thawtest-Signature"))
	}))
	t.Cleanup(in.Close)
	return in
}

func (in *inbox) set(down bool) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.down = down
}

// notifier makes the service report to the inbox, as after a restart.
func (l *lab) notifier(in *inbox, always bool) *Notifier {
	l.t.Helper()
	n, err := NewNotifier(in.URL, always, []byte("secret"), l.Plans.Store, slog.New(slog.DiscardHandler))
	if err != nil {
		l.t.Fatal(err)
	}
	n.pause = time.Millisecond
	n.Start()
	return n
}

func (l *lab) pendingFiles() int {
	names, err := l.Plans.Store.FileNames("notifications")
	if err != nil {
		l.t.Fatal(err)
	}
	return len(names)
}

func TestNotifications(t *testing.T) {
	l, in := newLab(t), newInbox(t)
	failed := &spec.Report{ExitCode: 1, Outcome: spec.OutcomeFailed, Checks: []spec.TaskResult{{Message: "canary"}}}

	in.set(true)
	n := l.notifier(in, false)
	n.begin("run-a", "p")
	n.finish("run-a", "p", &spec.Report{}, nil)
	n.begin("run-b", "p")
	n.finish("run-b", "p", failed, nil)
	n.begin("run-c", "p")
	n.begin("run-f", "p")
	n.finish("run-f", "p", &spec.Report{}, errStopped)
	n.close()
	if got := l.pendingFiles(); len(in.bodies) != 0 || got != 3 {
		t.Fatalf("%d waiting, sent %v", got, in.bodies)
	}

	in.set(false)
	l.notifier(in, false).close()
	if len(in.bodies) != 3 || l.pendingFiles() != 0 {
		t.Fatalf("%d waiting, sent %v", l.pendingFiles(), in.bodies)
	}
	all := strings.Join(in.bodies, "\n")
	for _, want := range []string{`"id":"run-b"`, `"outcome":"failed"`, `"id":"run-c"`, `"outcome":"not-run"`, `"reason":"no-report"`} {
		if !strings.Contains(all, want) {
			t.Errorf("%s is missing in %s", want, all)
		}
	}
	if strings.Contains(all, "canary") || !strings.HasPrefix(in.signatures[0], "sha256=") {
		t.Errorf("%s %v", all, in.signatures)
	}

	old, _ := json.Marshal(pending{Plan: "p", Since: time.Now().Add(-8 * 24 * time.Hour), Body: json.RawMessage(`{}`)})
	l.Plans.Store.WriteFile("notifications/old.json", old)
	l.Plans.Store.WriteFile("notifications/bad.json", []byte("{"))
	in.set(true)
	l.notifier(in, false).close()
	if got := l.pendingFiles(); got != 0 {
		t.Errorf("%d notification(s) are kept for ever", got)
	}

	in.set(false)
	in.choke = "run-d"
	n = l.notifier(in, false)
	n.finish("run-d", "p", failed, nil)
	for range 200 {
		n.mu.Lock()
		tried := n.queue["run-d"].wait
		n.mu.Unlock()
		if tried > 8*n.pause {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	n.finish("run-e", "p", failed, nil)
	n.close()
	if got := l.pendingFiles(); got != 1 || !strings.Contains(in.bodies[len(in.bodies)-1], "run-e") {
		t.Errorf("%d waiting; one bad notification held up the next: %v", got, in.bodies)
	}

	for _, u := range []string{"http://example.com/x", "ftp://example.com", "https://user:pw@example.com", "x"} {
		if _, err := NewNotifier(u, false, nil, nil, nil); err == nil {
			t.Errorf("%s was accepted", u)
		}
	}
}

func TestRunsThatDidNotStartAreReported(t *testing.T) {
	l, in := newLab(t), newInbox(t)
	l.Notify = l.notifier(in, false)
	added := at(t, "2026-05-04T12:00:00Z")
	l.now = added
	l.register(&Schedule{Cron: "0 3 * * *", Timezone: "UTC", Enabled: true})
	expect := func(result, due string) {
		t.Helper()
		if o, err := l.Plans.last(l.id); err != nil || o.Result != result || !o.At.Equal(at(t, due)) {
			t.Errorf("recorded %+v, %v; want %s at %s", o, err, result, due)
		}
	}

	l.missed(added.Add(time.Hour), true)
	if o, _ := l.Plans.last(l.id); o.Result != "" {
		t.Errorf("reported before it was due: %+v", o)
	}
	l.missed(added.Add(48*time.Hour), true)
	expect("missed", "2026-05-06T03:00:00Z")
	l.missed(added.Add(48*time.Hour), true)

	due := at(t, "2026-05-07T03:00:00Z")
	if got := l.collect(due, nil); len(got) != 1 {
		t.Fatal(got)
	}
	l.missed(due.Add(time.Minute), false)
	expect("started", "2026-05-07T03:00:00Z")
	l.missed(due.Add(time.Minute), true)
	expect("missed", "2026-05-07T03:00:00Z")

	due = due.Add(24 * time.Hour)
	l.collect(due, []dueRun{{plan: l.id}})
	expect("skipped", "2026-05-08T03:00:00Z")

	due = due.Add(24 * time.Hour)
	text, _ := os.ReadFile(l.file())
	os.WriteFile(l.file(), bytes.Replace(text, []byte("maxBytes: 1"), []byte("maxBytes: 2"), 1), 0o600)
	waiting := l.collect(due, nil)
	if got := l.collect(due.Add(24*time.Hour), waiting); len(got) != 1 {
		t.Errorf("waiting: %v", got)
	}
	if !l.scheduled(waiting[0]) {
		t.Error("a refused plan keeps waiting")
	}
	expect("skipped", "2026-05-10T03:00:00Z")
	os.WriteFile(l.file(), text, 0o600)

	l.Plans.Store.WriteFile("plans/"+l.id+".json", []byte("{"))
	l.collect(due.Add(25*time.Hour), nil)
	l.collect(due.Add(26*time.Hour), nil)
	l.Close()
	var reasons []string
	for _, b := range in.bodies {
		var v notification
		if err := json.Unmarshal([]byte(b), &v); err != nil || v.Plan != l.id || v.Outcome != "not-run" || v.DueAt.IsZero() || strings.Contains(b, l.dir) {
			t.Errorf("%s, %v", b, err)
		}
		reasons = append(reasons, v.Reason)
	}
	slices.Sort(reasons)
	if want := []string{"damaged", "missed", "missed", "refused", "skipped", "skipped"}; !slices.Equal(reasons, want) {
		t.Errorf("reported %v, want %v", reasons, want)
	}
}

func TestSchedulesAreKept(t *testing.T) {
	l := newLab(t)
	s := &Schedule{Cron: "0 3 * * *", Timezone: "UTC", Enabled: true}
	first := l.now
	l.register(s)
	l.now = first.Add(time.Hour)
	l.register(nil)
	r, err := l.Plans.Get(l.id)
	if err != nil || r.Schedule == nil || *r.Schedule != *s || !r.ScheduledAt.Equal(first) || !r.AddedAt.Equal(l.now) {
		t.Errorf("%+v, %v", r, err)
	}
	changed := *s
	changed.Cron = "0 4 * * *"
	l.register(&changed)
	if r, _ = l.Plans.Get(l.id); !r.ScheduledAt.Equal(l.now) {
		t.Errorf("a changed schedule counts from %s", r.ScheduledAt)
	}
	l.register(&Schedule{})
	if r, _ = l.Plans.Get(l.id); r.Schedule != nil {
		t.Errorf("not removed: %+v", r.Schedule)
	}
	l.Plans.Store.WriteFile("plans/"+l.id+".json", []byte("{"))
	p, _ := l.Load(l.file())
	if _, err := l.Plans.Register(p, l.file(), policy.Approvals{}, nil, l.now); err == nil {
		t.Error("the schedule of a damaged registration was dropped silently")
	}
	l.register(s)
}

func TestHealth(t *testing.T) {
	l := newLab(t)
	check := func(maxAge time.Duration, want ...string) {
		t.Helper()
		got, err := l.Health(maxAge)
		if err != nil || len(got) != 1 {
			t.Fatalf("%+v, %v", got, err)
		}
		if h := got[0]; h.OK != (len(want) == 0) || len(h.Problems) != len(want) {
			t.Errorf("problems %q, want %q", h.Problems, want)
		} else {
			for i, w := range want {
				if !strings.Contains(h.Problems[i], w) {
					t.Errorf("problem %q, want %q", h.Problems[i], w)
				}
			}
		}
	}
	check(0, "has passed yet")
	if _, err := l.Start(l.id, ""); err != nil {
		t.Fatal(err)
	}
	l.wait()
	check(time.Hour)
	l.register(&Schedule{Cron: "0 3 * * *", Timezone: "UTC", Enabled: true})
	check(0)
	l.now = l.now.Add(26 * time.Hour)
	check(25*time.Hour, "in the last 25h", "last due")
	if h, _ := l.Health(0); !h[0].LastPassed.Equal(*h[0].LastRun.FinishedAt) {
		t.Errorf("the age counts from %s", h[0].LastPassed)
	}
	if v, err := (&Server{Service: l.Service}).overview(); err != nil || len(v.Recent) != 1 {
		t.Errorf("recent runs: %+v, %v", v, err)
	}
	l.register(&Schedule{Cron: "0 4 * * *", Timezone: "UTC", Enabled: true})
	check(0)

	l.now = time.Now()
	text, _ := os.ReadFile(l.file())
	os.WriteFile(l.file(), bytes.Replace(text, []byte("maxBytes: 1"), []byte("maxBytes: 2"), 1), 0o600)
	l.register(nil)
	check(0, "has passed yet")
	if v, err := (&Server{Service: l.Service}).overview(); err != nil || len(v.Recent) != 0 {
		t.Errorf("runs of an earlier version: %+v, %v", v, err)
	}
	os.WriteFile(l.file(), text, 0o600)
	p, _ := l.Load(l.file())
	if _, err := l.Plans.Register(p, l.file(), policy.Approvals{}, nil, l.now); err != nil {
		t.Fatal(err)
	}
	check(0, "it cannot run: POLICY_DENIED")
	l.register(nil)
	check(0)
	os.WriteFile(l.file(), append(text, "\nnonsense: 1\n"...), 0o600)
	check(0, "it cannot run")
	os.WriteFile(l.file(), text, 0o600)

	l.hold = make(chan struct{})
	id, err := l.Start(l.id, "")
	if err != nil {
		t.Fatal(err)
	}
	check(0)
	l.Cancel(id)
	l.wait()
	check(0, "the last run ended as cancelled")
	if _, err := l.Start(l.id, ""); err != nil {
		t.Fatal(err)
	}
	close(l.hold)
	l.wait()
	check(0)
	report := filepath.Join(l.dir, "state", "runs", id, "report.json")
	st, _ := l.Engine.Store.Load(id)
	st.Report.FinishedAt = time.Now().Add(time.Minute)
	b, _ := json.Marshal(st.Report)
	os.WriteFile(report, b, 0o600)
	check(0, "the last run ended as cancelled")
	os.WriteFile(report, []byte("{"), 0o600)
	check(0)
	if _, err := l.Start(l.id, ""); err != nil {
		t.Fatal(err)
	}
	l.wait()
	runs, _ := history.List(l.Engine.Store)
	os.WriteFile(filepath.Join(l.dir, "state", "runs", runs[0].RunID, "report.json"), []byte("{"), 0o600)
	check(0, "the last run ended as damaged")

	l.Plans.Store.WriteFile("plans/"+l.id+".json", []byte("{"))
	check(0, "damaged")
}
