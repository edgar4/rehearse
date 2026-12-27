// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/edgar4/thawtest/internal/fixture"
)

// background starts serve or daemon and waits until it is ready.
func (s site) background(ready string, args ...string) (stop func() int, seen string) {
	s.t.Helper()
	cmd := exec.Command(binary, append(args, "--state-dir", "state")...)
	cmd.Dir = s.dir
	detach(cmd)
	errs, err := cmd.StderrPipe()
	if err != nil {
		s.t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		s.t.Fatal(err)
	}
	stopped := false
	stop = func() int {
		if !stopped {
			stopped = true
			interrupt(cmd)
			io.Copy(io.Discard, errs)
			cmd.Wait()
		}
		return cmd.ProcessState.ExitCode()
	}
	s.t.Cleanup(func() { stop() })
	for lines := bufio.NewScanner(errs); lines.Scan(); {
		seen += lines.Text() + "\n"
		if strings.Contains(lines.Text(), ready) {
			return stop, seen
		}
	}
	s.t.Fatalf("not ready: %s", seen)
	return nil, ""
}

func TestServeAndCancel(t *testing.T) {
	s := setup(t, fixture.Default, time.Now(), "maxBytes: 10485760", "maxBytes: 109951162777600", "        metadata: fixtures/backup.metadata.json\n", "")
	if err := sparse(filepath.Join(s.dir, "fixtures", "backup.tar.gz"), 64<<30); err != nil {
		t.Fatal("no sparse files here:", err)
	}
	if r := s.exec("plans", "add", "--allow-source-root", "fixtures", "--state-dir", "state"); r.exit != 0 {
		t.Fatalf("%+v", r)
	}
	stop, seen := s.background("Access token", "serve", "--listen", "127.0.0.1:0")
	if r := s.exec("daemon", "--state-dir", "state"); r.exit != 5 {
		t.Errorf("second service: %+v", r)
	}
	address, _, _ := strings.Cut(seen[strings.Index(seen, "http://"):], "\n")
	token, err := os.ReadFile(filepath.Join(s.dir, "state", "service-token"))
	if err != nil || strings.Contains(seen, string(token)) {
		t.Fatal("the token is missing or was printed")
	}
	call := func(method, path string) string {
		req, _ := http.NewRequest(method, address+"/api/v1alpha1"+path, nil)
		req.Header.Set("Authorization", "Bearer "+string(token))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return string(b)
	}
	var plans struct{ Plans []struct{ ID string } }
	if err := json.Unmarshal([]byte(call("GET", "/plans")), &plans); err != nil || len(plans.Plans) != 1 {
		t.Fatal(plans, err)
	}
	var run struct{ RunID string }
	if err := json.Unmarshal([]byte(call("POST", "/plans/"+plans.Plans[0].ID+"/runs")), &run); err != nil || run.RunID == "" {
		t.Fatal(run, err)
	}
	if r := s.exec("cancel", run.RunID, "--state-dir", "state"); r.exit != 0 {
		t.Errorf("cancel: %+v", r)
	}
	// The stream ends with the run.
	call("GET", "/runs/"+run.RunID+"/events")
	if got := call("GET", "/runs/"+run.RunID); !strings.Contains(got, `"outcome":"cancelled"`) || !strings.Contains(got, `"leftovers":false`) {
		t.Error(got)
	}
	if err := os.Rename(filepath.Join(s.dir, "thawtest.yaml"), filepath.Join(s.dir, "moved.yaml")); err != nil {
		t.Fatal(err)
	}
	if got := call("GET", "/plans"); !strings.Contains(got, "does not exist") || strings.Contains(got, s.dir) {
		t.Errorf("a missing plan file: %s", got)
	}
	if code := stop(); code != 0 {
		t.Errorf("serve ended with %d", code)
	}
	stranger := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the token went to another program") }))
	defer stranger.Close()
	s.write("state/service-address", []byte(strings.TrimPrefix(stranger.URL, "http://")))
	if r := s.exec("cancel", run.RunID, "--state-dir", "state"); r.exit != 2 {
		t.Errorf("cancel without a service: %+v", r)
	}
}

