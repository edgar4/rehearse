// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/edgar4/thawtest/internal/fixture"
)

// at answers like a person at a terminal in the folder of the site.
func (s site) at(answers string, args ...string) result {
	s.t.Helper()
	s.t.(*testing.T).Chdir(s.dir)
	var out, errs bytes.Buffer
	exit := run(args, bufio.NewReader(strings.NewReader(answers)), &out, &errs)
	return result{exit, out.String(), errs.String()}
}

func TestApprovalAtTheTerminal(t *testing.T) {
	s := setup(t, fixture.Default, time.Now())
	for _, answer := range []string{"", "\n", "n\n", "maybe\n"} {
		if r := s.at(answer, "run", "--state-dir", "state"); r.exit != 5 || !strings.Contains(r.stderr, "read backups in  ") || r.stdout != "" {
			t.Errorf("%q: %+v", answer, r)
		}
	}
	r := s.at("Yes\n", "run", "--state-dir", "state")
	if r.exit != 0 {
		t.Fatalf("%+v", r)
	}
	_, again, _ := strings.Cut(r.stderr, "  thawtest ")
	again, _, _ = strings.Cut(again, "\n")
	if r := s.exec(append(strings.Fields(strings.NewReplacer(`"`, "", "'", "").Replace(again)), "--state-dir", "state")...); r.exit != 0 {
		t.Errorf("%q: %+v", again, r)
	}
	if r := s.at("", "run", "--allow-source-root", "fixtures", "--state-dir", "state"); r.exit != 0 || strings.Contains(r.stderr, "Approve") {
		t.Errorf("asked again: %+v", r)
	}
	if r := s.at("y\n", "plans", "add", "--state-dir", "state"); r.exit != 0 {
		t.Errorf("%+v", r)
	}
	if r := s.exec("plans", "run", "filesystem-demo", "--state-dir", "state"); r.exit != 0 {
		t.Errorf("the approval was not stored: %+v", r)
	}
}

func TestApprovalShowsWhereALinkLeads(t *testing.T) {
	s := setup(t, fixture.Default, time.Now(), "path: fixtures/", "path: shared/")
	target, err := filepath.EvalSymlinks(filepath.Join(s.dir, "fixtures"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(s.dir, "shared")); err != nil {
		t.Skip(err)
	}
	if r := s.at("n\n", "run", "--state-dir", "state"); r.exit != 5 || !strings.Contains(r.stderr, "a link to      "+shellWord(target)+"\n") {
		t.Errorf("%+v", r)
	}
}

func TestApprovalOfServersAndCredentials(t *testing.T) {
	s := setup(t, fixture.Default, time.Now())
	plan := string(read(t, filepath.Join(s.dir, "thawtest.yaml")))
	i, j := strings.Index(plan, "      adapter: filesystem\n"), strings.Index(plan, "  environment:")
	s.write("thawtest.yaml", []byte(plan[:i]+`      adapter: s3
      config: {endpoint: "http://127.0.0.1:1", region: r, bucket: bucket, key: k, credential: reader}
`+plan[j:]))
	if r := s.at("y\n", "run", "--state-dir", "state"); r.exit != 5 || !strings.Contains(r.stderr, "--credential 'reader=FILE'") && !strings.Contains(r.stderr, "--credential reader=FILE") || strings.Contains(r.stderr, "Approve") {
		t.Errorf("%+v", r)
	}
	if r := s.at("n\n", "run", "--state-dir", "state", "--credential", "reader=key.json"); r.exit != 5 || !strings.Contains(r.stderr, "read backups at  http://127.0.0.1:1\n") {
		t.Errorf("%+v", r)
	}
}

func TestTheNullDeviceIsNoTerminal(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if terminal(f) {
		t.Error("nobody can answer there")
	}
}

func TestApprovalOfImages(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script")
	}
	s := setupPlan(t, "../../examples/application.yaml", "application", fixture.Application, time.Now())
	script := `#!/bin/sh
case "$1 $2" in
"context inspect") echo unix:///var/run/docker.sock ;;
"info --format") echo 'id|29.0.0|linux' ;;
"image inspect") case "$3" in python*) echo '[]' ;; *) echo 'No such image' >&2; exit 1 ;; esac ;;
"pull "*) echo "$2" >> pulled; echo 'no matching manifest for linux/x' >&2; exit 1 ;;
esac`
	if err := os.WriteFile(filepath.Join(s.dir, "docker"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", s.dir+":/usr/bin:/bin")
	r := s.at("n\n", "run", "--state-dir", "state")
	if r.exit != 5 || strings.Count(r.stderr, "download, start  ") != 2 || !strings.Contains(r.stderr, "start            python@") || !strings.Contains(r.stderr, "set aside") {
		t.Errorf("%+v", r)
	}
	if _, err := os.Stat(filepath.Join(s.dir, "pulled")); err == nil {
		t.Error("an image was downloaded without approval")
	}
	if r := s.exec("run", "--state-dir", "state"); r.exit != 5 || strings.Contains(r.stderr, "Approve") {
		t.Errorf("without a terminal: %+v", r)
	}
	r = s.at("y\n", "run", "--state-dir", "state")
	if r.exit == 0 || !strings.Contains(r.stderr, "does not exist for the processor") || strings.Count(string(read(t, filepath.Join(s.dir, "pulled"))), "@sha256:") != 1 {
		t.Errorf("%+v", r)
	}
}

func TestDownloadAfterApproval(t *testing.T) {
	if os.Getenv("THAWTEST_TEST_DOWNLOAD") != "1" {
		t.Skip("set THAWTEST_TEST_DOWNLOAD=1 where the images of the example may be downloaded")
	}
	s := setupPlan(t, "../../examples/application.yaml", "application", fixture.Application, time.Now())
	r := s.at("y\n", "run", "--state-dir", "state")
	if r.exit != 0 || strings.Count(r.stderr, "download, start  ") != 3 {
		t.Errorf("%+v", r)
	}
	if r := s.at("y\n", "run", "--state-dir", "state"); r.exit != 0 || strings.Contains(r.stderr, "download, start") {
		t.Errorf("the images were not kept: %+v", r)
	}
}

func TestShellWord(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("other quotes")
	}
	for in, want := range map[string]string{
		"/backups/db":     "/backups/db",
		"/back ups":       "'/back ups'",
		`/repo/\.\.`:      `'/repo/\.\.'`,
		"/$(id)'`id`":     `'/$(id)'\''` + "`id`'",
		"/a\x1b[2J\nnext": "'/a?[2J?next'",
	} {
		if got := shellWord(in); got != want {
			t.Errorf("%q: %s", in, got)
		}
	}
}
