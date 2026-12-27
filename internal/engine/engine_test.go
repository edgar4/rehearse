// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/edgar4/thawtest/internal/adapters"
	"github.com/edgar4/thawtest/internal/builtin"
	"github.com/edgar4/thawtest/internal/config"
	"github.com/edgar4/thawtest/internal/fixture"
	"github.com/edgar4/thawtest/internal/journal"
	"github.com/edgar4/thawtest/internal/planner"
	"github.com/edgar4/thawtest/internal/policy"
	"github.com/edgar4/thawtest/internal/registry"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

type lab struct {
	t      *testing.T
	dir    string
	engine *Engine
	files  []fixture.File
	at     time.Time
	edits  []string
	group  string
	wrap   func(sdk.Adapter) sdk.Adapter
	ctx    context.Context
	now    func() time.Time
}

func newLab(t *testing.T) *lab {
	return &lab{t: t, dir: t.TempDir(), files: fixture.Default, at: time.Now(), ctx: context.Background(), now: time.Now}
}

func (l *lab) state() string { return filepath.Join(l.dir, "state") }

func (l *lab) open() *Engine {
	l.t.Helper()
	store, err := journal.Open(l.state())
	if err != nil {
		l.t.Fatal(err)
	}
	l.t.Cleanup(func() { store.Close() })
	list := builtin.All(store.WorkspaceDir())
	if l.wrap != nil {
		for i := range list {
			list[i] = l.wrap(list[i])
		}
	}
	reg, err := registry.New(list...)
	if err != nil {
		l.t.Fatal(err)
	}
	return &Engine{Store: store, Registry: reg, Version: "test", BinarySHA256: strings.Repeat("a", 64), Now: l.now, Log: slog.New(slog.DiscardHandler)}
}

func (l *lab) run() (*spec.Report, error) {
	l.t.Helper()
	b, err := fixture.Archive(l.files)
	if err != nil {
		l.t.Fatal(err)
	}
	if err := fixture.Write(filepath.Join(l.dir, "fixtures"), "backup", b, l.at); err != nil {
		l.t.Fatal(err)
	}
	if meta := filepath.Join(l.dir, "fixtures", "backup.metadata.json"); l.group != "" {
		b, err := os.ReadFile(meta)
		if err == nil {
			err = os.WriteFile(meta, bytes.Replace(b, []byte("{"), []byte(`{"consistencyGroup": "`+l.group+`",`), 1), 0o644)
		}
		if err != nil {
			l.t.Fatal(err)
		}
	}
	text, err := os.ReadFile("../fixture/plan.yaml")
	if err != nil {
		l.t.Fatal(err)
	}
	plan := string(text)
	for i := 0; i < len(l.edits); i += 2 {
		if !strings.Contains(plan, l.edits[i]) {
			l.t.Fatalf("the example has no %q", l.edits[i])
		}
		plan = strings.Replace(plan, l.edits[i], l.edits[i+1], 1)
	}
	l.engine = l.open()
	r, err := config.Decode("p.yaml", []byte(plan))
	if err != nil {
		l.t.Fatal(err)
	}
	p, err := planner.Build(r, l.engine.Registry)
	if err != nil {
		l.t.Fatal(err)
	}
	host, err := policy.New(filepath.Join(l.dir, "p.yaml"), policy.Approvals{SourceRoots: []string{filepath.Join(l.dir, "fixtures")}})
	if err != nil {
		l.t.Fatal(err)
	}
	return l.engine.Run(l.ctx, p, host, nil)
}

func (l *lab) must(exit int) *spec.Report {
	l.t.Helper()
	r, err := l.run()
	if err != nil {
		l.t.Fatal(err)
	}
	if r.ExitCode != exit {
		l.t.Errorf("exit = %d, want %d; causes %v", r.ExitCode, exit, r.Causes)
	}
	return r
}

