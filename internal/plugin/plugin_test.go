// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/edgar4/thawtest/internal/workspace"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

var badProgram []byte

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "thawtest-bad-plugin-")
	if err != nil {
		panic(err)
	}
	path := filepath.Join(dir, "bad.exe")
	if out, err := exec.Command("go", "build", "-o", path, "./testdata/bad").CombinedOutput(); err != nil {
		panic(string(out))
	}
	if badProgram, err = os.ReadFile(path); err != nil {
		panic(err)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type manifest map[string]any

func bad(kind string, edit func(manifest)) manifest {
	m := manifest{
		"manifestVersion": "1", "name": "bad." + kind, "kind": kind, "version": "1", "protocolVersions": []string{"1"},
		"executable": "bad.exe", "executableSha256": sha(badProgram), "platforms": []string{runtime.GOOS + "/" + runtime.GOARCH},
		"capabilities": []string{}, "requiresCapabilities": []string{}, "idempotent": true,
		"configSchema": map[string]any{"type": "object", "properties": map[string]any{"source": map[string]any{"type": "string"}}},
		"permissions":  map[string]bool{"readWorkspace": true, "writeWorkspace": true, "sourceRead": true, "network": false, "executionScoped": false},
	}
	if edit != nil {
		edit(m)
	}
	return m
}

func write(t *testing.T, m manifest, program []byte) string {
	t.Helper()
	dir := t.TempDir()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(os.WriteFile(filepath.Join(dir, "m.json"), b, 0o600), os.WriteFile(filepath.Join(dir, "bad.exe"), program, 0o700)); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "m.json")
}

func none(string) bool { return false }

func newStore(t *testing.T, log io.Writer) *Store {
	return &Store{Dir: filepath.Join(t.TempDir(), "plugins"), EngineVersion: "test", Log: slog.New(slog.NewTextHandler(log, nil))}
}

func install(t *testing.T, m manifest) (*Store, sdk.Adapter, *bytes.Buffer) {
	t.Helper()
	var log bytes.Buffer
	s := newStore(t, &log)
	if _, err := s.Install(write(t, m, badProgram), none, time.Now()); err != nil {
		t.Fatal(err)
	}
	list, problems := s.Adapters()
	if len(list) != 1 || len(problems) != 0 {
		t.Fatalf("adapters %v, problems %v", list, problems)
	}
	return s, list[0], &log
}

