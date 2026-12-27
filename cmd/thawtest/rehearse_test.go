// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/edgar4/thawtest/internal/fixture"
	"github.com/edgar4/thawtest/pkg/spec"
	"github.com/edgar4/thawtest/schemas"
)

// fakeSSH puts a stand-in for ssh first in the search path.
func fakeSSH(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	name := "ssh"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", filepath.Join(dir, name), "./testdata/ssh").CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// machine is a folder with a registered plan and a state of its own.
func machine(t *testing.T, name string, at time.Time, edits ...string) site {
	t.Helper()
	s := setup(t, fixture.Default, at, append([]string{"name: filesystem-demo", "name: " + name}, edits...)...)
	if r := s.exec("plans", "add", "--allow-source-root", "fixtures", "--state-dir", "state"); r.exit != 0 {
		t.Fatalf("%+v", r)
	}
	return s
}

func (s site) address(host string) string {
	return "ssh://" + host + "/" + strings.TrimPrefix(filepath.ToSlash(filepath.Join(s.dir, "state")), "/")
}

func (s site) rehearse(text string, flags ...string) (result, spec.RehearsalReport) {
	s.t.Helper()
	s.write("rehearsal.yaml", []byte("apiVersion: thawtest/v1alpha2\nkind: RecoveryRehearsal\nmetadata: {name: shop}\nspec:\n"+text))
	r := s.exec(append([]string{"rehearse", "--state-dir", "state", "--format", "json", "--remote-program", filepath.ToSlash(binary)}, flags...)...)
	var rep spec.RehearsalReport
	if r.stdout != "" {
		if err := schemas.Validate(schemas.RehearsalReport, []byte(r.stdout)); err != nil {
			s.t.Errorf("the report breaks its schema: %v", err)
		}
		if err := json.Unmarshal([]byte(r.stdout), &rep); err != nil {
			s.t.Fatal(err)
		}
		stored := s.exec("report", rep.RehearsalID, "--state-dir", "state")
		if stored.exit != 0 || strings.TrimSpace(stored.stdout) != strings.TrimSpace(r.stdout) {
			s.t.Error("the stored report differs from the printed one")
		}
	}
	return r, rep
}

func memberByID(rep spec.RehearsalReport, id string) spec.MemberResult {
	i := slices.IndexFunc(rep.Members, func(m spec.MemberResult) bool { return m.ID == id })
	if i < 0 {
		return spec.MemberResult{}
	}
	return rep.Members[i]
}

const twoMembers = `
  members:
    - {id: web, machine: b, plan: shop-web, dependsOn: [db]}
    - {id: db, machine: a, plan: shop-db}
`

func TestRehearsalOnSeveralMachines(t *testing.T) {
	fakeSSH(t)
	now := time.Now().UTC().Truncate(time.Second)
	a, b := machine(t, "shop-db", now.Add(-2*time.Hour)), machine(t, "shop-web", now.Add(-125*time.Minute))
	here := site{t, t.TempDir()}
	flags := []string{"--machine", "a=" + a.address("a"), "--machine", "b=" + b.address("b")}
	r, rep := here.rehearse(twoMembers+"  recoveryPoint: {age: 1h}\n  objectives: {rto: 10m, rpo: 90m, skew: 10m}\n  policies: {maxDuration: 5m}\n", flags...)
	if r.exit != 0 || rep.Outcome != spec.OutcomePassed {
		t.Fatalf("exit %d\n%s\n%s", r.exit, r.stdout, r.stderr)
	}
	db, web := memberByID(rep, "db"), memberByID(rep, "web")
	if db.Report.PlanName != "shop-db" || web.Report.RunID != web.RunID || *web.StartedAfterMs < *db.VerifiedAfterMs || *rep.RecoveryDurationMs != *web.VerifiedAfterMs {
		t.Errorf("%+v\n%+v", db, web)
	}
	if o := rep.Objectives; *o.Skew.ObservedMs != 5*60_000 || *o.RPO.ObservedMs < 64*60_000 || *o.RPO.ObservedMs > 66*60_000 || !db.Report.RecoveryTarget.Equal(*rep.RecoveryTarget) {
		t.Errorf("objectives %+v, target %v", o, rep.RecoveryTarget)
	}
	if !strings.Contains(r.stderr, "db | run "+db.RunID) {
		t.Error(r.stderr)
	}
	if own := a.exec("report", db.RunID, "--state-dir", "state"); own.exit != 0 {
		t.Errorf("the machine has no report of its own: %+v", own)
	}
	if j := here.exec("report", rep.RehearsalID, "--state-dir", "state", "--format", "junit"); j.exit != 0 || !strings.Contains(j.stdout, `classname="thawtest.shop.member" name="web"`) {
		t.Errorf("%+v", j)
	}
	if h := here.exec("history", "--rehearsals", "--state-dir", "state"); !strings.Contains(h.stdout, rep.RehearsalID) || !strings.Contains(h.stdout, "passed") {
		t.Errorf("%+v", h)
	}
	stored := filepath.Join(here.dir, "state", "rehearsals", rep.RehearsalID+".json")
	content := read(t, stored)
	for _, change := range [][2]string{{`"planName": "shop-db"`, `"planName": "other"`}, {`"runId": "` + db.RunID, `"runId": "run-` + strings.Repeat("a", 26)}, {`"recoveryTarget": "2`, `"recoveryTarget": "1`}} {
		here.write("state/rehearsals/"+rep.RehearsalID+".json", bytes.Replace(content, []byte(change[0]), []byte(change[1]), 1))
		if r := here.exec("report", rep.RehearsalID, "--state-dir", "state"); r.exit == 0 {
			t.Errorf("%s: the report of another run was accepted", change[0])
		}
	}
	here.write("state/rehearsals/"+rep.RehearsalID+".json", content)
	if p := here.exec("prune", "--older-than-days", "1", "--state-dir", "state"); p.exit != 0 || strings.Contains(p.stdout, rep.RehearsalID) {
		t.Errorf("%+v", p)
	}

	r, rep = here.rehearse(twoMembers+"  objectives: {skew: 1m, rto: 1ms}\n  policies: {maxDuration: 5m}\n", flags...)
	if r.exit != 4 || rep.Objectives.Skew.Status != spec.StatusFailed || rep.Objectives.RTO.Status != spec.StatusFailed || rep.Outcome != spec.OutcomeFailed {
		t.Errorf("exit %d, %+v", r.exit, rep.Objectives)
	}
	if r, rep = here.rehearse(twoMembers+"  policies: {maxDuration: 5m}\n", append(flags, "--target-time", now.Add(-122*time.Minute).Format(time.RFC3339))...); r.exit != 3 || memberByID(rep, "db").Code != spec.CodeSourceUnavailable || memberByID(rep, "web").Status != spec.StatusSkipped {
		t.Errorf("exit %d, %+v", r.exit, rep.Members)
	}
	example, err := filepath.Abs("../../examples/rehearsal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if r := here.exec("rehearse", "--dry-run", "-f", example, "--machine", "db-host=local", "--machine", "web-host=local"); r.exit != 0 {
		t.Errorf("the example: %+v", r)
	}
	if r := here.exec("rehearse", "--dry-run", "--target-time", "2999-01-01T00:00:00Z", "--machine", "a=local", "--machine", "b=local"); r.exit != 2 {
		t.Errorf("a recovery point in the future: %+v", r)
	}
	if r := here.exec("rehearse", "--dry-run", "--machine", "a=local", "--machine", "b=local"); r.exit != 0 || strings.Index(r.stdout, "db: ") > strings.Index(r.stdout, "web: ") {
		t.Errorf("%+v", r)
	}
	if r := here.exec("rehearse", "--machine", "a=local", "--state-dir", "state"); r.exit != 2 || !strings.Contains(r.stderr, `"b"`) {
		t.Errorf("a machine without an address: %+v", r)
	}
	local, rep := a.rehearse("  members: [{id: db, machine: here, plan: shop-db}]\n  policies: {maxDuration: 5m}\n", "--machine", "here=local")
	if local.exit != 0 || !strings.Contains(a.exec("history", "--state-dir", "state").stdout, rep.Members[0].RunID) {
		t.Errorf("this machine: %+v", local)
	}
}

func TestRehearsalNeverPassesWithoutProof(t *testing.T) {
	fakeSSH(t)
	good := machine(t, "good", time.Now())
	slow := machine(t, "slow", time.Now(), "maxBytes: 10485760", "maxBytes: 109951162777600", "        metadata: fixtures/backup.metadata.json\n", "")
	if err := sparse(filepath.Join(slow.dir, "fixtures", "backup.tar.gz"), 64<<30); err != nil {
		t.Fatal("no sparse files here:", err)
	}
	changed := machine(t, "changed", time.Now())
	changed.write("thawtest.yaml", append(read(t, filepath.Join(changed.dir, "thawtest.yaml")), "# a comment\n"...))
	broken := machine(t, "broken", time.Now(), "path: recovered/ready.txt\n        type", "path: recovered/none.txt\n        type")
	for name, tt := range map[string]struct {
		address, plan, more string
		exit                int
		code                spec.Code
		ran                 bool
	}{
		"check failed":        {broken.address("x"), "broken", "", 1, spec.CodeAssertionFailed, true},
		"only a comment":      {changed.address("x"), "changed", "", 0, spec.CodeOK, true},
		"plan is not there":   {good.address("x"), "other", "", 3, spec.CodeReferenceInvalid, false},
		"other digest":        {good.address("x"), "good", ", sha256: " + strings.Repeat("a", 64), 5, spec.CodePolicyDenied, false},
		"unreachable":         {good.address("unreachable"), "good", "", 3, spec.CodeMachineUnavailable, false},
		"older version there": {good.address("old"), "good", "", 3, spec.CodeMachineUnavailable, false},
		"no real report":      {good.address("liar"), "good", "", 3, spec.CodeAdapterError, true},
		"newer version there": {good.address("future"), "good", "", 3, spec.CodeVersionUnsupported, false},
		"endless answer":      {good.address("endless"), "good", "", 3, spec.CodeLimitExceeded, false},
		"connection breaks":   {slow.address("breaks"), "slow", "", 3, spec.CodeMachineUnavailable, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			here := site{t, t.TempDir()}
			r, rep := here.rehearse(`
  members:
    - {id: x, machine: x, plan: `+tt.plan+tt.more+`}
    - {id: after, machine: local, plan: good, dependsOn: [x]}
    - {id: other, machine: local, plan: good}
  policies: {maxDuration: 5m}
`, "--machine", "x="+tt.address, "--machine", "local=local:"+filepath.Join(good.dir, "state"))
			x, after := memberByID(rep, "x"), memberByID(rep, "after")
			if r.exit != tt.exit || x.Code != tt.code || (x.RunID != "") != tt.ran || memberByID(rep, "other").Status != spec.StatusPassed || (after.Status == spec.StatusSkipped) != (tt.exit != 0) {
				t.Errorf("exit %d\n%s\n%s", r.exit, r.stdout, r.stderr)
			}
			if strings.Contains(r.stderr, "\x1b") {
				t.Error("control characters of another machine reach the terminal")
			}
		})
	}
	t.Run("same machine after a broken connection", func(t *testing.T) {
		t.Parallel()
		here := site{t, t.TempDir()}
		_, rep := here.rehearse("  members: [{id: x, machine: x, plan: slow}, {id: y, machine: x, plan: slow}]\n  policies: {maxDuration: 5m}\n", "--machine", "x="+slow.address("breaks"))
		if y := memberByID(rep, "y"); y.Status != spec.StatusSkipped || !strings.Contains(y.Message, "did not answer") {
			t.Errorf("%+v", y)
		}
	})
	t.Run("stopped", func(t *testing.T) {
		for name, stop := range map[string]func(*exec.Cmd) error{"interrupt": interrupt, "time limit": nil, "kill": func(c *exec.Cmd) error { return c.Process.Kill() }} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				limit := "5m"
				if stop == nil {
					limit = "3s"
				}
				here := site{t, t.TempDir()}
				here.write("rehearsal.yaml", fmt.Appendf(nil, "apiVersion: thawtest/v1alpha2\nkind: RecoveryRehearsal\nmetadata: {name: x}\nspec:\n  members: [{id: x, machine: x, plan: slow}, {id: y, machine: x, plan: slow}]\n  policies: {maxDuration: %s}\n", limit))
				cmd := exec.Command(binary, "rehearse", "--state-dir", "state", "--format", "json", "--remote-program", filepath.ToSlash(binary), "--machine", "x="+slow.address("x"))
				cmd.Dir = here.dir
				detach(cmd)
				var out bytes.Buffer
				cmd.Stdout = &out
				errs, err := cmd.StderrPipe()
				if err != nil {
					t.Fatal(err)
				}
				if err := cmd.Start(); err != nil {
					t.Fatal(err)
				}
				id, run := "", ""
				for lines := bufio.NewScanner(errs); lines.Scan(); {
					if v, ok := strings.CutPrefix(lines.Text(), "rehearsal "); ok {
						id = v
					}
					if v, ok := strings.CutPrefix(lines.Text(), "x | run "); ok && run == "" {
						run = v
						if stop != nil {
							time.Sleep(300 * time.Millisecond)
							if err := stop(cmd); err != nil {
								t.Error(err)
							}
						}
					}
				}
				cmd.Wait()
				var rep spec.RehearsalReport
				stored := here.exec("report", id, "--state-dir", "state")
				if err := json.Unmarshal([]byte(stored.stdout), &rep); err != nil {
					t.Fatal(err, stored)
				}
				x, y := memberByID(rep, "x"), memberByID(rep, "y")
				var ok bool
				switch name {
				case "interrupt":
					ok = rep.ExitCode == 130 && cmd.ProcessState.ExitCode() == 130 && x.Report != nil && y.Status == spec.StatusCancelled
				case "time limit":
					ok = rep.ExitCode == 3 && rep.Causes[0].Code == spec.CodeTimeout && x.Report != nil && y.Code == spec.CodeTimeout
				case "kill":
					ok = rep.ExitCode == 3 && rep.Causes[0].Code == spec.CodeJournalError && x.Status == spec.StatusUnknown
				}
				if !ok || x.RunID != run {
					t.Errorf("exit %d, run %s\n%s", cmd.ProcessState.ExitCode(), run, stored.stdout)
				}
				// The machine cleans up even if nobody waits for it.
				for i := 0; ; i++ {
					if r := slow.exec("report", run, "--state-dir", "state"); r.exit == 0 && strings.Contains(r.stdout, `"outcome": "cancelled"`) && !strings.Contains(r.stdout, `"status": "incomplete"`) {
						break
					} else if i == 100 {
						t.Fatalf("the run goes on: %+v", r)
					}
					time.Sleep(100 * time.Millisecond)
				}
			})
		}
	})
	if left, _ := os.ReadDir(filepath.Join(slow.dir, "state", "workspaces")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestForcedCommandForRehearsals(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell script")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "thawtest"), []byte("#!/bin/sh\necho \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	const ok = "plans run shop --attached --format json"
	for command, want := range map[string]string{
		"thawtest " + ok: ok,
		"/opt/thawtest " + ok + " --expect-sha256 abc --target-time 2026-01-01T00:00:00Z": ok + " --expect-sha256 abc --target-time 2026-01-01T00:00:00Z",
		"thawtest " + ok + " --state-dir /tmp/x":                                          "",
		"thawtest " + ok + " -state-dir=/tmp/x":                                           "",
		"thawtest " + ok + " --attached=false":                                            "",
		"thawtest plans run shop --format json":                                           "",
		"thawtest plans run --state-dir --attached --format json":                         "",
		"thawtest plans add --attached --format json x":                                   "",
		"thawtest " + ok + " ; id":                                                        ok + " ; id",
		"sh -c id":                                                                        "",
		"":                                                                                "",
	} {
		cmd := exec.Command("../../examples/only-rehearsals.sh")
		cmd.Env = []string{"PATH=" + dir + ":/usr/bin:/bin", "SSH_ORIGINAL_COMMAND=" + command}
		out, err := cmd.Output()
		if strings.TrimSpace(string(out)) != want || (err == nil) != (want != "") {
			t.Errorf("%q: %q, %v", command, out, err)
		}
	}
}