func (l *lab) workspaces() []string {
	entries, _ := os.ReadDir(filepath.Join(l.state(), "workspaces"))
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func (l *lab) clean() {
	l.t.Helper()
	if w := l.workspaces(); len(w) != 0 {
		l.t.Errorf("left behind: %v", w)
	}
}

func TestRecoveryPasses(t *testing.T) {
	l := newLab(t)
	r := l.must(0)
	if r.Outcome != spec.OutcomePassed || r.Cleanup.Status != spec.CleanupCompleted || len(r.RecoveryPoints) != 1 || r.RecoveryPoints[0].FetchDurationMs == nil || r.Objectives.RPO.Status != spec.StatusPassed {
		t.Errorf("report = %+v", r)
	}
	l.clean()
	if b, err := l.engine.Store.ReadReport(r.RunID); err != nil || !strings.Contains(string(b), r.RunID) {
		t.Errorf("stored report: %v", err)
	}
}

func TestFailures(t *testing.T) {
	for name, tt := range map[string]struct {
		setup   func(*lab)
		exit    int
		outcome spec.Outcome
	}{
		"missing file": {func(l *lab) { l.files = l.files[1:] }, 1, spec.OutcomeFailed},
		"different content": {func(l *lab) {
			l.files = []fixture.File{l.files[0], {Name: "ready.txt", Content: "other"}}
		}, 1, spec.OutcomeFailed},
		"old backup":   {func(l *lab) { l.at = l.at.Add(-25 * time.Hour) }, 4, spec.OutcomeFailed},
		"unknown time": {func(l *lab) { l.edits = []string{"        metadata: fixtures/backup.metadata.json\n", ""} }, 6, spec.OutcomeInconclusive},
		"missing backup": {func(l *lab) {
			l.edits = []string{"path: fixtures/backup.tar.gz", "path: fixtures/none.tar.gz"}
		}, 3, spec.OutcomeError},
		"expands too far": {func(l *lab) {
			l.files = append(l.files, fixture.File{Name: "zeros", Content: strings.Repeat("0", 1<<20)})
			l.edits = []string{"maxBytes: 10485760", "maxBytes: 65536"}
		}, 3, spec.OutcomeError},
		"too many files": {func(l *lab) { l.edits = []string{"maxFiles: 100", "maxFiles: 2"} }, 3, spec.OutcomeError},
		"unsafe archive": {func(l *lab) { l.files = []fixture.File{{Name: "../../escape", Content: "x"}} }, 5, spec.OutcomeError},
		"several sources": {func(l *lab) {
			l.edits = []string{"  environment:", "    - id: more\n      adapter: filesystem\n      config: {path: fixtures/backup.tar.gz, metadata: fixtures/backup.metadata.json}\n  environment:"}
		}, 6, spec.OutcomeInconclusive},
	} {
		t.Run(name, func(t *testing.T) {
			l := newLab(t)
			tt.setup(l)
			r := l.must(tt.exit)
			if r.Outcome != tt.outcome || r.Cleanup.Status == spec.CleanupIncomplete {
				t.Errorf("outcome %s, cleanup %s", r.Outcome, r.Cleanup.Status)
			}
			if len(r.Checks) != 3 || len(r.Steps) != 1 {
				t.Errorf("steps and checks are missing: %+v", r)
			}
			l.clean()
		})
	}
}

func TestUnapprovedSourceStartsNoRun(t *testing.T) {
	l := newLab(t)
	l.edits = []string{"path: fixtures/backup.tar.gz", "path: secret/backup.tar.gz"}
	if _, err := l.run(); spec.CodeOf(err) != spec.CodePolicyDenied {
		t.Errorf("err = %v", err)
	}
	if ids, _ := l.engine.Store.List(); len(ids) != 0 {
		t.Errorf("runs = %v", ids)
	}
}

type fakeSource struct {
	adapters.Filesystem
	discover, fetch func()
	size            int64
}

func (s fakeSource) Discover(ctx context.Context, r sdk.DiscoverRequest) (sdk.Point, error) {
	if s.discover != nil {
		s.discover()
	}
	p, err := s.Filesystem.Discover(ctx, r)
	p.SizeBytes = max(p.SizeBytes, s.size)
	return p, err
}

func (s fakeSource) Fetch(ctx context.Context, r sdk.FetchRequest) error {
	if s.fetch != nil {
		s.fetch()
	}
	return s.Filesystem.Fetch(ctx, r)
}

func TestNothingIsCopiedToADiskThatIsTooSmall(t *testing.T) {
	l := newLab(t)
	copied := false
	l.wrap = replace("filesystem", fakeSource{size: 1 << 52, fetch: func() { copied = true }})
	want := spec.CodeLimitExceeded
	if runtime.GOOS == "darwin" { // only a warning
		want = spec.CodeSourceChanged
	}
	if r := l.must(3); r.Causes[0].Code != want || copied != (runtime.GOOS == "darwin") {
		t.Errorf("copied %v, causes %v", copied, r.Causes)
	}
	l.clean()
}

type fakeEnv struct {
	adapters.DataLocal
	before, after func(sdk.PrepareRequest)
	destroy       error
	destroyed     func()
}

func (e fakeEnv) Prepare(ctx context.Context, r sdk.PrepareRequest) (sdk.Workspace, error) {
	if e.before != nil {
		e.before(r)
	}
	w, err := e.DataLocal.Prepare(ctx, r)
	if e.after != nil {
		e.after(r)
	}
	return w, err
}

func (e fakeEnv) Destroy(ctx context.Context, id sdk.Identity) error {
	if e.destroy != nil {
		return e.destroy
	}
	if e.destroyed != nil {
		defer e.destroyed()
	}
	return e.DataLocal.Destroy(ctx, id)
}

type fakeStep struct {
	adapters.ArchiveExtract
	f func(context.Context) error
}

func (s fakeStep) Run(ctx context.Context, r sdk.StepRequest) error {
	if err := s.f(ctx); err != nil {
		return err
	}
	return s.ArchiveExtract.Run(ctx, r)
}

func replace(name string, with sdk.Adapter) func(sdk.Adapter) sdk.Adapter {
	return func(a sdk.Adapter) sdk.Adapter {
		if a.Describe().Name == name {
			return with
		}
		return a
	}
}

func (l *lab) env() adapters.DataLocal {
	return adapters.DataLocal{Dir: filepath.Join(l.state(), "workspaces")}
}

func TestCancelDuringRestore(t *testing.T) {
	l := newLab(t)
	ctx, cancel := context.WithCancel(context.Background())
	l.ctx = ctx
	l.wrap = replace("archive.extract", fakeStep{f: func(context.Context) error { cancel(); return nil }})
	r := l.must(130)
	if r.Cleanup.Status != spec.CleanupCompleted || r.Checks[0].Status != spec.StatusCancelled {
		t.Errorf("report = %+v", r)
	}
	l.clean()
}

func TestStepTimeout(t *testing.T) {
	l := newLab(t)
	l.edits = []string{"    - id: extract\n", "    - id: extract\n      timeout: 20ms\n"}
	l.wrap = replace("archive.extract", fakeStep{f: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }})
	r := l.must(3)
	if r.Steps[0].Code != spec.CodeTimeout {
		t.Errorf("step = %+v", r.Steps[0])
	}
	l.clean()
}

