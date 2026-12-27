// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/edgar4/thawtest/internal/workspace"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

type fakeRuntime struct {
	*workspace.Workspace
	mu    sync.Mutex
	calls []string
}

func (f *fakeRuntime) note(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
}

func (f *fakeRuntime) StartService(_ context.Context, s sdk.Service) error {
	b, err := json.Marshal(s)
	f.note("start " + string(b))
	return err
}

func (f *fakeRuntime) WaitPort(_ context.Context, service string, port int) error {
	f.note("wait " + service)
	return nil
}

func (f *fakeRuntime) Exec(ctx context.Context, r sdk.ExecRequest) (sdk.ExecResult, error) {
	if r.Command[0] == "hang" {
		f.note("hang")
		<-ctx.Done()
		return sdk.ExecResult{}, ctx.Err()
	}
	b, err := io.ReadAll(r.Stdin)
	f.note("exec " + string(b))
	return sdk.ExecResult{ExitCode: 3, Stdout: []byte("out\x00")}, err
}

func (f *fakeRuntime) Exchange(_ context.Context, _ string, _ int, request []byte, _ int64) ([]byte, error) {
	f.note("exchange " + string(request))
	return []byte("pong"), nil
}

const image = "db@sha256:0000000000000000000000000000000000000000000000000000000000000000"

func runtimeStep(t *testing.T, log io.Writer, program []byte, edit func(manifest)) sdk.Step {
	t.Helper()
	role := func(r string) any { return map[string]any{"type": "string", "x-thawtest-role": r} }
	plain := map[string]any{"type": "string"}
	m := bad("step", func(m manifest) {
		m["manifestVersion"], m["protocolVersions"], m["executableSha256"] = "2", []string{"2"}, sha(program)
		m["permissions"].(map[string]bool)["executionScoped"] = true
		m["configSchema"] = map[string]any{"type": "object", "properties": map[string]any{
			"image": role("image"), "source": role("source-id"), "secret": role("credential"), "mode": plain, "path": plain, "target": plain}}
	})
	if edit != nil {
		edit(m)
	}
	s := newStore(t, log)
	if _, err := s.Install(write(t, m, program), none, time.Now()); err != nil {
		t.Fatal(err)
	}
	list, problems := s.Adapters()
	if len(list) != 1 {
		t.Fatal(problems)
	}
	return list[0].(sdk.Step)
}

