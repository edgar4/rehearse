// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/edgar4/thawtest/internal/fixture"
	"github.com/edgar4/thawtest/pkg/spec"
)

// These tests start containers, so they only run when asked for. The images of
// examples/application.yaml must have been pulled before.
func needDocker(t *testing.T) {
	t.Helper()
	if os.Getenv("THAWTEST_TEST_DOCKER") != "1" {
		t.Skip("set THAWTEST_TEST_DOCKER=1 on a machine where containers may be started")
	}
}

func application(t *testing.T, files []fixture.File, edits ...string) (site, []string) {
	t.Helper()
	needDocker(t)
	return approvedApplication(t, files, edits...)
}

func approvedApplication(t *testing.T, files []fixture.File, edits ...string) (site, []string) {
	t.Helper()
	s := setupPlan(t, "../../examples/application.yaml", "application", files, time.Now(), edits...)
	var preview struct{ Images []string }
	if err := json.Unmarshal([]byte(s.exec("plan", "--format", "json").stdout), &preview); err != nil || len(preview.Images) != 3 {
		t.Fatalf("images = %v, %v", preview.Images, err)
	}
	flags := []string{"--dedicated-host"}
	for _, image := range preview.Images {
		flags = append(flags, "--trust-image", image)
	}
	return s, flags
}

