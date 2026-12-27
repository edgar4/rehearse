// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/edgar4/thawtest/pkg/plugin"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

// Trial is what an adapter author wants to try out.
type Trial struct {
	Manifest  string
	Config    json.RawMessage // nil limits the test to the protocol itself
	Workspace string          // folder with sample files for a step or check
	Artifact  string          // sample backup for a step
	// Credential reads a secret that the sample config names.
	Credential func(name string) ([]byte, error)
}

// Outcome is the result of one conformance case.
type Outcome struct {
	Case   string `json:"case"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail,omitempty"`
}

// Conform starts a plugin that is not installed and tests how it behaves. It
// returns the diagnostics of the plugin as well.
func (s *Store) Conform(ctx context.Context, t Trial) ([]Outcome, string, error) {
	m, _, err := ReadManifest(t.Manifest)
	if err != nil {
		return nil, "", err
	}
	d, err := describe(m)
	if err != nil {
		return nil, "", err
	}
	if sdk.CheckPath(m.Executable) != nil {
		return nil, "", spec.NewError(spec.CodeUnsafePath, "the executable must be a relative path below the folder of the manifest")
	}
	program, err := filepath.Abs(filepath.Join(filepath.Dir(t.Manifest), filepath.FromSlash(m.Executable)))
	if err != nil {
		return nil, "", err
	}
	tmp, err := os.MkdirTemp("", "thawtest-conformance-")
	if err != nil {
		return nil, "", err
	}
	defer os.RemoveAll(tmp)
	own := *s
	own.Dir = filepath.Join(tmp, "plugins")
	p := &installed{store: &own, manifest: m, desc: d, program: program, digest: m.ExecutableSHA256}
	if err := p.check(); err != nil {
		return nil, "", err
	}

	var out []Outcome
	var diagnostics strings.Builder
	var offers [][]string
	for _, v := range p.protocols() {
		offers = append(offers, []string{v})
	}
	if len(offers) > 1 {
		offers = append(offers, p.protocols())
	}
	for _, offer := range offers {
		one, m := *p, *m
		m.ProtocolVersions, one.manifest = offer, &m
		t := t
		if len(offer) > 1 || offer[0] == plugin.ProtocolVersion1 && m.Permissions.ExecutionScoped {
			t.Config = nil // Tested already, or it could not ask for anything.
		}
		cases, err := one.conform(ctx, t, tmp, &diagnostics)
		if err != nil {
			return nil, "", err
		}
		for _, c := range cases {
			if len(offers) > 1 {
				c.Case = "protocol " + strings.Join(offer, " or ") + ": " + c.Case
			}
			out = append(out, c)
		}
	}
	return out, diagnostics.String(), nil
}