func TestInstallRefusals(t *testing.T) {
	t.Parallel()
	change := func(key string, v any) func(manifest) { return func(m manifest) { m[key] = v } }
	schema := func(role string) any {
		return map[string]any{"type": "object", "properties": map[string]any{"x": map[string]any{"type": "string", "x-thawtest-role": role}}}
	}
	for name, tt := range map[string]struct {
		m       manifest
		program []byte
		want    spec.Code
	}{
		"changed program":          {bad("verify", nil), append([]byte("x"), badProgram...), spec.CodePolicyDenied},
		"built-in name":            {bad("verify", change("name", "file.exists")), badProgram, spec.CodePolicyDenied},
		"path upwards":             {bad("verify", change("executable", "../bad.exe")), badProgram, spec.CodeUnsafePath},
		"absolute path":            {bad("verify", change("executable", "/bin/sh")), badProgram, spec.CodeUnsafePath},
		"missing program":          {bad("verify", change("executable", "none")), badProgram, spec.CodeConfigInvalid},
		"other platform":           {bad("verify", change("platforms", []string{"plan9/arm"})), badProgram, spec.CodeCapabilityUnavailable},
		"unknown manifest version": {bad("verify", change("manifestVersion", "3")), badProgram, spec.CodeVersionUnsupported},
		"other protocol":           {bad("verify", change("protocolVersions", []string{"3"})), badProgram, spec.CodeConfigInvalid},
		"new roles in protocol 1":  {bad("step", change("configSchema", schema("credential"))), badProgram, spec.CodeConfigInvalid},
		"image without permission": {bad("step", change("configSchema", schema("image"))), badProgram, spec.CodeConfigInvalid},
		"endpoint without network": {bad("source", change("configSchema", schema("endpoint"))), badProgram, spec.CodeConfigInvalid},
		"runtime in protocol 1":    {bad("step", func(m manifest) { m["permissions"].(map[string]bool)["executionScoped"] = true }), badProgram, spec.CodeCapabilityUnavailable},
		"runtime in a source": {bad("source", func(m manifest) {
			m["manifestVersion"], m["protocolVersions"] = "2", []string{"2"}
			m["permissions"].(map[string]bool)["executionScoped"] = true
		}), badProgram, spec.CodeCapabilityUnavailable},
		"runs programs":       {bad("step", change("requiresCapabilities", []string{sdk.CapExecutionScoped})), badProgram, spec.CodeCapabilityUnavailable},
		"claims isolation":    {bad("environment", change("capabilities", []string{sdk.CapNetworkEgressDeny})), badProgram, spec.CodeCapabilityUnavailable},
		"report kind":         {bad("report", nil), badProgram, spec.CodeConfigInvalid},
		"remote schema":       {bad("verify", change("configSchema", map[string]any{"$ref": "https://example.com/x"})), badProgram, spec.CodeConfigInvalid},
		"unknown role":        {bad("verify", change("configSchema", schema("admin"))), badProgram, spec.CodeConfigInvalid},
		"host path in a step": {bad("step", change("configSchema", schema("host-path"))), badProgram, spec.CodeConfigInvalid},
		"unknown field":       {bad("verify", change("postInstall", "x")), badProgram, spec.CodeConfigInvalid},
	} {
		s := newStore(t, io.Discard)
		_, err := s.Install(write(t, tt.m, tt.program), func(n string) bool { return n == "file.exists" }, time.Now())
		if spec.CodeOf(err) != tt.want {
			t.Errorf("%s: %v, want %s", name, err, tt.want)
		}
		if list, _ := s.Adapters(); len(list) != 0 {
			t.Errorf("%s: it was installed", name)
		}
		if entries, _ := os.ReadDir(s.Dir); len(entries) != 0 {
			t.Errorf("%s: left %v", name, entries)
		}
	}
	if runtime.GOOS != "windows" {
		path := write(t, bad("verify", nil), badProgram)
		program := filepath.Join(filepath.Dir(path), "bad.exe")
		if err := errors.Join(os.Rename(program, program+".real"), os.Symlink(program+".real", program)); err != nil {
			t.Fatal(err)
		}
		if _, err := newStore(t, io.Discard).Install(path, none, time.Now()); spec.CodeOf(err) != spec.CodeUnsafePath {
			t.Errorf("link: %v", err)
		}
	}
}