func containers(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("docker %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func owned(t *testing.T, runID string) string {
	t.Helper()
	filter := "label=io.thawtest.run"
	if runID != "" {
		filter += "=" + runID
	}
	return containers(t, "ps", "-aq", "--filter", filter) + containers(t, "volume", "ls", "-q", "--filter", filter) + containers(t, "network", "ls", "-q", "--filter", filter)
}

func checkByID(rep spec.Report, id string) spec.TaskResult {
	for _, c := range rep.Checks {
		if c.ID == id {
			return c
		}
	}
	return spec.TaskResult{}
}

func TestApplicationRecovery(t *testing.T) {
	s, flags := application(t, fixture.Application)
	r, rep := s.run(flags...)
	if r.exit != 0 || rep.Scope != spec.ScopeApplication || rep.Cleanup.Status != spec.CleanupCompleted {
		t.Errorf("exit %d\n%s\n%s", r.exit, r.stdout, r.stderr)
	}
	if left := owned(t, rep.RunID); left != "" {
		t.Errorf("left behind: %s", left)
	}
}

func TestHealthyApplicationWithoutItsFileFails(t *testing.T) {
	s, flags := application(t, fixture.Application[:2], "UPLOADS: /restored/uploads", "UPLOADS: /restored")
	r, rep := s.run(flags...)
	if r.exit != 1 || checkByID(rep, "health").Status != spec.StatusPassed || checkByID(rep, "record").Status != spec.StatusPassed || checkByID(rep, "document").Code != spec.CodeAssertionFailed {
		t.Errorf("exit %d\n%s\n%s", r.exit, r.stdout, r.stderr)
	}
	if left := owned(t, rep.RunID); left != "" {
		t.Errorf("left behind: %s", left)
	}
}

func TestApplicationRefusals(t *testing.T) {
	s, flags := application(t, fixture.Application)
	for name, refused := range map[string][]string{
		"not confirmed":      flags[1:],
		"image not approved": flags[:len(flags)-2],
	} {
		if r := s.exec(append([]string{"run", "--allow-source-root", "fixtures", "--state-dir", "state"}, refused...)...); r.exit != 5 || !strings.Contains(r.stderr, "POLICY_DENIED") {
			t.Errorf("%s: %+v", name, r)
		}
	}
	other := strings.Repeat("0", 64)
	s, flags = application(t, fixture.Application, "@sha256:"+digestOf(t, "python"), "@sha256:"+other)
	r, rep := s.run(flags...)
	if r.exit != 5 || rep.Steps[2].Code != spec.CodeCapabilityUnavailable {
		t.Errorf("an image that is not on this machine: %+v", r)
	}
	if left := owned(t, rep.RunID); left != "" {
		t.Errorf("left behind: %s", left)
	}
}

func TestUnprovenIsolationStartsNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell script")
	}
	for name, tt := range map[string]struct {
		network, route, connect string
		refused                 bool
	}{
		"isolated":              {"echo true false isolated", "echo 10.0.0.0/24 dev eth0", "exit 1", false},
		"open network":          {"echo false false isolated", "echo 10.0.0.0/24 dev eth0", "exit 1", true},
		"unknown network":       {"exit 1", "echo 10.0.0.0/24 dev eth0", "exit 1", true},
		"route out":             {"echo true false isolated", "echo default via 10.0.0.1 dev eth0", "exit 1", true},
		"routes cannot be read": {"echo true false isolated", "exit 127", "exit 1", true},
		"host reached":          {"echo true false isolated", "echo 10.0.0.0/24 dev eth0", "exit 0", true},
		"host cannot be tried":  {"echo true false isolated", "echo 10.0.0.0/24 dev eth0", "exit 127", true},
	} {
		t.Run(name, func(t *testing.T) {
			s, flags := approvedApplication(t, fixture.Application)
			s.write("docker", []byte(`#!/bin/sh
echo "$*" >> "$0.log"
case "$*" in
context*) echo "unix:///var/run/docker.sock" ;;
info*) echo "engine|29.0.0|linux" ;;
"image inspect"*) echo null ;;
"network inspect"*) `+tt.network+` ;;
exec*" route") `+tt.route+` ;;
exec*" nc "*) `+tt.connect+` ;;
esac
`))
			if err := os.Chmod(filepath.Join(s.dir, "docker"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", s.dir+":/usr/bin:/bin")
			r, rep := s.run(flags...)
			log, err := os.ReadFile(filepath.Join(s.dir, "docker.log"))
			if err != nil || !strings.Contains(string(log), "start "+rep.RunID+"-thawtest-probe") {
				t.Fatalf("the probe was not started: %v\n%s", err, log)
			}
			if started := strings.Contains(string(log), "postgres@"); started == tt.refused {
				t.Errorf("application started = %v", started)
			}
			if (r.exit == 5) != tt.refused || rep.Cleanup.Status != spec.CleanupCompleted {
				t.Errorf("exit %d, cleanup %s, causes %v", r.exit, rep.Cleanup.Status, rep.Causes)
			}
		})
	}
}

func digestOf(t *testing.T, image string) string {
	t.Helper()
	b, err := os.ReadFile("../../examples/application.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(image + `@sha256:([0-9a-f]{64})`).FindSubmatch(b)
	if m == nil {
		t.Fatal("no digest")
	}
	return string(m[1])
}

// escapeAttempt reports true only if it reached the database and nothing else.
const escapeAttempt = `
import http.server, json, os, socket
here = os.path.dirname(os.path.abspath(__file__))
reached = []
for host, port in json.load(open(os.path.join(here, "targets.json"))):
    try:
        socket.create_connection((host, port), 2).close()
        reached.append(host)
    except OSError:
        pass
try:
    open("/written", "w")
    reached.append("the root file system")
except OSError:
    pass
body = json.dumps({"available": reached == ["db"], "reached": reached}).encode()
class Handler(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
http.server.HTTPServer(("", 8080), Handler).serve_forever()
`

func TestApplicationCannotReachAnythingOutside(t *testing.T) {
	needDocker(t)
	l, err := net.Listen("tcp", ":0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	var hits atomic.Int64
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			hits.Add(1)
			c.Close()
		}
	}()
	port := l.Addr().(*net.TCPAddr).Port
	hosts := []string{"host.docker.internal", "gateway.docker.internal", "172.17.0.1"}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && !n.IP.IsLoopback() && !n.IP.IsLinkLocalUnicast() {
			hosts = append(hosts, n.IP.String())
		}
	}
	for _, h := range hosts {
		exec.Command("docker", "run", "--rm", "--pull", "never", "--label", "io.thawtest.test=canary", "busybox@sha256:"+digestOf(t, "busybox"),
			"nc", "-w", "2", h, strconv.Itoa(port)).Run()
	}
	if hits.Load() == 0 {
		t.Fatal("an ordinary container cannot reach the canary either, so this test would prove nothing")
	}
	hits.Store(0)

	targets := [][]any{{"db", 5432}, {"169.254.169.254", 80}, {"example.com", 443}, {"1.1.1.1", 443}}
	for _, h := range hosts {
		targets = append(targets, []any{h, port})
	}
	b, err := json.Marshal(targets)
	if err != nil {
		t.Fatal(err)
	}
	s, flags := application(t, []fixture.File{{Name: "app.py", Content: escapeAttempt}, fixture.Application[1], {Name: "targets.json", Content: string(b)}},
		"UPLOADS: /restored/uploads", "UPLOADS: /restored")
	r, rep := s.run(flags...)
	if r.exit != 0 || checkByID(rep, "document").Status != spec.StatusPassed {
		t.Errorf("exit %d\n%s\n%s", r.exit, r.stdout, r.stderr)
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("the canary was reached %d times", n)
	}
}