// conform tests the only protocol version of p.
func (p *installed) conform(ctx context.Context, t Trial, tmp string, diagnostics *strings.Builder) ([]Outcome, error) {
	d := p.desc
	var out []Outcome
	try := func(name string, f func(context.Context, *session) error) {
		c, cancel := context.WithTimeout(ctx, 3*startTimeout)
		defer cancel()
		x, err := p.launch("run-conformance")
		if err == nil {
			err = x.converse(c, func(x *session) error { return f(c, x) })
			diagnostics.Write(x.diagnostics.b)
		}
		o := Outcome{Case: name, Passed: err == nil}
		if err != nil {
			o.Detail = err.Error()
		}
		out = append(out, o)
	}
	hello := func(ctx context.Context, x *session) error { return x.handshake(ctx) }
	try("describes itself like the manifest", hello)
	try("refuses unknown protocol versions", func(ctx context.Context, x *session) error {
		return refused(x.request(ctx, plugin.MethodInitialize, "", plugin.InitializeParams{ProtocolVersions: []string{"0"}, RunID: x.runID}, &plugin.InitializeResult{}))
	})
	try("refuses unknown methods and goes on", func(ctx context.Context, x *session) error {
		if err := hello(ctx, x); err != nil {
			return err
		}
		if err := refused(x.request(ctx, "unknown.method", "op", plugin.Params{OperationID: "op", RunID: x.runID, Deadline: time.Now().Add(time.Minute)}, &struct{}{})); err != nil {
			return err
		}
		return x.request(ctx, plugin.MethodShutdown, "", struct{}{}, &struct{}{})
	})
	for _, bad := range [][2]string{
		{"ends or complains after a malformed line", `{"jsonrpc":`},
		{"ends or complains after a repeated key", `{"jsonrpc":"2.0","jsonrpc":"2.0","id":"x","method":"shutdown"}`},
	} {
		try(bad[0], func(ctx context.Context, x *session) error {
			if err := hello(ctx, x); err != nil {
				return err
			}
			io.WriteString(x.in, bad[1]+"\n")
			select {
			case f := <-x.frames:
				x.over = f.err != nil
				if f.err != nil && f.err != io.EOF || f.m != nil && f.m.Error == nil {
					return errors.New("it answered as if the message were valid")
				}
				return nil
			case <-time.After(startTimeout / 2):
				return errors.New("it did nothing")
			}
		})
	}
	try("ends when its input ends", hello)

	if t.Config == nil {
		return out, nil
	}
	record := func(name string, err error) bool {
		o := Outcome{Case: name, Passed: err == nil}
		if err != nil {
			o.Detail = err.Error()
		}
		out = append(out, o)
		return err == nil
	}
	for _, key := range d.WorkspacePaths {
		if path := p.property(t.Config, key); path != "" {
			if err := sdk.CheckPath(path); err != nil {
				return nil, invalid("the sample has a path in " + key + " that a plan could not have: " + err.Error())
			}
		}
	}
	c, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	switch d.Kind {
	case sdk.KindEnvironment:
		conformEnvironment(c, location{p}, t.Config, record)
	case sdk.KindSource:
		conformSource(c, source{p}, t, tmp, record)
	default:
		conformTask(c, p, t, tmp, record)
	}
	return out, nil
}

// converse also checks that the process ends by itself and leaves no other.
func (s *session) converse(ctx context.Context, f func(*session) error) error {
	err := f(s)
	s.in.Close()
	quick := make(chan struct{})
	go func() {
		if s.over {
			close(quick)
			return
		}
		for {
			select {
			case x := <-s.frames:
				if x.err != nil {
					close(quick)
					return
				}
			case <-ctx.Done():
				return
			}
		}
	}()
	select {
	case <-quick:
	case <-time.After(grace):
		err = errors.Join(err, errors.New("it did not end after its input was closed"))
	}
	if !s.group.wait(grace) {
		err = errors.Join(err, errors.New("it did not end by itself"))
	}
	ended := make(chan struct{})
	go func() { s.cmd.Wait(); close(ended) }()
	select {
	case <-ended:
	case <-time.After(grace):
		err = errors.Join(err, errors.New("another process holds its output open"))
		s.group.kill()
		<-ended
	}
	if !s.group.alone() {
		err = errors.Join(err, errors.New("it left other processes behind"))
	}
	s.group.kill()
	s.close()
	return err
}

func refused(err error) error {
	if err == nil {
		return errors.New("the request was accepted")
	}
	if spec.CodeOf(err) == spec.CodePluginProtocolError || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}

func conformEnvironment(ctx context.Context, e location, config json.RawMessage, record func(string, error) bool) {
	id := sdk.Identity{RunID: "run-conformance", Token: "token-one", Config: config}
	other := id
	other.Token = "token-two"
	expect := func(id sdk.Identity, want sdk.Ownership) error {
		got, err := e.Inspect(ctx, id)
		if err == nil && got != want {
			err = errors.New("ownership is " + string(got) + " instead of " + string(want))
		}
		return err
	}
	record("reports a missing environment as absent", expect(id, sdk.OwnershipAbsent))
	w, err := e.Prepare(ctx, sdk.PrepareRequest{Identity: id, MaxBytes: 1 << 20, MaxFiles: 100})
	if err == nil {
		var f io.WriteCloser
		if f, err = w.Create("folder/file"); err == nil {
			f.Close()
		}
		w.Close()
	}
	if !record("creates a usable private folder", err) {
		return
	}
	record("proves its own environment", expect(id, sdk.OwnershipProven))
	params, err := e.params(other)
	if err == nil {
		params.MaxBytes, params.MaxFiles = 1<<20, 100
		var x *session
		if x, params, err = e.begin(ctx, plugin.MethodPrepare, params); err == nil {
			err = refused(x.request(ctx, plugin.MethodPrepare, plugin.MethodPrepare, params, &plugin.PrepareResult{}))
			x.close()
		}
		if err == nil {
			err = expect(id, sdk.OwnershipProven)
		}
	}
	record("does not hand out an environment twice", err)
	record("does not prove an environment with another token", expect(other, sdk.OwnershipUnproven))
	params, err = e.params(other)
	if err == nil {
		// Whether this is an error or not, nothing may be deleted.
		e.operation(ctx, plugin.MethodDestroy, params, &struct{}{})
		err = expect(id, sdk.OwnershipProven)
	}
	record("keeps an environment that belongs to another run", err)
	record("removes its environment", errors.Join(e.Destroy(ctx, id), expect(id, sdk.OwnershipAbsent)))
	if params, err = e.params(id); err == nil {
		err = e.operation(ctx, plugin.MethodDestroy, params, &struct{}{})
	}
	record("accepts removing it twice", err)
}

