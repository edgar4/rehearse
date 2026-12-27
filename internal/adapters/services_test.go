// SPDX-License-Identifier: Apache-2.0

package adapters

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

type fakeRuntime struct {
	sdk.Workspace
	answer   string
	result   sdk.ExecResult
	services []sdk.Service
	commands [][]string
	input    []byte
	request  string
	lazy     bool // ignores the standard input
}

func (f *fakeRuntime) StartService(_ context.Context, s sdk.Service) error {
	f.services = append(f.services, s)
	return nil
}
func (f *fakeRuntime) WaitPort(context.Context, string, int) error { return nil }
func (f *fakeRuntime) Exec(_ context.Context, r sdk.ExecRequest) (sdk.ExecResult, error) {
	f.commands = append(f.commands, r.Command)
	if r.Stdin != nil && !f.lazy {
		f.input, _ = io.ReadAll(r.Stdin)
	}
	return f.result, nil
}
func (f *fakeRuntime) Exchange(_ context.Context, _ string, _ int, request []byte, _ int64) ([]byte, error) {
	f.request = string(request)
	return []byte(f.answer), nil
}

func verify(c sdk.Check, w sdk.Workspace, config string) error {
	return c.Verify(context.Background(), sdk.CheckRequest{Config: json.RawMessage(config), Workspace: w})
}

func TestHTTPChecks(t *testing.T) {
	ok := func(body string) string { return "HTTP/1.1 200 OK\r\nConnection: close\r\n\r\n" + body }
	const base = `{"service": "web", "port": 80, "path": "/x?y=1", "expectedStatus": 200`
	for name, tt := range map[string]struct {
		check          sdk.Check
		answer, config string
		want           spec.Code
	}{
		"status":           {HTTPStatus{}, ok(""), base + `}`, ""},
		"redirect":         {HTTPStatus{}, "HTTP/1.1 302 Found\r\nLocation: http://example.com/\r\n\r\n", base + `}`, spec.CodeAssertionFailed},
		"not HTTP":         {HTTPStatus{}, "SSH-2.0", base + `}`, spec.CodeAssertionFailed},
		"no answer":        {HTTPStatus{}, "", base + `}`, spec.CodeAssertionFailed},
		"cut off":          {HTTPStatus{}, "HTTP/1.1 200 OK\r\nContent-Length: 9\r\n\r\nabc", base + `}`, spec.CodeAssertionFailed},
		"value":            {HTTPJSON{}, ok(`{"a": [1, {"b/c": true}]}`), base + `, "pointer": "/a/1/b~1c", "expected": true}`, ""},
		"number":           {HTTPJSON{}, ok(`{"a": 1.0}`), base + `, "pointer": "/a", "expected": 1}`, ""},
		"text is not true": {HTTPJSON{}, ok(`{"a": "true"}`), base + `, "pointer": "/a", "expected": true}`, spec.CodeAssertionFailed},
		"missing value":    {HTTPJSON{}, ok(`{"a": null}`), base + `, "pointer": "/b", "expected": null}`, spec.CodeAssertionFailed},
		"present null":     {HTTPJSON{}, ok(`{"a": null}`), base + `, "pointer": "/a", "expected": null}`, ""},
		"bad index":        {HTTPJSON{}, ok(`[1]`), base + `, "pointer": "/01", "expected": 1}`, spec.CodeAssertionFailed},
		"not JSON":         {HTTPJSON{}, ok(`<p>`), base + `, "pointer": "", "expected": 1}`, spec.CodeAssertionFailed},
	} {
		f := &fakeRuntime{answer: tt.answer}
		if err := verify(tt.check, f, tt.config); spec.CodeOf(err) != tt.want {
			t.Errorf("%s: %v, want %q", name, err, tt.want)
		}
		if !strings.HasPrefix(f.request, "GET /x?y=1 HTTP/1.1\r\nHost: web:80\r\n") {
			t.Errorf("%s: request %q", name, f.request)
		}
	}
}

func TestSQLQuery(t *testing.T) {
	const config = `{"service": "db", "database": "app", "query": "SELECT 1;\n", "expected": "1"}`
	f := &fakeRuntime{result: sdk.ExecResult{Stdout: []byte("1\n")}}
	if err := verify(SQLQuery{}, f, config); err != nil {
		t.Error(err)
	}
	if c := f.commands[0]; !slices.Contains(c, reader) || c[len(c)-1] != "COPY (SELECT 1\n) TO STDOUT" {
		t.Errorf("command %q", c)
	}
	for _, r := range []sdk.ExecResult{{Stdout: []byte("2\n")}, {Stdout: []byte("1\n1\n")}, {ExitCode: 1, Stdout: []byte("1\n")}} {
		if err := verify(SQLQuery{}, &fakeRuntime{result: r}, config); spec.CodeOf(err) != spec.CodeAssertionFailed {
			t.Errorf("%+v: %v", r, err)
		}
	}
	empty := strings.Replace(config, `"expected": "1"`, `"expected": ""`, 1)
	for _, a := range []sdk.Check{SQLQuery{}, MySQLQuery{}} {
		if err := verify(a, &fakeRuntime{result: sdk.ExecResult{Stdout: []byte("\n")}}, empty); err != nil {
			t.Errorf("an empty value: %v", err)
		}
		if err := verify(a, &fakeRuntime{}, empty); spec.CodeOf(err) != spec.CodeAssertionFailed {
			t.Errorf("no row: %v", err)
		}
	}
}