func TestKilledApplicationRunIsCleanedUpOnRequest(t *testing.T) {
	s, flags := application(t, fixture.Application)
	cmd := exec.Command(binary, append([]string{"run", "--allow-source-root", "fixtures", "--state-dir", "state"}, flags...)...)
	cmd.Dir = s.dir
	errs, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	runID := ""
	for lines := bufio.NewScanner(errs); lines.Scan(); {
		if id, ok := strings.CutPrefix(lines.Text(), "run "); ok {
			runID = id
		}
		if strings.Contains(lines.Text(), "id=database") {
			cmd.Process.Kill()
		}
	}
	cmd.Wait()
	if owned(t, runID) == "" {
		t.Fatal("nothing was running when the program was killed")
	}
	if h := s.exec("history", "--state-dir", "state", "--format", "json"); !strings.Contains(h.stdout, `"leftovers": true`) || owned(t, runID) == "" {
		t.Errorf("history: %+v", h)
	}
	if r := s.exec("cleanup", runID, "--state-dir", "state"); r.exit != 0 {
		t.Errorf("cleanup: %+v", r)
	}
	if left := owned(t, runID); left != "" {
		t.Errorf("left behind: %s", left)
	}
}

const redisImage = "redis@sha256:ff02b58f971e7d7d156a1267e283fcbbeee91773b6aa36c49dac28ecfe28eadf" // 7-alpine

const redisPlan = `apiVersion: thawtest/v1alpha2
kind: RecoveryPlan
metadata: {name: redis}
spec:
  scope: application
  sources:
    - {id: dump, adapter: filesystem, config: {path: fixtures/dump.rdb}}
  environment: {adapter: docker.isolated, config: {probeImage: IMAGE}}
  steps:
    - {id: cache, adapter: example.redis-restore, config: {source: dump, image: IMAGE, service: cache}}
    - id: web
      adapter: container.start
      dependsOn: [cache]
      config:
        image: IMAGE
        service: web
        port: 8080
        command: [sh, -c, 'while true; do printf "HTTP/1.0 200 OK\r\n\r\n{\"greeting\": \"%s\"}" "$(redis-cli -h cache get greeting)" | nc -l -p 8080; done']
  checks:
    - {id: greeting, adapter: http.json, config: {service: web, port: 8080, path: /, pointer: /greeting, expected: hello}}
  policies: {workload: trusted-workload, productionAccess: deny, requiredCapabilities: [network.egress-deny], maxDuration: 3m, cleanupTimeout: 1m, maxBytes: 104857600, maxFiles: 100}
  cleanup: {strategy: always}
`

func TestApplicationWithAPluginThatStartsAService(t *testing.T) {
	needDocker(t)
	if _, err := os.Stat("/usr/bin/python3"); err != nil {
		t.Skip("the example needs /usr/bin/python3")
	}
	dump, err := exec.Command("docker", "run", "--rm", "--pull", "never", "--network", "none", redisImage, "sh", "-c",
		"{ redis-server --save '' --daemonize yes; until redis-cli set greeting hello; do sleep 0.1; done; redis-cli --rdb /tmp/dump.rdb; } >&2; cat /tmp/dump.rdb").Output()
	if err != nil {
		t.Fatal(err)
	}
	s := site{t, t.TempDir()}
	if err := os.Mkdir(filepath.Join(s.dir, "fixtures"), 0o700); err != nil {
		t.Fatal(err)
	}
	s.write("fixtures/dump.rdb", dump)
	s.write("thawtest.yaml", []byte(strings.ReplaceAll(redisPlan, "IMAGE", redisImage)))
	manifest, err := filepath.Abs("../../examples/plugins/redis-restore/manifest.json")
	if err != nil {
		t.Fatal(err)
	}
	if r := s.exec("plugin", "install", manifest, "--approve", "--state-dir", "state"); r.exit != 0 || !strings.Contains(r.stdout, "start approved images") {
		t.Fatalf("installation: %+v", r)
	}
	if r := s.exec("run", "--allow-source-root", "fixtures", "--state-dir", "state", "--dedicated-host"); r.exit != 5 {
		t.Errorf("the image of a plugin was not approved: %+v", r)
	}
	r, rep := s.run("--dedicated-host", "--trust-image", redisImage)
	if r.exit != 0 || checkByID(rep, "greeting").Status != spec.StatusPassed || rep.Cleanup.Status != spec.CleanupCompleted {
		t.Errorf("exit %d\n%s\n%s", r.exit, r.stdout, r.stderr)
	}
	if left := owned(t, rep.RunID); left != "" {
		t.Errorf("left behind: %s", left)
	}
	s.write("fixtures/dump.rdb", dump[:40])
	if r, rep = s.run("--dedicated-host", "--trust-image", redisImage); r.exit == 0 || owned(t, rep.RunID) != "" {
		t.Errorf("a damaged dump: exit %d\n%s", r.exit, r.stdout)
	}
}