func openHost(path string) (*os.File, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	return regular(os.OpenFile(abs, os.O_RDONLY|syscall.O_NONBLOCK, 0))
}

// regular refuses anything whose reading could wait forever.
func regular(f *os.File, err error) (*os.File, error) {
	if err != nil {
		return nil, err
	}
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		f.Close()
		return nil, spec.NewError(spec.CodeUnsafePath, "only regular files can be read")
	}
	return f, nil
}

func conformSource(ctx context.Context, s source, t Trial, tmp string, record func(string, error) bool) {
	const limit = 1 << 30
	req := sdk.DiscoverRequest{RunID: "run-conformance", Config: t.Config, Open: openHost, MaxBytes: limit, Credential: t.Credential}
	first, err := s.Discover(ctx, req)
	if !record("finds a backup", err) {
		return
	}
	second, err := s.Discover(ctx, req)
	if err == nil && (first.ID != second.ID || first.Locator != second.Locator || first.SHA256 != second.SHA256) {
		err = errors.New("two searches found different backups")
	}
	record("finds the same backup again", err)
	scratch := func() (string, error) { return os.MkdirTemp(tmp, "fetch-") }
	record("copies the backup that it announced", s.Fetch(ctx, sdk.FetchRequest{RunID: req.RunID, Config: t.Config, Open: openHost, Point: first, Dest: io.Discard, Scratch: scratch, Credential: t.Credential}))
}

func conformTask(ctx context.Context, p *installed, t Trial, tmp string, record func(string, error) bool) {
	params := plugin.Params{RunID: "run-conformance", Config: config(t.Config), MaxBytes: 1 << 30, MaxFiles: 10_000, Artifacts: map[string]string{}}
	var err error
	if p.manifest.Permissions.ReadWorkspace {
		if params.Workspace, err = filepath.Abs(t.Workspace); err != nil || t.Workspace == "" {
			record("runs with the sample", errors.New("a sample workspace is needed"))
			return
		}
	}
	space := &trialSpace{trial: t}
	if p.desc.Kind == sdk.KindCheck {
		h, err := p.host(space, t.Config, "")
		var r plugin.VerifyResult
		if err == nil {
			if err = p.operationWith(ctx, plugin.MethodVerify, params, &r, h); err == nil {
				err = p.verdict(r)
			}
		}
		if h != nil {
			// Without a real service, the assertion itself cannot be judged.
			if r.Status == "failed" && r.Code != spec.CodePluginProtocolError && spec.CodeOf(err) == r.Code {
				err = nil
			}
			record("reaches a result", err)
			return
		}
		record("passes with the sample", err)
		return
	}
	if params.Credentials, err = p.credentials(t.Config, t.Credential); err != nil {
		record("runs with the sample", err)
		return
	}
	artifact, err := filepath.Abs(t.Artifact)
	if err != nil {
		record("runs with the sample", err)
		return
	}
	for _, key := range p.desc.SourceRefs {
		if id := p.property(t.Config, key); id != "" {
			params.Artifacts[id] = artifact
		}
	}
	if p.manifest.Permissions.WriteWorkspace {
		if params.Output, err = os.MkdirTemp(tmp, "output-"); err != nil {
			record("runs with the sample", err)
			return
		}
	}
	h, err := p.host(space, t.Config, params.Output)
	if err == nil {
		err = p.operationWith(ctx, plugin.MethodRun, params, &struct{}{}, h)
	}
	record("runs with the sample", err)
}