func TestDaemonAndPlans(t *testing.T) {
	s := setup(t, fixture.Default, time.Now())
	for _, bad := range [][]string{{"--schedule", "often"}, {"--schedule", "0 3 * * *", "--timezone", "Mars/Base"}, {"--timezone", "UTC"}, {"--schedule", "0 3 * * *", "--no-schedule"}, {"--allow-source-root", "missing"}} {
		if r := s.exec(append([]string{"plans", "add", "--allow-source-root", "fixtures", "--state-dir", "state"}, bad...)...); r.exit != 2 {
			t.Errorf("%v: %+v", bad, r)
		}
	}
	if r := s.exec("plans", "add", "--state-dir", "state"); r.exit != 5 || !strings.Contains(r.stderr, "--allow-source-root") {
		t.Errorf("a plan that cannot run was registered: %+v", r)
	}
	if r := s.exec("status", "--state-dir", "state"); r.exit != 1 || !strings.Contains(r.stdout, "No plan is registered") {
		t.Errorf("status without plans: %+v", r)
	}
	if r := s.exec("plans", "add", "--allow-source-root", "fixtures", "--schedule", "0 3 * * *", "--timezone", "Europe/Berlin", "--state-dir", "state"); r.exit != 0 {
		t.Fatalf("%+v", r)
	}
	if r := s.exec("plans", "add", "--allow-source-root", "fixtures", "--state-dir", "state"); r.exit != 0 || !strings.Contains(r.stdout, "Schedule: 0 3 * * * Europe/Berlin, next on ") {
		t.Errorf("registered again: %+v", r)
	}
	s.write("state/service-address", []byte("127.0.0.1:1"))
	stop, seen := s.background("Schedules are running", "daemon")
	if _, err := os.Stat(filepath.Join(s.dir, "state", "service-address")); !os.IsNotExist(err) {
		t.Errorf("the address of an earlier service is still there: %v", err)
	}
	if strings.Contains(seen, "http") {
		t.Errorf("the daemon listens without being asked: %s", seen)
	}
	if code := stop(); code != 0 {
		t.Errorf("daemon ended with %d", code)
	}
	if r := s.exec("plans", "list", "--state-dir", "state"); r.exit != 0 || !strings.Contains(r.stdout, "0 3 * * * Europe/Berlin") {
		t.Errorf("%+v", r)
	}
	name := strings.Fields(strings.Split(s.exec("plans", "list", "--state-dir", "state").stdout, "\n")[1])[0]
	if r := s.exec("status", "--state-dir", "state"); r.exit != 1 || !strings.Contains(r.stdout, name+": PROBLEM, last passed: never") {
		t.Errorf("status before a run: %+v", r)
	}
	if r := s.exec("plans", "run", name, "--state-dir", "state"); r.exit != 0 {
		t.Errorf("run: %+v", r)
	}
	if r := s.exec("status", "--max-age", "26h", "--state-dir", "state"); r.exit != 0 || !strings.Contains(r.stdout, name+": OK") {
		t.Errorf("status after a run: %+v", r)
	}
	if r := s.exec("status", "--max-age", "1ns", "--format", "json", "--state-dir", "state"); r.exit != 1 || !strings.Contains(r.stdout, `"ok": false`) {
		t.Errorf("status of an old run: %+v", r)
	}
	if r := s.exec("plans", "add", "--allow-source-root", "fixtures", "--no-schedule", "--state-dir", "state"); r.exit != 0 || !strings.Contains(r.stdout, "It has no schedule.") {
		t.Errorf("schedule removed: %+v", r)
	}
	if r := s.exec("plans", "remove", name, "--state-dir", "state"); r.exit != 0 {
		t.Errorf("remove: %+v", r)
	}
	if r := s.exec("plans", "remove", name, "--state-dir", "state"); r.exit != 2 {
		t.Errorf("removed twice: %+v", r)
	}
	if r := s.exec("daemon", "--listen", "0.0.0.0:7331", "--state-dir", "state"); r.exit != 5 {
		t.Errorf("open to the network: %+v", r)
	}
	s.run()
	if r := s.exec("prune", "--older-than-days", "1", "--state-dir", "state"); r.exit != 0 || !strings.Contains(r.stdout, "0 run(s)") {
		t.Errorf("prune: %+v", r)
	}
}
