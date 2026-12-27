// SPDX-License-Identifier: Apache-2.0

package journal

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/edgar4/thawtest/pkg/spec"
)

func open(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func start(t *testing.T, s *Store) *Run {
	t.Helper()
	r, err := s.Create(&Lock{RunID: NewRunID(), Plan: &spec.RecoveryPlan{Spec: spec.PlanSpec{Policies: spec.Policies{MaxDuration: 1000}}}}, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (s *Store) path(id, name string) string { return filepath.Join(s.dir, "runs", id, name) }

func TestOnlyOneWriter(t *testing.T) {
	s := open(t)
	r := start(t, s)
	other, err := Open(s.dir)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if _, _, err := other.Resume(r.id, time.Now); !errors.Is(err, ErrActive) {
		t.Errorf("second writer: err = %v", err)
	}
	r.Close()
	again, st, err := other.Resume(r.id, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if len(st.Events) != 1 {
		t.Errorf("events = %v", st.Events)
	}
}

func TestCutOffLastRecordIsDropped(t *testing.T) {
	s := open(t)
	r := start(t, s)
	res := &Resource{ID: "workspace", Adapter: "data.local", Token: "t"}
	if err := r.Append(Event{Type: EventIntent, Resource: res}); err != nil {
		t.Fatal(err)
	}
	r.Close()
	path := s.path(r.id, eventFile)
	b, _ := os.ReadFile(path)
	if err := os.WriteFile(path, append(b, `{"seq":3,"ty`...), 0o600); err != nil {
		t.Fatal(err)
	}
	r, st, err := s.Resume(r.id, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Resource(); got == nil || *got != *res {
		t.Errorf("resource = %v", got)
	}
	if err := r.Append(Event{Type: EventDestroyed, Resource: res}); err != nil {
		t.Fatal(err)
	}
	r.Close()
	if st, err = s.Load(r.id); err != nil || len(st.Events) != 3 || st.Resource() != nil {
		t.Errorf("after resume: %+v, %v", st, err)
	}
}

func TestEarlierDamageIsRefused(t *testing.T) {
	for name, damage := range map[string]func(string) string{
		"broken line":  func(s string) string { return "x" + s },
		"missing line": func(s string) string { _, rest, _ := strings.Cut(s, "\n"); return rest },
		"repeated":     func(s string) string { first, _, _ := strings.Cut(s, "\n"); return first + "\n" + s },
		"last line":    func(s string) string { return strings.TrimSuffix(s, "}\n") + "\n" },
	} {
		s := open(t)
		r := start(t, s)
		if err := r.Append(Event{Type: EventCleanup}); err != nil {
			t.Fatal(err)
		}
		r.Close()
		path := s.path(r.id, eventFile)
		b, _ := os.ReadFile(path)
		if err := os.WriteFile(path, []byte(damage(string(b))), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.Resume(r.id, time.Now); spec.CodeOf(err) != spec.CodeJournalError {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestReportIsWrittenOnce(t *testing.T) {
	s := open(t)
	r := start(t, s)
	defer r.Close()
	if _, err := s.ReadReport(r.id); spec.CodeOf(err) != spec.CodeEvidenceUnknown {
		t.Errorf("err = %v", err)
	}
	released, err := os.ReadFile("../../schemas/testdata/released/report.1alpha1.json")
	if err != nil {
		t.Fatal(err)
	}
	b := bytes.Replace(released, []byte("example-run-0042"), []byte(r.id), 1)
	if err := r.WriteReport(b, []byte("<testsuite/>")); err != nil {
		t.Fatal(err)
	}
	if err := r.WriteReport([]byte(`{}`), nil); err == nil {
		t.Error("a second report was accepted")
	}
	if _, err := s.ReadReport(r.id); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(s.path(r.id, reportFile+".tmp")); !os.IsNotExist(err) {
		t.Errorf("temporary file left behind: %v", err)
	}
	if err := os.WriteFile(s.path(r.id, reportFile), []byte(`{"runId":"`+r.id+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReadReport(r.id); spec.CodeOf(err) != spec.CodeJournalError {
		t.Errorf("a report without content: %v", err)
	}
	r.Close()
	again, st, err := s.Resume(r.id, time.Now)
	if err != nil || !st.Damaged || st.Report != nil {
		t.Fatalf("cleanup needs the journal: %+v, %v", st, err)
	}
	again.Close()
}

func TestAppendStopsAfterFailure(t *testing.T) {
	r := start(t, open(t))
	r.events.Close()
	for range 2 {
		if err := r.Append(Event{Type: EventCleanup}); spec.CodeOf(err) != spec.CodeJournalError {
			t.Errorf("err = %v", err)
		}
	}
	r.Close()
}

func TestRunIDsCannotEscape(t *testing.T) {
	s := open(t)
	for _, id := range []string{"", "..", "../x", "run-../../x", "run-" + strings.Repeat("A", 26)} {
		if _, err := s.Load(id); !errors.Is(err, ErrNoRun) {
			t.Errorf("%q: err = %v", id, err)
		}
	}
	if !runID.MatchString(NewRunID()) {
		t.Error("generated IDs do not match the accepted form")
	}
}

func TestSharedStateFolderIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("internal/private tests this for Windows")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil {
		t.Error("a folder readable by others was accepted")
	}
}

func FuzzParseEvents(f *testing.F) {
	f.Add([]byte("{\"seq\":1,\"type\":\"accepted\"}\n{\"se"))
	f.Fuzz(func(t *testing.T, b []byte) {
		if _, size, err := parseEvents(b); err == nil && size > int64(len(b)) {
			t.Error("size is larger than the input")
		}
	})
}