func TestPostgresRestore(t *testing.T) {
	_, w := space(t, 1<<20, 10)
	var zipped bytes.Buffer
	z := gzip.NewWriter(&zipped)
	z.Write([]byte("SELECT 1;"))
	z.Close()
	for name, content := range map[string][]byte{"good.gz": zipped.Bytes(), "cut.gz": zipped.Bytes()[:zipped.Len()-6], "plain": []byte("SELECT 1;")} {
		out, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		out.Write(content)
		out.Close()
	}
	run := func(f *fakeRuntime, file, format string) error {
		f.Workspace = w
		return PostgresRestore{}.Run(context.Background(), sdk.StepRequest{Workspace: f,
			Config: json.RawMessage(`{"image": "i", "service": "db", "database": "app", "file": "` + file + `", "format": "` + format + `", "storageBytes": 1}`)})
	}
	f := &fakeRuntime{}
	if err := run(f, "good.gz", "sql.gz"); err != nil || string(f.input) != "SELECT 1;" || len(f.commands) != 2 || f.services[0].User != "postgres" {
		t.Errorf("%v, input %q, commands %q", err, f.input, f.commands)
	}
	f = &fakeRuntime{}
	out, err := w.Create("owned")
	if err != nil {
		t.Fatal(err)
	}
	out.Write([]byte("ALTER TABLE t OWNER TO shop;\nGRANT SELECT ON t TO \"Read Only\";\n"))
	out.Close()
	if err := run(f, "owned", "sql"); err != nil || len(f.commands) != 3 || f.commands[0][len(f.commands[0])-1] != `CREATE ROLE "shop"; CREATE ROLE "Read Only"` {
		t.Errorf("%v, commands %q", err, f.commands)
	}
	if out, err = w.Create("extended"); err != nil {
		t.Fatal(err)
	}
	out.Write([]byte("CREATE EXTENSION IF NOT EXISTS postgis WITH SCHEMA public;\n"))
	out.Close()
	f = &fakeRuntime{}
	if err := run(f, "extended", "sql"); err != nil || len(f.commands) != 3 || !strings.Contains(f.commands[0][2], "--template template0") {
		t.Errorf("%v, commands %q", err, f.commands)
	}
	for name, tt := range map[string]struct {
		f            *fakeRuntime
		file, format string
		want         spec.Code
	}{
		"missing dump": {&fakeRuntime{}, "none", "sql", spec.CodeAssertionFailed},
		"cut off":      {&fakeRuntime{}, "cut.gz", "sql.gz", spec.CodeIntegrityMismatch},
		"not gzip":     {&fakeRuntime{}, "plain", "sql.gz", spec.CodeIntegrityMismatch},
		"rejected":     {&fakeRuntime{result: sdk.ExecResult{ExitCode: 3}}, "plain", "sql", spec.CodeIntegrityMismatch},
		"no database":  {&fakeRuntime{result: sdk.ExecResult{ExitCode: 3}}, "extended", "sql", spec.CodeAdapterError},
	} {
		if err := run(tt.f, tt.file, tt.format); spec.CodeOf(err) != tt.want {
			t.Errorf("%s: %v, want %s", name, err, tt.want)
		}
	}
	if err := (PostgresRestore{}).Run(context.Background(), sdk.StepRequest{Workspace: w, Config: json.RawMessage(`{}`)}); spec.CodeOf(err) != spec.CodeCapabilityUnavailable {
		t.Errorf("inert environment: %v", err)
	}
}