func TestRunTimeout(t *testing.T) {
	l := newLab(t)
	l.edits = []string{"maxDuration: 2m", "maxDuration: 300ms"}
	l.wrap = replace("filesystem", fakeSource{fetch: func() { time.Sleep(400 * time.Millisecond) }})
	r := l.must(3)
	if r.Causes[0].Code != spec.CodeTimeout {
		t.Errorf("causes = %v", r.Causes)
	}
	if ms := r.RecoveryPoints[0].FetchDurationMs; ms == nil || *ms < 400 {
		t.Errorf("points = %+v", r.RecoveryPoints)
	}
	l.clean()
}

func TestAdapterCrashAndRawErrorsStayInside(t *testing.T) {
	for name, f := range map[string]func(context.Context) error{
		"panic": func(context.Context) error { panic("secret /Users/someone") },
		"error": func(context.Context) error { return errors.New("secret /Users/someone") },
		"path":  func(context.Context) error { _, err := os.Open("/secret/Users/someone"); return err },
	} {
		l := newLab(t)
		l.wrap = replace("archive.extract", fakeStep{f: f})
		r := l.must(3)
		b, _ := l.engine.Store.ReadReport(r.RunID)
		events, _ := os.ReadFile(filepath.Join(l.state(), "runs", r.RunID, "events.ndjson"))
		if strings.Contains(string(b)+string(events), "secret") {
			t.Errorf("%s: the raw error was stored", name)
		}
		l.clean()
	}
}

