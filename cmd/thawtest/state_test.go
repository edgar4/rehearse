// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The state folder in testdata was written by the first format. Never update
// it: a new format needs its own folder, and must still read this one.
func TestEarlierStateIsReadable(t *testing.T) {
	s := site{t, t.TempDir()}
	state := filepath.Join(s.dir, "state")
	if err := os.CopyFS(state, os.DirFS("testdata/state-1")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(state, 0o700); err != nil {
		t.Fatal(err)
	}
	const passed, interrupted = "run-yft47chchvudxxop62i3scchig", "run-hs2x2qkjgcmoexd64m6naiueg7"
	h := s.exec("history", "--state-dir", "state")
	if h.exit != 0 || strings.Count(h.stdout, "\n") != 3 || !strings.Contains(h.stdout, "passed") || !strings.Contains(h.stdout, "error") {
		t.Errorf("history: %+v", h)
	}
	before, err := os.ReadFile(filepath.Join("testdata", "state-1", "runs", passed, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	if r := s.exec("report", passed, "--state-dir", "state"); r.exit != 0 || r.stdout != string(before) {
		t.Errorf("report: %+v", r)
	}
	if r := s.exec("report", interrupted, "--state-dir", "state", "--format", "junit"); r.exit != 0 || !strings.Contains(r.stdout, "<testsuite") {
		t.Errorf("interrupted run: %+v", r)
	}
	if r := s.exec("cleanup", interrupted, "--state-dir", "state"); r.exit != 0 {
		t.Errorf("cleanup: %+v", r)
	}
	if r := s.exec("plans", "list", "--state-dir", "state"); r.exit != 0 || !strings.Contains(r.stdout, "30 3 * * * UTC") {
		t.Errorf("plans: %+v", r)
	}

	if err := os.WriteFile(filepath.Join(state, "format"), []byte("2\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if r := s.exec("history", "--state-dir", "state"); r.exit != 2 || !strings.Contains(r.stderr, "another version") {
		t.Errorf("newer state: %+v", r)
	}
}