func TestInstalledPluginsMustStayUnchanged(t *testing.T) {
	t.Parallel()
	s, a, _ := install(t, bad("verify", nil))
	if _, err := s.Install(write(t, bad("verify", nil), badProgram), none, time.Now()); spec.CodeOf(err) != spec.CodePolicyDenied {
		t.Errorf("second installation: %v", err)
	}
	if err := s.Verify([]sdk.Descriptor{a.Describe()}); err != nil {
		t.Error(err)
	}
	dir := filepath.Join(s.Dir, "bad.verify")
	program := filepath.Join(dir, s.program())
	marker := filepath.Join(t.TempDir(), "started")
	os.Remove(program)
	if err := os.WriteFile(program, []byte("#!/bin/sh\ntouch "+marker+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.Verify([]sdk.Descriptor{a.Describe()}); spec.CodeOf(err) != spec.CodePolicyDenied {
		t.Errorf("changed program: %v", err)
	}
	if err := a.(sdk.Check).Verify(context.Background(), sdk.CheckRequest{RunID: "r", Config: json.RawMessage(`{"mode":"good"}`), Workspace: space(t)}); spec.CodeOf(err) != spec.CodePolicyDenied {
		t.Errorf("start of a changed program: %v", err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("the changed program was started")
	}
	b, _ := os.ReadFile(filepath.Join(dir, manifestFile))
	os.WriteFile(filepath.Join(dir, manifestFile), bytes.Replace(b, []byte(`"idempotent":true`), []byte(`"idempotent":false`), 1), 0o600)
	if list, problems := s.Adapters(); len(list) != 0 || len(problems) != 1 {
		t.Errorf("changed manifest: %v, %v", list, problems)
	}
	if err := s.Remove("../plugins"); spec.CodeOf(err) != spec.CodeReferenceInvalid {
		t.Errorf("removing a path: %v", err)
	}
	if err := s.Remove("bad.verify"); err != nil {
		t.Error(err)
	}
}

func space(t *testing.T) *workspace.Workspace {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	w, err := workspace.Create(root, "w", "token", 1<<20, 20)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	for name, create := range map[string]func(string) (io.WriteCloser, error){"existing": w.Create, "backup": w.CreateArtifact} {
		f, err := create(name)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(f, name)
		f.Close()
	}
	return w
}

func TestMisbehavior(t *testing.T) {
	t.Setenv("THAWTEST_SECRET", "x")
	_, a, log := install(t, bad("verify", nil))
	w := space(t)
	verify := func(run, mode, note string, timeout time.Duration) error {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		b, _ := json.Marshal(map[string]string{"mode": mode, "note": note})
		return a.(sdk.Check).Verify(ctx, sdk.CheckRequest{RunID: run, Config: b, Workspace: w})
	}
	for mode, want := range map[string]spec.Code{
		"good": "", "progress": "", "diagnostics": "", "environment": "",
		"exit": spec.CodePluginProtocolError, "garbage": spec.CodePluginProtocolError, "wrong-id": spec.CodePluginProtocolError,
		"unknown-field": spec.CodePluginProtocolError, "repeated-key": spec.CodePluginProtocolError, "contradiction": spec.CodePluginProtocolError,
		"null": spec.CodePluginProtocolError, "huge": spec.CodePluginProtocolError, "deep": spec.CodePluginProtocolError, "request": spec.CodePluginProtocolError,
		"flood": spec.CodeLimitExceeded, "leak": spec.CodeSourceUnavailable, "invented-code": spec.CodeAdapterError,
	} {
		err := verify("run", mode, "", 20*time.Second)
		if spec.CodeOf(err) != want || want == "" && err != nil {
			t.Errorf("%s: %v, want %q", mode, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "canary") {
			t.Errorf("%s: the words of the plugin would be recorded", mode)
		}
	}
	if !strings.Contains(log.String(), "secret-canary") {
		t.Error("the operator does not see the message of the plugin")
	}
	for _, run := range []string{"other-name", "more-rights"} {
		if err := verify(run, "good", "", 20*time.Second); spec.CodeOf(err) != spec.CodePluginProtocolError {
			t.Errorf("%s: %v", run, err)
		}
	}
	for run, mode := range map[string]string{"silent": "good", "run": "hang"} {
		start := time.Now()
		if err := verify(run, mode, "", 200*time.Millisecond); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 8*time.Second {
			t.Errorf("%s: %v after %s", mode, err, time.Since(start))
		}
	}
}

func alive(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	defer p.Release()
	return runtime.GOOS == "windows" || p.Signal(syscall.Signal(0)) == nil
}

func canLink(t *testing.T) bool {
	return os.Symlink("target", filepath.Join(t.TempDir(), "link")) == nil
}

func TestNoProcessSurvives(t *testing.T) {
	t.Parallel()
	_, a, _ := install(t, bad("verify", nil))
	for _, mode := range []string{"child", "child-hang"} {
		note := filepath.Join(t.TempDir(), "pid")
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		b, _ := json.Marshal(map[string]string{"mode": mode, "note": note})
		a.(sdk.Check).Verify(ctx, sdk.CheckRequest{RunID: "run", Config: b, Workspace: space(t)})
		cancel()
		text, err := os.ReadFile(note)
		if err != nil {
			t.Fatal(err)
		}
		pid, err := strconv.Atoi(string(text))
		if err != nil {
			t.Fatal(err)
		}
		gone := false
		for range 50 {
			if !alive(pid) {
				gone = true
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		if !gone {
			t.Errorf("%s: process %s is still there", mode, text)
		}
	}
}

func TestSourceIsCheckedIndependently(t *testing.T) {
	t.Parallel()
	_, a, _ := install(t, bad("source", nil))
	src := a.(sdk.Source)
	w := space(t)
	for mode, want := range map[string]spec.Code{
		"good": "", "short": spec.CodeSourceChanged, "long": spec.CodeSourceChanged, "other": spec.CodeIntegrityMismatch,
		"link": spec.CodeUnsafePath, "nothing": spec.CodePluginProtocolError, "endless": spec.CodeLimitExceeded,
	} {
		if mode == "link" && !canLink(t) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		cfg := json.RawMessage(`{"mode":"fetch-` + mode + `"}`)
		p, err := src.Discover(ctx, sdk.DiscoverRequest{RunID: "run", Config: cfg, MaxBytes: 100})
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = src.Fetch(ctx, sdk.FetchRequest{RunID: "run", Config: cfg, Point: p, Dest: &out, Scratch: w.Scratch})
		if spec.CodeOf(err) != want || mode == "good" && out.String() != "hello" {
			t.Errorf("%s: %v, want %q", mode, err, want)
		}
		cancel()
	}
	if _, err := src.Discover(context.Background(), sdk.DiscoverRequest{RunID: "run", Config: json.RawMessage(`{}`), MaxBytes: 4}); spec.CodeOf(err) != spec.CodeLimitExceeded {
		t.Errorf("too large: %v", err)
	}
}

func TestRecoveryPointOfAPlugin(t *testing.T) {
	t.Parallel()
	target := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for protocol, want := range map[string]string{"1": "", "2": "target:2026-01-02T03:04:05Z"} {
		_, a, _ := install(t, bad("source", func(m manifest) {
			m["manifestVersion"], m["protocolVersions"] = protocol, []string{protocol}
		}))
		discover := func(kind string) (sdk.Point, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			return a.(sdk.Source).Discover(ctx, sdk.DiscoverRequest{RunID: "run", Config: json.RawMessage(`{"mode":"parts","note":"` + kind + `"}`), MaxBytes: 100, Target: &target})
		}
		if protocol == "1" {
			if _, err := discover("log"); spec.CodeOf(err) != spec.CodePluginProtocolError {
				t.Errorf("protocol 1 has no parts: %v", err)
			}
			continue
		}
		if p, err := discover("log"); err != nil || p.ID != want || len(p.Parts) != 1 || p.Parts[0].Type != spec.BackupLog {
			t.Errorf("protocol %s: %+v, %v", protocol, p, err)
		}
		if _, err := discover("large"); spec.CodeOf(err) != spec.CodePluginProtocolError {
			t.Errorf("protocol %s, impossible size: %v", protocol, err)
		}
		if _, err := discover("undated"); spec.CodeOf(err) != spec.CodePluginProtocolError {
			t.Errorf("protocol %s, no time: %v", protocol, err)
		}
		if _, err := discover("differential"); spec.CodeOf(err) != spec.CodePluginProtocolError {
			t.Errorf("protocol %s, unknown type: %v", protocol, err)
		}
	}
}

func TestStepOutputFollowsTheRules(t *testing.T) {
	t.Parallel()
	m := bad("step", func(m manifest) {
		m["configSchema"] = map[string]any{"type": "object", "properties": map[string]any{"source": map[string]any{"type": "string", "x-thawtest-role": "source-id"}}}
	})
	_, a, _ := install(t, m)
	for mode, want := range map[string]spec.Code{
		"good": "", "link": spec.CodeUnsafePath, "name": spec.CodeUnsafePath, "many": spec.CodeLimitExceeded, "over": spec.CodeUnsafePath,
	} {
		if mode == "link" && !canLink(t) || mode == "name" && runtime.GOOS == "windows" {
			continue
		}
		w := space(t)
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		err := a.(sdk.Step).Run(ctx, sdk.StepRequest{RunID: "run", Config: json.RawMessage(`{"mode":"write-` + mode + `","source":"backup"}`), Workspace: w})
		cancel()
		if spec.CodeOf(err) != want {
			t.Errorf("%s: %v, want %q", mode, err, want)
		}
		if mode == "good" {
			b, err := os.ReadFile(filepath.Join(w.Dir(), "new", "folder", "file"))
			if err != nil || string(b) != "backup" {
				t.Errorf("imported %q, %v", b, err)
			}
		}
		if b, _ := os.ReadFile(filepath.Join(w.Dir(), "existing")); string(b) != "existing" {
			t.Errorf("%s: a restored file was changed", mode)
		}
	}
}

func TestSamplesConform(t *testing.T) {
	t.Parallel()
	s := newStore(t, io.Discard)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	all := func(name string, trial Trial) {
		cases, _, err := s.Conform(context.Background(), trial)
		if err != nil || len(cases) < 7 || slices.ContainsFunc(cases, func(o Outcome) bool { return !o.Passed }) {
			t.Errorf("%s: %+v, %v", name, cases, err)
		}
	}
	if _, err := os.Stat("/usr/bin/python3"); err == nil && runtime.GOOS != "windows" {
		all("python", Trial{Manifest: "../../examples/plugins/text-contains/manifest.json", Config: json.RawMessage(`{"path":"a.txt","text":"ell","maxCharacters":100}`), Workspace: dir})
	}
	all("go", Trial{Manifest: buildSample(t), Config: json.RawMessage(`{}`)})

	conform := func(m manifest, config string) []Outcome {
		path := write(t, m, badProgram)
		own := filepath.Join(filepath.Dir(path), "manifest.json") // where the program looks for its name
		if err := os.Rename(path, own); err != nil {
			t.Fatal(err)
		}
		cases, _, err := s.Conform(context.Background(), Trial{Manifest: own, Config: json.RawMessage(config), Workspace: dir})
		if err != nil {
			t.Error(err)
		}
		return cases
	}
	both := bad("verify", func(m manifest) { m["manifestVersion"], m["protocolVersions"] = "2", []string{"1", "2"} })
	cases := conform(both, `{"mode":"good"}`)
	for _, name := range []string{"protocol 1: passes with the sample", "protocol 2: passes with the sample", "protocol 2 or 1: describes itself like the manifest"} {
		if !slices.Contains(cases, Outcome{Case: name, Passed: true}) {
			t.Errorf("%s: %+v", name, cases)
		}
	}
	malformed := func(cases []Outcome) bool {
		return slices.ContainsFunc(cases, func(o Outcome) bool { return strings.HasSuffix(o.Case, "after a malformed line") && o.Passed })
	}
	if !malformed(cases) {
		t.Errorf("a plugin that ends at once: %+v", cases)
	}
	if cases := conform(bad("verify", func(m manifest) { m["name"] = "bad.deaf" }), `{"mode":"good"}`); malformed(cases) {
		t.Errorf("a plugin that ignores the line: %+v", cases)
	}
	both["name"] = "bad.oldest"
	if cases := conform(both, `{"mode":"good"}`); !slices.ContainsFunc(cases, func(o Outcome) bool {
		return o.Case == "protocol 2 or 1: describes itself like the manifest" && !o.Passed
	}) {
		t.Errorf("a plugin that chooses the oldest version: %+v", cases)
	}
	cases, _, err := s.Conform(context.Background(), Trial{Manifest: write(t, bad("verify", nil), badProgram), Config: json.RawMessage(`{"mode":"exit"}`), Workspace: dir})
	if err != nil || !slices.ContainsFunc(cases, func(o Outcome) bool { return !o.Passed }) {
		t.Errorf("a bad plugin conforms: %+v, %v", cases, err)
	}
}

// buildSample compiles the Go sample and completes its manifest.
func buildSample(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	name := "private-folder"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	program := filepath.Join(dir, name)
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
	text = bytes.Replace(text, []byte(`"executable": "private-folder"`), []byte(`"executable": "`+name+`"`), 1)
	path := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(path, bytes.Replace(text, bytes.Repeat([]byte("0"), 64), []byte(sha(b)), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSealing(t *testing.T) {
	path := write(t, bad("verify", func(m manifest) { m["executableSha256"] = strings.Repeat("0", 64) }), badProgram)
	if err := Seal(path); err != nil {
		t.Fatal(err)
	}
	m, _, err := ReadManifest(path)
	if err != nil || m.ExecutableSHA256 != sha(badProgram) {
		t.Errorf("%+v, %v", m, err)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".thawtest-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	if !canLink(t) {
		return
	}
	link := filepath.Join(filepath.Dir(path), "link.json")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if err := Seal(link); err == nil {
		t.Error("a link instead of a manifest was replaced")
	}
	program := filepath.Join(filepath.Dir(path), "bad.exe")
	if err := errors.Join(os.Rename(program, program+"2"), os.Symlink(program+"2", program)); err != nil {
		t.Fatal(err)
	}
	if err := Seal(path); err == nil {
		t.Error("a link was sealed")
	}
}

func TestPluginThatDoesNotEndIsKilled(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"bad.stubborn", "bad.lingering"} {
		_, a, _ := install(t, bad("verify", func(m manifest) { m["name"] = name }))
		x, err := a.(check).launch("run")
		if err != nil {
			t.Fatal(err)
		}
		pid, start := x.cmd.Process.Pid, time.Now()
		if err := x.converse(context.Background(), func(x *session) error { return x.handshake(context.Background()) }); err == nil || time.Since(start) > 20*time.Second {
			t.Errorf("%s: %v after %s", name, err, time.Since(start))
		}
		if runtime.GOOS != "windows" && alive(pid) {
			t.Errorf("%s still runs", name)
		}
	}
}

func TestReinstalledPluginIsNotTheApprovedOne(t *testing.T) {
	t.Parallel()
	m := bad("verify", nil)
	s, a, _ := install(t, m)
	before := a.Describe()
	if err := s.Remove(before.Name); err != nil {
		t.Fatal(err)
	}
	m["configSchema"] = map[string]any{"type": "object", "description": "other permissions"}
	if _, err := s.Install(write(t, m, badProgram), func(string) bool { return false }, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.Verify([]sdk.Descriptor{before}); spec.CodeOf(err) != spec.CodePolicyDenied {
		t.Errorf("a program that knows the old manifest: %v", err)
	}
}

func TestSamplesAreRegularFiles(t *testing.T) {
	dir := t.TempDir()
	if runtime.GOOS == "windows" {
		if err := os.Mkdir(filepath.Join(dir, "pipe"), 0o700); err != nil {
			t.Fatal(err)
		}
	} else if err := exec.Command("mkfifo", filepath.Join(dir, "pipe")).Run(); err != nil {
		t.Fatal(err)
	}
	s := &trialSpace{trial: Trial{Workspace: dir, Artifact: filepath.Join(dir, "pipe")}}
	if _, err := s.Open("pipe"); spec.CodeOf(err) != spec.CodeUnsafePath {
		t.Errorf("workspace: %v", err)
	}
	if _, err := s.OpenArtifact("x"); spec.CodeOf(err) != spec.CodeUnsafePath {
		t.Errorf("artifact: %v", err)
	}
}
