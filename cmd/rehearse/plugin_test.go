// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/edgar4/rehearse/internal/fixture"
	"github.com/edgar4/rehearse/pkg/spec"
)

const textCheck = `    - id: text
      adapter: example.text-contains
      config: {path: recovered/ready.txt, text: TEXT}
`

func TestPluginsInARun(t *testing.T) {
	if _, err := os.Stat("/usr/bin/python3"); err != nil || runtime.GOOS == "windows" {
		t.Skip("the example needs /usr/bin/python3")
	}
	manifest, err := filepath.Abs("../../examples/plugins/text-contains/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	s := setup(t, fixture.Default, time.Now(), "  checks:\n", "  checks:\n"+strings.Replace(textCheck, "TEXT", "fixture ready", 1),
		"adapter: data.local", "adapter: example.private-folder")
	if r := s.exec("validate", "--state-dir", "state"); r.exit != 2 || !strings.Contains(r.stderr, "not installed") {
		t.Errorf("before the installation: %+v", r)
	}
	if r := s.exec("plugin", "install", manifest, "--state-dir", "state"); r.exit != 5 || !strings.Contains(r.stdout, "Nothing was installed") {
		t.Errorf("without approval: %+v", r)
	}
	for _, m := range []string{manifest, folderPlugin(t)} {
		if r := s.exec("plugin", "install", m, "--approve", "--state-dir", "state"); r.exit != 0 {
			t.Fatalf("installation: %+v", r)
		}
	}
	r, rep := s.run()
	if r.exit != 0 || checkByID(rep, "text").Status != spec.StatusPassed || rep.Cleanup.Status != spec.CleanupCompleted {
		t.Errorf("exit %d\n%s\n%s", r.exit, r.stdout, r.stderr)
	}
	if left, _ := filepath.Glob(filepath.Join(s.dir, "state", "plugin-data", "*", "*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}

	text, _ := os.ReadFile(filepath.Join(s.dir, "rehearse.yaml"))
	s.write("rehearse.yaml", bytes.Replace(text, []byte("fixture ready"), []byte("something else"), 1))
	if r, rep := s.run(); r.exit != 1 || checkByID(rep, "text").Code != spec.CodeAssertionFailed {
		t.Errorf("exit %d\n%s\n%s", r.exit, r.stdout, r.stderr)
	}

	program := filepath.Join(s.dir, "state", "plugins", "example.text-contains", "plugin")
	os.Remove(program)
	if err := os.WriteFile(program, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.run(); r.exit != 5 || !strings.Contains(r.stderr, "not the approved one") {
		t.Errorf("changed program: %+v", r)
	}
	if r := s.exec("plugin", "remove", "example.text-contains", "--state-dir", "state"); r.exit != 0 {
		t.Errorf("remove: %+v", r)
	}
	if r := s.exec("adapters", "list", "--state-dir", "state"); strings.Contains(r.stdout, "text-contains") || !strings.Contains(r.stdout, "example.private-folder") {
		t.Errorf("adapters: %+v", r)
	}
}

func TestEnvironmentPluginInARun(t *testing.T) {
	s := setup(t, fixture.Default, time.Now(), "adapter: data.local", "adapter: example.private-folder")
	if r := s.exec("plugin", "install", folderPlugin(t), "--approve", "--state-dir", "state"); r.exit != 0 {
		t.Fatalf("installation: %+v", r)
	}
	if r, rep := s.run(); r.exit != 0 || rep.Cleanup.Status != spec.CleanupCompleted {
		t.Errorf("exit %d\n%s\n%s", r.exit, r.stdout, r.stderr)
	}
	if left, _ := filepath.Glob(filepath.Join(s.dir, "state", "plugin-data", "*", "*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	programs, _ := filepath.Glob(filepath.Join(s.dir, "state", "plugins", "example.private-folder", "plugin*"))
	if len(programs) != 1 {
		t.Fatalf("programs = %v", programs)
	}
	os.Remove(programs[0])
	if err := os.WriteFile(programs[0], []byte("changed"), 0o700); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.run(); r.exit != 5 || !strings.Contains(r.stderr, "not the approved one") {
		t.Errorf("changed program: %+v", r)
	}
}

func folderPlugin(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	program := filepath.Join(dir, "private-folder")
	if out, err := exec.Command("go", "build", "-o", program, "../../examples/plugins/private-folder").CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	b, err := os.ReadFile(program)
	if err != nil {
		t.Fatal(err)
	}
	text, err := os.ReadFile("../../examples/plugins/private-folder/manifest.template.json")
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(b)
	path := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(path, []byte(strings.Replace(string(text), strings.Repeat("0", 64), hex.EncodeToString(sum[:]), 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