func TestMySQLRestoreAndQuery(t *testing.T) {
	_, w := space(t, 1<<20, 10)
	out, err := w.CreateArtifact("backup")
	if err != nil {
		t.Fatal(err)
	}
	out.Write([]byte("SELECT 1;"))
	out.Close()
	run := func(f *fakeRuntime, extra string) error {
		f.Workspace = w
		return MySQLRestore{}.Run(context.Background(), sdk.StepRequest{Workspace: f,
			Config: json.RawMessage(`{"image": "i", "service": "db", "database": "app", "source": "backup", "format": "sql", "storageBytes": 7` + extra + `}`)})
	}
	f := &fakeRuntime{}
	if err := run(f, ""); err != nil || string(f.input) != "SELECT 1;" || len(f.commands) != 2 || f.services[0].User != "mysql" || len(f.services[0].Scratch) != 3 || f.services[0].Disk != nil {
		t.Errorf("%v, input %q, commands %q, service %+v", err, f.input, f.commands, f.services)
	}
	f = &fakeRuntime{}
	if err := run(f, `, "storage": "disk"`); err != nil || len(f.services[0].Scratch) != 2 || !slices.Equal(f.services[0].Disk, []sdk.Scratch{{Target: "/var/lib/mysql", Bytes: 7}}) {
		t.Errorf("%v, service %+v", err, f.services)
	}
	if err := run(&fakeRuntime{result: sdk.ExecResult{ExitCode: 1}}, ""); spec.CodeOf(err) != spec.CodeIntegrityMismatch {
		t.Errorf("rejected: %v", err)
	}
	const query = `{"service": "db", "database": "app", "query": "SELECT 1", "expected": "1"}`
	f = &fakeRuntime{result: sdk.ExecResult{Stdout: []byte("1\n")}}
	if err := verify(MySQLQuery{}, f, query); err != nil || !slices.Contains(f.commands[0], "--user="+reader) {
		t.Errorf("%v, command %q", err, f.commands)
	}
	if err := verify(MySQLQuery{}, &fakeRuntime{result: sdk.ExecResult{Stdout: []byte("2\n")}}, query); spec.CodeOf(err) != spec.CodeAssertionFailed {
		t.Error(err)
	}
}

func TestContainerExec(t *testing.T) {
	_, w := space(t, 1<<20, 10)
	out, err := w.Create("in")
	if err != nil {
		t.Fatal(err)
	}
	out.Write([]byte("data"))
	out.Close()
	run := func(f *fakeRuntime, config string) error {
		f.Workspace = w
		return ContainerExec{}.Run(context.Background(), sdk.StepRequest{Workspace: f, Config: json.RawMessage(`{"service": "x", "command": ["load"]` + config + `}`)})
	}
	f := &fakeRuntime{result: sdk.ExecResult{Stdout: []byte("done")}}
	if err := run(f, `, "file": "in", "output": "out/x"`); err != nil || string(f.input) != "data" {
		t.Errorf("%v, input %q", err, f.input)
	}
	got, err := w.Open("out/x")
	if err != nil {
		t.Fatal(err)
	}
	defer got.Close()
	if b, _ := io.ReadAll(got); string(b) != "done" {
		t.Errorf("output %q", b)
	}
	cut, err := w.CreateArtifact("cut")
	if err != nil {
		t.Fatal(err)
	}
	zipped := regzip(t, []byte("data"))
	cut.Write(zipped[:len(zipped)-4])
	cut.Close()
	if err := run(&fakeRuntime{lazy: true}, `, "source": "cut", "gzip": true`); spec.CodeOf(err) != spec.CodeIntegrityMismatch {
		t.Errorf("a program that ignores its damaged input: %v", err)
	}
	for name, tt := range map[string]struct {
		exit   int
		config string
		want   spec.Code
	}{
		"exit code":     {2, ``, spec.CodeAdapterError},
		"missing input": {0, `, "file": "none"`, spec.CodeAssertionFailed},
		"not gzip":      {0, `, "file": "in", "gzip": true`, spec.CodeIntegrityMismatch},
		"twice":         {0, `, "output": "in"`, spec.CodeUnsafePath},
	} {
		if err := run(&fakeRuntime{result: sdk.ExecResult{ExitCode: tt.exit}}, tt.config); spec.CodeOf(err) != tt.want {
			t.Errorf("%s: %v, want %s", name, err, tt.want)
		}
	}
}

type slowStart struct {
	fakeRuntime
	tries int
}

func (s *slowStart) Exchange(ctx context.Context, service string, port int, request []byte, limit int64) ([]byte, error) {
	if s.tries++; s.tries < 3 {
		return []byte("HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\n\r\n"), nil
	}
	return s.fakeRuntime.Exchange(ctx, service, port, request, limit)
}

func TestContainerStartWaitsForItsReadyPath(t *testing.T) {
	f := &slowStart{fakeRuntime: fakeRuntime{answer: "HTTP/1.1 204 No Content\r\n\r\n"}}
	err := ContainerStart{}.Run(context.Background(), sdk.StepRequest{Workspace: f, Config: json.RawMessage(`{"image": "i", "service": "web", "port": 80, "readyPath": "/up", "user": "app", "aliases": ["a.example.com"], "scratchBytes": 1}`)})
	if err != nil || f.tries != 3 || f.services[0].User != "app" || !slices.Equal(f.services[0].Aliases, []string{"a.example.com"}) || !strings.HasPrefix(f.request, "GET /up ") {
		t.Errorf("%v after %d tries, %+v", err, f.tries, f.services)
	}
}
