// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/edgar4/thawtest/internal/dump"
	"github.com/edgar4/thawtest/internal/fixture"
	"github.com/edgar4/thawtest/pkg/spec"
	"github.com/edgar4/thawtest/schemas"
)

var binary string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "thawtest-e2e-")
	if err != nil {
		panic(err)
	}
	binary = filepath.Join(dir, "thawtest")
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if out, err := exec.Command("go", "build", "-o", binary, ".").CombinedOutput(); err != nil {
		panic(string(out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type site struct {
	t   testing.TB
	dir string
}

type result struct {
	exit           int
	stdout, stderr string
}

func (s site) exec(args ...string) result {
	s.t.Helper()
	cmd := exec.Command(binary, args...)
	cmd.Dir = s.dir
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err := cmd.Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		s.t.Fatal(err)
	}
	return result{cmd.ProcessState.ExitCode(), out.String(), errs.String()}
}

func (s site) write(name string, content []byte) {
	s.t.Helper()
	if err := os.WriteFile(filepath.Join(s.dir, name), content, 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func setup(t testing.TB, files []fixture.File, at time.Time, edits ...string) site {
	t.Helper()
	return setupPlan(t, "../../internal/fixture/plan.yaml", "backup", files, at, edits...)
}

func setupPlan(t testing.TB, file, backup string, files []fixture.File, at time.Time, edits ...string) site {
	t.Helper()
	s := site{t, t.TempDir()}
	b, err := fixture.Archive(files)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.Write(filepath.Join(s.dir, "fixtures"), backup, b, at); err != nil {
		t.Fatal(err)
	}
	plan, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	text := string(plan)
	for i := 0; i < len(edits); i += 2 {
		if !strings.Contains(text, edits[i]) {
			t.Fatalf("the plan has no %q", edits[i])
		}
		text = strings.Replace(text, edits[i], edits[i+1], 1)
	}
	s.write("thawtest.yaml", []byte(text))
	return s
}

func (s site) run(flags ...string) (result, spec.Report) {
	s.t.Helper()
	r := s.exec(append([]string{"run", "--allow-source-root", "fixtures", "--state-dir", "state", "--format", "json"}, flags...)...)
	var rep spec.Report
	if r.stdout != "" {
		if err := schemas.Validate(schemas.Report, []byte(r.stdout)); err != nil {
			s.t.Errorf("the report breaks its schema: %v", err)
		}
		if err := json.Unmarshal([]byte(r.stdout), &rep); err != nil {
			s.t.Fatal(err)
		}
		stored := s.exec("report", rep.RunID, "--state-dir", "state")
		if stored.exit != 0 || strings.TrimSpace(stored.stdout) != strings.TrimSpace(r.stdout) {
			s.t.Error("the stored report differs from the printed one")
		}
	}
	if entries, _ := os.ReadDir(filepath.Join(s.dir, "state", "workspaces")); len(entries) != 0 {
		s.t.Errorf("workspaces left behind: %v", entries)
	}
	return r, rep
}

func TestRecoveryOfAnArchive(t *testing.T) {
	s := setup(t, fixture.Default, time.Now())
	if r := s.exec("validate"); r.exit != 0 || r.stderr != "" {
		t.Fatalf("validate: %+v", r)
	}
	first, second := s.exec("plan", "--format", "json"), s.exec("plan", "--format", "json")
	if first.exit != 0 || first.stdout != second.stdout {
		t.Error("the preview is not repeatable")
	}
	if _, err := os.Stat(filepath.Join(s.dir, "state")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("validate or plan wrote something")
	}
	r, rep := s.run()
	if r.exit != 0 || rep.Outcome != spec.OutcomePassed || rep.Cleanup.Status != spec.CleanupCompleted {
		t.Errorf("exit %d, report %+v\n%s", r.exit, rep, r.stderr)
	}
	h := s.exec("history", "--state-dir", "state", "--format", "json")
	if !strings.Contains(h.stdout, rep.RunID) || !strings.Contains(h.stdout, `"leftovers": false`) {
		t.Errorf("history: %s", h.stdout)
	}
	if c := s.exec("cleanup", rep.RunID, "--state-dir", "state"); c.exit != 0 || !strings.Contains(c.stdout, "nothing to clean up") {
		t.Errorf("cleanup: %+v", c)
	}
}

func TestBrokenRecoveries(t *testing.T) {
	now := time.Now()
	for name, tt := range map[string]struct {
		site   site
		change func(site)
		exit   int
		code   spec.Code
	}{
		"required file is missing": {setup(t, fixture.Default[:1], now), nil, 1, spec.CodeAssertionFailed},
		"archive is corrupted": {setup(t, fixture.Default, now), func(s site) {
			path := filepath.Join("fixtures", "backup.tar.gz")
			b, _ := os.ReadFile(filepath.Join(s.dir, path))
			b[len(b)/2] ^= 0xff
			s.write(path, b)
		}, 1, spec.CodeIntegrityMismatch},
		"archive is hostile":    {setup(t, []fixture.File{{Name: "../../../../canary", Content: "x"}}, now), nil, 5, spec.CodeUnsafePath},
		"backup is old":         {setup(t, fixture.Default, now.Add(-48*time.Hour)), nil, 4, ""},
		"backup age is unknown": {setup(t, fixture.Default, now, "        metadata: fixtures/backup.metadata.json\n", ""), nil, 6, spec.CodeEvidenceUnknown},
		"limit is exceeded":     {setup(t, fixture.Default, now, "maxFiles: 100", "maxFiles: 3"), nil, 3, spec.CodeLimitExceeded},
		"backup is gone": {setup(t, fixture.Default, now), func(s site) {
			os.Remove(filepath.Join(s.dir, "fixtures", "backup.tar.gz"))
		}, 3, spec.CodeSourceUnavailable},
	} {
		t.Run(name, func(t *testing.T) {
			tt.site.t = t
			tt.site.write("canary", []byte("untouched"))
			if tt.change != nil {
				tt.change(tt.site)
			}
			r, rep := tt.site.run()
			if r.exit != tt.exit || rep.ExitCode != tt.exit {
				t.Errorf("exit = %d, want %d\n%s", r.exit, tt.exit, r.stderr)
			}
			if tt.code != "" && (len(rep.Causes) == 0 || rep.Causes[0].Code != tt.code) {
				t.Errorf("causes = %v", rep.Causes)
			}
			if b, _ := os.ReadFile(filepath.Join(tt.site.dir, "canary")); string(b) != "untouched" {
				t.Error("a file outside the workspace was changed")
			}
		})
	}
}

func TestRefusedPlansStartNothing(t *testing.T) {
	for name, tt := range map[string]struct {
		edits []string
		exit  int
	}{
		"duplicate key":   {[]string{"kind: RecoveryPlan", "kind: RecoveryPlan\nkind: RecoveryPlan"}, 2},
		"wrong version":   {[]string{"v1alpha3", "v2"}, 2},
		"unknown source":  {[]string{"source: files", "source: nope"}, 2},
		"wants execution": {[]string{"[workspace.containment,", "[execution.scoped, workspace.containment,"}, 5},
		"not approved":    {[]string{"path: fixtures/backup.tar.gz", "path: ../backup.tar.gz"}, 5},
	} {
		s := setup(t, fixture.Default, time.Now(), tt.edits...)
		r, _ := s.run()
		if r.exit != tt.exit || r.stdout != "" || !strings.HasPrefix(r.stderr, "error ") {
			t.Errorf("%s: %+v", name, r)
		}
		if runs, _ := os.ReadDir(filepath.Join(s.dir, "state", "runs")); len(runs) != 0 {
			t.Errorf("%s: a run was recorded", name)
		}
	}
}

func TestOperatorLimitsThePlan(t *testing.T) {
	s := setup(t, fixture.Default, time.Now())
	if r, _ := s.run("--max-bytes", "1000"); r.exit != 5 || !strings.Contains(r.stderr, "POLICY_DENIED") {
		t.Errorf("above the limit: %+v", r)
	}
	if r, _ := s.run("--max-bytes", "10485760"); r.exit != 0 {
		t.Errorf("at the limit: %+v", r)
	}
}

func TestSQLCannotLeaveItsReadOnlyQuery(t *testing.T) {
	for query, exit := range map[string]int{
		"select 1; ": 0,
		"select 1) TO STDOUT; SET default_transaction_read_only=off; COMMIT; SELECT lo_from_bytea(0,'x'); COPY (select 1": 2,
	} {
		s := setupPlan(t, "../../examples/application.yaml", "application", fixture.Application, time.Now())
		text, err := os.ReadFile(filepath.Join(s.dir, "thawtest.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		edited := regexp.MustCompile(`query: .*`).ReplaceAllLiteral(text, []byte(`query: "`+query+`"`))
		if bytes.Equal(edited, text) {
			t.Fatal("the example has no query")
		}
		s.write("thawtest.yaml", edited)
		if r := s.exec("validate"); r.exit != exit {
			t.Errorf("%q: %+v", query, r)
		}
	}
}

// Backup content, file names and unexpected metadata may all be sensitive.
func TestNothingSensitiveIsRecorded(t *testing.T) {
	const canary = "canary-4f1c"
	files := append([]fixture.File{{Name: canary + ".txt", Content: canary}}, fixture.Default...)
	good := setup(t, files, time.Now())
	bad := setup(t, files, time.Now())
	bad.write("fixtures/backup.metadata.json", []byte(`{"pointId":"x","note":"`+canary+`"}`))
	link := setup(t, []fixture.File{{Name: canary + "/../x", Content: canary}}, time.Now())
	for i, s := range []site{good, bad, link} {
		r := s.exec("run", "--allow-source-root", "fixtures", "--state-dir", "state")
		all := r.stdout + r.stderr
		filepath.WalkDir(filepath.Join(s.dir, "state"), func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				b, _ := os.ReadFile(path)
				all += path + string(b)
			}
			return nil
		})
		if strings.Contains(all, canary) {
			t.Errorf("site %d: the canary was printed or stored", i)
		}
		if !strings.Contains(r.stdout, "Report: ") {
			t.Errorf("site %d did not run: %+v", i, r)
		}
		if strings.Contains(r.stdout+r.stderr, s.dir) {
			t.Errorf("site %d: an absolute path was printed", i)
		}
	}
}

func TestInitCreatesAValidPlanOnce(t *testing.T) {
	s := site{t, t.TempDir()}
	if r := s.exec("init"); r.exit != 0 {
		t.Fatalf("%+v", r)
	}
	if r := s.exec("validate"); r.exit != 0 || r.stderr != "" {
		t.Errorf("%+v", r)
	}
	if r := s.exec("init"); r.exit != 2 {
		t.Errorf("init replaced a file: %+v", r)
	}
	if r := s.exec("init", "--force"); r.exit != 0 {
		t.Errorf("%+v", r)
	}
}

func TestJUnitOutput(t *testing.T) {
	s := setup(t, fixture.Default, time.Now(), "outputs: [json]", "outputs: [junit]")
	r, rep := s.run()
	b, err := os.ReadFile(filepath.Join(s.dir, "state", "runs", rep.RunID, "junit.xml"))
	if r.exit != 0 || err != nil || !strings.Contains(string(b), "<testsuite") || !strings.Contains(r.stderr, "junit.xml") {
		t.Errorf("%+v, %v\n%s", r, err, b)
	}
}

func TestDemo(t *testing.T) {
	s := site{t, t.TempDir()}
	if r := s.exec("demo", "--state-dir", "state"); r.exit != 0 || r.stderr != "" || !strings.Contains(r.stdout, "PASSED (exit 0)") {
		t.Errorf("%+v", r)
	}
	if r := s.exec("run", "-f", "thawtest-demo/thawtest.yaml", "--allow-source-root", "thawtest-demo/fixtures", "--state-dir", "state"); r.exit != 0 {
		t.Errorf("the printed command: %+v", r)
	}
	if r := s.exec("demo", "--state-dir", "state"); r.exit != 2 {
		t.Errorf("the demo replaced a folder: %+v", r)
	}
}

func TestInitForABackup(t *testing.T) {
	s := site{t, t.TempDir()}
	b, err := fixture.Archive([]fixture.File{{Name: "./._notes", Content: "x"}, {Name: "./my notes.txt", Content: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.Write(filepath.Join(s.dir, "back ups"), "b", b, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(s.dir, "plans"), 0o700); err != nil {
		t.Fatal(err)
	}
	r := s.exec("init", "--backup", "back ups/b.tar.gz", "-f", "plans/p.yaml")
	if r.exit != 0 || !strings.Contains(r.stdout, "  thawtest run -f plans/p.yaml\n") {
		t.Fatalf("%+v", r)
	}
	if r := s.exec("run", "-f", "plans/p.yaml", "--allow-source-root", "back ups", "--state-dir", "state"); r.exit != 0 {
		t.Errorf("%+v", r)
	}
	s.write("text", []byte("no archive"))
	for _, file := range []string{"text", "missing"} {
		if r := s.exec("init", "--backup", file); r.exit != 2 {
			t.Errorf("%s: %+v", file, r)
		}
	}
	if _, err := os.Stat(filepath.Join(s.dir, "thawtest.yaml")); err == nil {
		t.Error("a plan was written for an unusable backup")
	}
}

func TestInitForADump(t *testing.T) {
	s := site{t, t.TempDir()}
	const postgres = "-- Dumped by pg_dump version %s\n-- Data for Name: orders;\nCOPY public.\"Orders\" (id) FROM stdin;\n1\n"
	extension := func(names ...string) string {
		return fmt.Sprintf(strings.Replace(postgres, "\n", "\nCREATE EXTENSION IF NOT EXISTS "+strings.Join(names, " WITH SCHEMA public;\nCREATE EXTENSION IF NOT EXISTS ")+";\n", 1), "17.6")
	}
	for name, tt := range map[string]struct{ dump, image, query string }{
		"contrib":    {extension("plpgsql", `"uuid-ossp"`), serverImages[dump.PostgreSQL][3].name, "probeImage: postgres@"},
		"postgis":    {extension("hstore", "postgis", "postgis_topology"), extensionImages[0].images[3].name, "probeImage: postgis/"},
		"pgvector":   {extension("vector"), extensionImages[2].images[3].name, "probeImage: " + busybox},
		"geocoder":   {extension("fuzzystrmatch", "postgis", "postgis_tiger_geocoder", "address_standardizer"), extensionImages[1].images[3].name, "probeImage: postgis/"},
		"postgres":   {fmt.Sprintf(postgres, "12.1"), serverImages[dump.PostgreSQL][0].name, `query: "SELECT count(*) > 0 FROM public.\"Orders\""`},
		"postgres17": {fmt.Sprintf(postgres, "17.6"), serverImages[dump.PostgreSQL][3].name, "expected: \"t\""},
		"mysql":      {"-- Server version\t8.1.0\nINSERT INTO `orders` VALUES (1);\n", serverImages[dump.MySQL][1].name, "FROM `orders`"},
		"mariadb":    {"-- Server version\t11.8.3-MariaDB\nINSERT INTO `orders` VALUES (1);\n", serverImages[dump.MariaDB][2].name, "expected: \"1\""},
	} {
		s.write(name+".sql", []byte(tt.dump))
		r := s.exec("init", "--force", "--backup", name+".sql")
		plan := string(read(t, filepath.Join(s.dir, "thawtest.yaml")))
		if r.exit != 0 || !strings.Contains(plan, "image: "+tt.image) || !strings.Contains(plan, tt.query) ||
			!strings.Contains(r.stdout, "  thawtest run\n") || strings.Contains(plan, "maxBytes") {
			t.Errorf("%s: %+v\n%s", name, r, plan)
		}
		if r := s.exec("validate"); r.exit != 0 || r.stderr != "" {
			t.Errorf("%s: %+v", name, r)
		}
	}
	own := "example.com/own@sha256:" + strings.Repeat("a", 64)
	s.write("own.sql", []byte(extension("postgis", "vector")))
	if r := s.exec("init", "--force", "--backup", "own.sql", "--image", own); r.exit != 0 {
		t.Errorf("%+v", r)
	}
	if r := s.exec("plan"); !strings.Contains(r.stdout, "needs    --allow-source-root ") || !strings.Contains(r.stdout, "needs    --trust-image "+own+"\nneeds    --dedicated-host\n") {
		t.Errorf("%+v", r)
	}
	for _, args := range [][]string{{"--image", own}, {"--backup", "own.sql", "--image", "postgres:17"}} {
		if r := s.exec(append([]string{"init", "--force"}, args...)...); r.exit != 2 {
			t.Errorf("%v: %+v", args, r)
		}
	}
	for name, text := range map[string]string{"two images": extension("postgis", "vector"), "unknown extension": extension("timescaledb"), "newer": fmt.Sprintf(postgres, "99.1"), "without rows": "-- Server version\t8.4.0\n"} {
		s.write("dump.sql", []byte(text))
		if r := s.exec("init", "--force", "--backup", "dump.sql"); r.exit != 2 {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func TestUsage(t *testing.T) {
	s := site{t, t.TempDir()}
	for _, tt := range []struct {
		args []string
		exit int
	}{
		{[]string{"adapters", "list"}, 0}, {[]string{"adapters", "remove"}, 2}, {[]string{"adapters"}, 2},
		{[]string{"plan", "--format", "xml"}, 2}, {[]string{"run", "--nope"}, 2}, {[]string{"run", "--help"}, 0},
		{[]string{"report", "--state-dir", "s", "../../etc"}, 2}, {[]string{"history", "--limit", "0"}, 2},
		{[]string{"cleanup", "--state-dir", "s", "run-aaaaaaaaaaaaaaaaaaaaaaaaaa"}, 2},
	} {
		if r := s.exec(tt.args...); r.exit != tt.exit {
			t.Errorf("%v: exit %d, want %d\n%s", tt.args, r.exit, tt.exit, r.stderr)
		}
	}
}

func TestInterruptCancelsAndCleansUp(t *testing.T) {
	s := setup(t, fixture.Default, time.Now(), "maxBytes: 10485760", "maxBytes: 109951162777600", "        metadata: fixtures/backup.metadata.json\n", "")
	if err := sparse(filepath.Join(s.dir, "fixtures", "backup.tar.gz"), 64<<30); err != nil {
		t.Fatal("no sparse files here:", err)
	}
	cmd := exec.Command(binary, "run", "--allow-source-root", "fixtures", "--state-dir", "state", "--format", "json")
	cmd.Dir = s.dir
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
	lines := bufio.NewScanner(errs)
	for lines.Scan() {
		if strings.HasPrefix(lines.Text(), "run ") {
			if err := interrupt(cmd); err != nil {
				t.Error(err)
			}
		}
	}
	cmd.Wait()
	if got := cmd.ProcessState.ExitCode(); got != 130 || !strings.Contains(out.String(), `"outcome": "cancelled"`) {
		t.Errorf("exit = %d\n%s", got, out.String())
	}
}

func TestRunCleansUpIfNobodyReadsItsOutput(t *testing.T) {
	s := setup(t, fixture.Default, time.Now())
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	r.Close()
	cmd := exec.Command(binary, "run", "--allow-source-root", "fixtures", "--state-dir", "state")
	cmd.Dir, cmd.Stdout, cmd.Stderr = s.dir, w, w
	cmd.Run()
	w.Close()
	if h := s.exec("history", "--state-dir", "state", "--format", "json"); !strings.Contains(h.stdout, `"state": "passed"`) {
		t.Errorf("%+v", h)
	}
}