func TestRuntimeOfAPlugin(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "runtime.exe")
	if out, err := exec.Command("go", "build", "-o", path, "./testdata/runtime").CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	program, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	step := runtimeStep(t, &log, program, func(m manifest) {
		p := m["configSchema"].(map[string]any)["properties"].(map[string]any)
		p["key"] = p["secret"]
		delete(p, "secret")
	})
	run := func(step sdk.Step, w sdk.Workspace, timeout time.Duration, cfg map[string]string) error {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		cfg["image"], cfg["source"] = image, "backup"
		b, _ := json.Marshal(cfg)
		return step.Run(ctx, sdk.StepRequest{RunID: "run", Config: b, Workspace: w, Credential: func(name string) ([]byte, error) {
			if name != "vault" {
				return nil, spec.NewError(spec.CodePolicyDenied, "no such credential")
			}
			return []byte("secret"), nil
		}})
	}

	f := &fakeRuntime{Workspace: space(t)}
	if err := run(step, f, 20*time.Second, map[string]string{"mode": "all", "key": "vault"}); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`start {"Name":"db","Image":"` + image + `","Command":["serve"],"Env":{"A":"b"},"User":"","Files":[{"Path":"existing","Target":"/in"}],"Scratch":[{"Target":"/data","Bytes":1048576}],"Disk":[{"Target":"/big","Bytes":2097152}],"Aliases":["db.example.com"]}`,
		"wait db", "exec backup", "exec existing", "exec made here", "exec typed", "exchange ping"}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls = %q", f.calls)
	}
	if b, _ := os.ReadFile(filepath.Join(f.Dir(), "made")); string(b) != "made here" {
		t.Errorf("imported %q", b)
	}
	if err := run(step, &fakeRuntime{Workspace: space(t)}, 20*time.Second, map[string]string{"mode": "parallel"}); err != nil {
		t.Errorf("parallel: %v", err)
	}
	if err := run(step, &fakeRuntime{Workspace: space(t)}, 20*time.Second, map[string]string{"mode": "large"}); spec.CodeOf(err) != spec.CodeLimitExceeded {
		t.Errorf("a request that is too large: %v", err)
	}
	if err := run(step, &fakeRuntime{Workspace: space(t)}, 20*time.Second, map[string]string{"mode": "crowd"}); spec.CodeOf(err) != spec.CodeLimitExceeded {
		t.Errorf("too many requests at the same time: %v", err)
	}
	if err := run(step, f, 20*time.Second, map[string]string{"mode": "all", "key": "other"}); spec.CodeOf(err) != spec.CodePolicyDenied {
		t.Errorf("unknown credential: %v", err)
	}
	if err := run(step, space(t), 20*time.Second, map[string]string{"mode": "all"}); spec.CodeOf(err) != spec.CodeCapabilityUnavailable {
		t.Errorf("without a runtime: %v", err)
	}

	for name, tt := range map[string]struct {
		cfg  map[string]string
		want spec.Code
		log  string
	}{
		"other image":          {map[string]string{"mode": "other-image"}, spec.CodePolicyDenied, "only start an image"},
		"refusal is hidden":    {map[string]string{"mode": "swallow"}, spec.CodePolicyDenied, ""},
		"option in a target":   {map[string]string{"mode": "start", "target": "/in,readonly=false"}, spec.CodeConfigInvalid, ""},
		"relative target":      {map[string]string{"mode": "start", "target": "in"}, spec.CodeConfigInvalid, ""},
		"target upwards":       {map[string]string{"mode": "start", "target": "/a/../b"}, spec.CodeConfigInvalid, ""},
		"other artifact":       {map[string]string{"mode": "artifact"}, spec.CodeAdapterError, "not allowed"},
		"file upwards":         {map[string]string{"mode": "file", "path": "../../etc/hosts"}, spec.CodeUnsafePath, ""},
		"missing file":         {map[string]string{"mode": "file", "path": "none"}, spec.CodeAdapterError, "not exist"},
		"output upwards":       {map[string]string{"mode": "output", "path": "../existing"}, spec.CodeAdapterError, "not allowed"},
		"two inputs":           {map[string]string{"mode": "two"}, spec.CodeConfigInvalid, ""},
		"not a gzip file":      {map[string]string{"mode": "gzip"}, spec.CodeIntegrityMismatch, ""},
		"port that is no port": {map[string]string{"mode": "port"}, spec.CodeConfigInvalid, ""},
	} {
		f := &fakeRuntime{Workspace: space(t)}
		log.Reset()
		if err := run(step, f, 20*time.Second, tt.cfg); spec.CodeOf(err) != tt.want || !strings.Contains(log.String(), tt.log) {
			t.Errorf("%s: %v, want %s\n%s", name, err, tt.want, &log)
		}
		if len(f.calls) != 0 {
			t.Errorf("%s: %q", name, f.calls)
		}
	}

	f = &fakeRuntime{Workspace: space(t)}
	start := time.Now()
	if err := run(step, f, 2*time.Second, map[string]string{"mode": "hang"}); err == nil || time.Since(start) > 10*time.Second || !slices.Equal(f.calls, []string{"hang"}) {
		t.Errorf("hang: %v after %s, %q", err, time.Since(start), f.calls)
	}

	blind := runtimeStep(t, io.Discard, program, func(m manifest) { m["permissions"].(map[string]bool)["readWorkspace"] = false })
	f = &fakeRuntime{Workspace: space(t)}
	for _, cfg := range []map[string]string{{"mode": "file", "path": "existing"}, {"mode": "start", "target": "/in"}} {
		if err := run(blind, f, 20*time.Second, cfg); err == nil || len(f.calls) != 0 {
			t.Errorf("read without permission: %v, %q", err, f.calls)
		}
	}
	powerless := runtimeStep(t, io.Discard, program, func(m manifest) {
		m["permissions"].(map[string]bool)["executionScoped"] = false
		delete(m["configSchema"].(map[string]any)["properties"].(map[string]any), "image")
	})
	if err := run(powerless, f, 20*time.Second, map[string]string{"mode": "hang"}); spec.CodeOf(err) != spec.CodePluginProtocolError || strings.Contains(err.Error(), image) {
		t.Errorf("without permission: %v", err)
	}
}