func TestIncompleteCleanupIsNeverSuccess(t *testing.T) {
	l := newLab(t)
	l.wrap = replace("data.local", fakeEnv{DataLocal: l.env(), destroy: errors.New("busy")})
	r := l.must(3)
	if r.Cleanup.Status != spec.CleanupIncomplete || r.Checks[0].Status != spec.StatusPassed {
		t.Errorf("report = %+v", r)
	}
	l.wrap = nil
	e := l.open()
	left, err := e.Cleanup(context.Background(), r.RunID, true)
	if err != nil || left.Ownership != sdk.OwnershipProven || len(l.workspaces()) != 1 {
		t.Errorf("dry run: %+v, %v", left, err)
	}
	if _, err := e.Cleanup(context.Background(), r.RunID, false); err != nil {
		t.Error(err)
	}
	l.clean()
	if left, err := e.Cleanup(context.Background(), r.RunID, false); err != nil || left.Resource != "" {
		t.Errorf("second cleanup: %+v, %v", left, err)
	}
}

const crashEnv, crashDir = "THAWTEST_TEST_CRASH", "THAWTEST_TEST_DIR"

func crash() { os.Exit(77) }

// TestCrashHelper is the process that TestCrashes kills at a chosen moment.
func TestCrashHelper(t *testing.T) {
	where := os.Getenv(crashEnv)
	if where == "" {
		t.Skip("only runs as a subprocess")
	}
	l := newLab(t)
	l.dir = os.Getenv(crashDir)
	env := fakeEnv{DataLocal: l.env()}
	src := fakeSource{}
	step := fakeStep{f: func(context.Context) error { return nil }}
	switch where {
	case "after acceptance":
		src.discover = crash
	case "after intent":
		env.before = func(sdk.PrepareRequest) { crash() }
	case "after folder":
		env.before = func(r sdk.PrepareRequest) { os.Mkdir(filepath.Join(env.Dir, r.RunID), 0o700); crash() }
	case "after create":
		env.after = func(sdk.PrepareRequest) { crash() }
	case "during copy":
		src.fetch = crash
	case "during restore":
		step.f = func(context.Context) error { crash(); return nil }
	}
	l.wrap = func(a sdk.Adapter) sdk.Adapter {
		return replace("filesystem", src)(replace("data.local", env)(replace("archive.extract", step)(a)))
	}
	l.run()
	t.Fatal("the run did not crash")
}

func TestCrashes(t *testing.T) {
	for where, leaves := range map[string]bool{
		"after acceptance": false, "after intent": false, "after folder": true, "after create": true, "during copy": true, "during restore": true,
	} {
		t.Run(where, func(t *testing.T) {
			t.Parallel()
			l := newLab(t)
			cmd := exec.Command(os.Args[0], "-test.run=^TestCrashHelper$")
			cmd.Env = append(os.Environ(), crashEnv+"="+where, crashDir+"="+l.dir)
			var exit *exec.ExitError
			if out, err := cmd.CombinedOutput(); !errors.As(err, &exit) || exit.ExitCode() != 77 {
				t.Fatalf("helper: %v\n%s", err, out)
			}
			e := l.open()
			ids, err := e.Store.List()
			if err != nil || len(ids) != 1 {
				t.Fatalf("runs = %v, %v", ids, err)
			}
			unrelated := filepath.Join(l.state(), "workspaces", "unrelated")
			if err := os.MkdirAll(filepath.Join(unrelated, "files"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := e.Reconcile(l.ctx); err != nil {
				t.Fatal(err)
			}
			st, err := e.Store.Load(ids[0])
			if err != nil || st.Report == nil {
				t.Fatalf("no report: %v", err)
			}
			wantCleanup := spec.CleanupIncomplete
			if !leaves {
				wantCleanup = spec.CleanupCompleted
			}
			if where == "after acceptance" {
				wantCleanup = spec.CleanupNotNeeded
			}
			if st.Report.Safety.Status != spec.SafetyUnknown {
				t.Errorf("safety = %s after an interruption", st.Report.Safety.Status)
			}
			if st.Report.ExitCode != 3 || st.Report.Cleanup.Status != wantCleanup {
				t.Errorf("exit %d, cleanup %s, want %s", st.Report.ExitCode, st.Report.Cleanup.Status, wantCleanup)
			}
			if st.Leftovers() != leaves {
				t.Errorf("leftovers = %v, want %v", st.Leftovers(), leaves)
			}
			if got := slices.Contains(l.workspaces(), ids[0]); got != leaves {
				t.Errorf("workspace present = %v, want %v: looking must not delete", got, leaves)
			}
			if _, err := e.Cleanup(l.ctx, ids[0], false); err != nil {
				t.Error(err)
			}
			if w := l.workspaces(); !slices.Equal(w, []string{"unrelated"}) {
				t.Errorf("after cleanup: %v", w)
			}
		})
	}
}

func TestCleanupRefusesForeignAndActiveWorkspaces(t *testing.T) {
	l := newLab(t)
	l.wrap = replace("data.local", fakeEnv{DataLocal: l.env(), destroy: errors.New("busy")})
	r := l.must(3)
	l.wrap = nil
	marker := filepath.Join(l.state(), "workspaces", r.RunID, "owner")
	if err := os.WriteFile(marker, []byte("someone else"), 0o600); err != nil {
		t.Fatal(err)
	}
	e := l.open()
	if _, err := e.Cleanup(l.ctx, r.RunID, false); spec.CodeOf(err) != spec.CodeCleanupIncomplete || len(l.workspaces()) != 1 {
		t.Errorf("foreign workspace: %v, %v", err, l.workspaces())
	}
	j, _, err := e.Store.Resume(r.RunID, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	if _, err := l.open().Cleanup(l.ctx, r.RunID, false); !errors.Is(err, journal.ErrActive) {
		t.Errorf("active run: %v", err)
	}
}

func TestSafetyViolationOutranksCancellationAndTimeout(t *testing.T) {
	unsafe := spec.NewError(spec.CodeUnsafePath, "unsafe")
	for name, tt := range map[string]func(*lab){
		"cancelled": func(l *lab) {
			ctx, cancel := context.WithCancel(context.Background())
			l.ctx = ctx
			l.wrap = replace("archive.extract", fakeStep{f: func(context.Context) error { cancel(); return unsafe }})
		},
		"timed out": func(l *lab) {
			l.edits = []string{"    - id: extract\n", "    - id: extract\n      timeout: 20ms\n"}
			l.wrap = replace("archive.extract", fakeStep{f: func(ctx context.Context) error { <-ctx.Done(); return unsafe }})
		},
	} {
		l := newLab(t)
		tt(l)
		if r := l.must(5); r.Steps[0].Code != spec.CodeUnsafePath {
			t.Errorf("%s: step = %+v", name, r.Steps[0])
		}
		l.clean()
	}
}

// A journal that is lost after something else already stopped the run must
// still be reported.
func TestLostJournalIsNeverHiddenByAnEarlierFailure(t *testing.T) {
	l := newLab(t)
	unwritable := 0
	l.now = func() time.Time {
		if unwritable > 0 {
			unwritable--
			return time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
		}
		return time.Now()
	}
	env := l.env()
	l.wrap = func(a sdk.Adapter) sdk.Adapter {
		a = replace("data.local", fakeEnv{DataLocal: env, destroyed: func() { unwritable = 2 }})(a)
		return replace("archive.extract", fakeStep{f: func(context.Context) error { return spec.NewError(spec.CodeAssertionFailed, "no") }})(a)
	}
	r := l.must(3)
	if r.Causes[0].Code != spec.CodeJournalError {
		t.Errorf("causes = %v", r.Causes)
	}
	l.clean()
}

func TestRecoveryPoint(t *testing.T) {
	made := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	for name, tt := range map[string]struct {
		point string
		exit  int
		code  spec.Code
	}{
		"backup is older":        {"{age: 90m}", 0, ""},
		"unquoted time":          {"{time: " + made.Add(time.Minute).Format(time.RFC3339) + "}", 0, ""},
		"exactly the backup":     {"{time: \"" + made.Format(time.RFC3339) + "\"}", 0, ""},
		"backup is newer":        {"{age: 3h}", 3, spec.CodeSourceUnavailable},
		"backup is far too old":  {"{time: \"" + made.Add(90*time.Minute).Format(time.RFC3339) + "\"}", 4, spec.CodeObjectiveMissed},
		"recovery point to come": {"{time: \"2999-01-01T00:00:00Z\"}", 0, spec.CodeConfigInvalid},
	} {
		l := newLab(t)
		l.at = made
		l.edits = []string{"  objectives:\n", "  recoveryPoint: " + tt.point + "\n  objectives:\n", "rpo: 24h", "rpo: 1h"}
		if tt.code == spec.CodeConfigInvalid {
			if _, err := l.run(); spec.CodeOf(err) != tt.code || len(l.workspaces()) != 0 {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		r := l.must(tt.exit)
		if r.RecoveryTarget == nil || tt.code != "" && r.Causes[0].Code != tt.code {
			t.Errorf("%s: target %v, causes %v", name, r.RecoveryTarget, r.Causes)
		}
		l.clean()
	}
}
