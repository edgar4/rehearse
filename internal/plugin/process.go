// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/edgar4/thawtest/pkg/plugin"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

const (
	startTimeout = 10 * time.Second
	grace        = 2 * time.Second
	maxProgress  = 10_000
	maxAsked     = 10_000
	maxOpen      = 64
	maxDiagnosis = 64 << 10
)

var errProtocol = spec.NewError(spec.CodePluginProtocolError, "the plugin does not follow the protocol")

type installed struct {
	store    *Store
	manifest *spec.Manifest
	desc     sdk.Descriptor
	program  string
	digest   string
}

func (p *installed) check() error {
	info, err := os.Lstat(p.program)
	if err != nil || !info.Mode().IsRegular() {
		return refuse("the program of the plugin " + p.desc.Name + " is missing")
	}
	f, err := os.Open(p.program)
	if err != nil {
		return refuse("the program of the plugin " + p.desc.Name + " cannot be read")
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil || hex.EncodeToString(h.Sum(nil)) != p.digest {
		return refuse("the program of the plugin " + p.desc.Name + " is not the approved one")
	}
	return nil
}

// environment is all that a plugin inherits. It contains no credentials.
func environment(tmp string) []string {
	env := []string{"LANG=C.UTF-8", "TMPDIR=" + tmp, "TMP=" + tmp, "TEMP=" + tmp}
	if runtime.GOOS != "windows" {
		return append(env, "PATH=/usr/bin:/bin:/usr/sbin:/sbin")
	}
	for _, name := range []string{"SystemRoot", "SystemDrive"} {
		if v, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+v)
		}
	}
	return append(env, "PATH="+filepath.Join(os.Getenv("SystemRoot"), "System32"))
}

type frame struct {
	m   *plugin.Message
	err error
}

// session is one plugin process.
type session struct {
	p        *installed
	runID    string
	cmd      *exec.Cmd
	group    *group
	in       io.WriteCloser
	writing  sync.Mutex
	version  string
	frames   chan frame
	done     chan struct{}
	tmp      string
	next     int
	progress int
	asked    int
	over     bool         // the plugin closed its output
	open     atomic.Int32 // requests of the plugin without a complete answer
	// Diagnostics is what the plugin wrote to standard error. It is shown to
	// adapter authors and never recorded.
	diagnostics *head
}

type head struct {
	b    []byte
	room int
}

func (h *head) Write(b []byte) (int, error) {
	n := min(h.room-len(h.b), len(b))
	h.b = append(h.b, b[:n]...)
	return len(b), nil
}

func (p *installed) start(ctx context.Context, runID string) (*session, error) {
	s, err := p.launch(runID)
	if err != nil {
		return nil, err
	}
	if err := s.handshake(ctx); err != nil {
		s.close()
		return nil, err
	}
	return s, nil
}

func (p *installed) launch(runID string) (*session, error) {
	if err := p.check(); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "thawtest-plugin-")
	if err != nil {
		return nil, spec.NewError(spec.CodeAdapterError, "there is no temporary folder for the plugin")
	}
	s := &session{p: p, runID: runID, tmp: tmp, frames: make(chan frame), done: make(chan struct{}), diagnostics: &head{room: maxDiagnosis}}
	s.cmd = exec.Command(p.program)
	s.cmd.Dir, s.cmd.Env, s.cmd.Stderr = tmp, environment(tmp), s.diagnostics
	s.cmd.WaitDelay = time.Second
	in, err1 := s.cmd.StdinPipe()
	out, err2 := s.cmd.StdoutPipe()
	s.in = in
	if err := errors.Join(err1, err2); err == nil {
		s.group, err = startGroup(s.cmd)
		if err == nil {
			go s.read(out)
			return s, nil
		}
	}
	os.RemoveAll(tmp)
	return nil, spec.NewError(spec.CodeAdapterError, "the plugin could not be started")
}

func (s *session) read(out io.Reader) {
	r := plugin.NewReader(out)
	for {
		m, err := r.Read()
		select {
		case s.frames <- frame{m, err}:
		case <-s.done:
			return
		}
		if err != nil {
			return
		}
	}
}

// close ends the process and everything it started.
func (s *session) close() {
	s.in.Close()
	exited := make(chan struct{})
	go func() {
		s.group.wait(grace)
		close(exited)
	}()
	<-exited
	close(s.done)
	if s.cmd.ProcessState == nil {
		s.group.kill()
		s.cmd.Wait()
	}
	os.RemoveAll(s.tmp)
}

func (s *session) handshake(ctx context.Context) error {
	c, cancel := context.WithTimeout(ctx, startTimeout)
	defer cancel()
	var r plugin.InitializeResult
	offered := s.p.protocols()
	err := s.request(c, plugin.MethodInitialize, "", plugin.InitializeParams{ProtocolVersions: offered, RunID: s.runID, EngineVersion: s.p.store.EngineVersion}, &r)
	m := s.p.manifest
	switch {
	case err != nil && c.Err() != nil && ctx.Err() == nil:
		err = spec.NewError(spec.CodeTimeout, "the plugin did not answer in time after its start")
	case err == nil && (r.ProtocolVersion != offered[0] || r.Name != m.Name || r.Kind != m.Kind || r.Version != m.Version || r.Idempotent != m.Idempotent || !same(r.Capabilities, m.Capabilities)):
		err = spec.NewError(spec.CodePluginProtocolError, "the plugin describes itself differently than its approved manifest")
	}
	s.version = r.ProtocolVersion
	return err
}

// protocols are the versions that the plugin and this program speak, the newest
// first.
func (p *installed) protocols() []string {
	return slices.DeleteFunc(slices.Clone(plugin.ProtocolVersions), func(v string) bool { return !slices.Contains(p.manifest.ProtocolVersions, v) })
}

func (s *session) write(m plugin.Message) error {
	s.writing.Lock()
	defer s.writing.Unlock()
	return plugin.Write(s.in, m)
}

func same(a, b []string) bool {
	a, b = slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b))
	return slices.Equal(a, b)
}

func (s *session) request(ctx context.Context, method, operation string, params, result any) error {
	return s.converseWith(ctx, method, operation, params, result, nil)
}

// converseWith sends one request and waits for its answer. Until then, the
// plugin may ask host for things. When ctx ends, the plugin gets a moment to
// stop by itself.
func (s *session) converseWith(ctx context.Context, method, operation string, params, result any, host *host) (failed error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.next++
	id := "r" + strconv.Itoa(s.next)
	b, err := json.Marshal(params)
	if err != nil {
		return err
	}
	// Writing can block if the plugin does not read.
	sent := make(chan error, 1)
	go func() { sent <- s.write(plugin.Message{ID: &id, Method: method, Params: b}) }()
	busy, stop := context.WithCancel(ctx)
	var asked sync.WaitGroup
	defer func() {
		stop()
		asked.Wait()
		// What a plugin was refused stays a refusal, whatever it says.
		if host != nil && host.denied.Load() != nil {
			failed = host.denied.Load()
		}
	}()
	var late <-chan time.Time
	cancelled := ctx.Done()
	for {
		select {
		case err := <-sent:
			if err != nil {
				return spec.NewError(spec.CodePluginProtocolError, "the plugin stopped reading")
			}
			sent = nil
		case <-cancelled:
			cancelled = nil
			late = time.After(grace)
			if operation != "" && sent == nil {
				b, _ := json.Marshal(plugin.CancelParams{OperationID: operation})
				go s.write(plugin.Message{Method: plugin.NotifyCancel, Params: b})
			}
		case <-late:
			return ctx.Err()
		case f := <-s.frames:
			if f.err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if f.err == io.EOF {
					return spec.NewError(spec.CodePluginProtocolError, "the plugin ended without an answer")
				}
				return errProtocol
			}
			if f.m.Method != "" && f.m.ID != nil && host != nil && s.version != plugin.ProtocolVersion1 {
				if s.asked++; s.asked > maxAsked || s.open.Add(1) > maxOpen {
					return spec.NewError(spec.CodeLimitExceeded, "the plugin sent too many requests")
				}
				asked.Go(func() {
					m := host.answer(busy, f.m)
					// Writing can block if the plugin does not read.
					go func() { s.write(m); s.open.Add(-1) }()
				})
				continue
			}
			if f.m.Method != "" {
				if err := s.notified(f.m, operation); err != nil {
					return err
				}
				continue
			}
			if *f.m.ID != id {
				return errProtocol
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if f.m.Error != nil {
				return s.translate(f.m.Error)
			}
			if f.m.Result.Kind() != jsontext.KindBeginObject || plugin.Decode(f.m.Result, result) != nil {
				return errProtocol
			}
			return nil
		}
	}
}

func (s *session) notified(m *plugin.Message, operation string) error {
	var p plugin.ProgressParams
	if m.ID != nil || m.Method != plugin.NotifyProgress || plugin.Decode(m.Params, &p) != nil || p.OperationID != operation || p.Progress < 0 || p.Progress > 1 {
		return errProtocol
	}
	if s.progress++; s.progress > maxProgress {
		return spec.NewError(spec.CodeLimitExceeded, "the plugin sent too many progress messages")
	}
	return nil
}

// reported lists the codes that a plugin may cause. Others are about this
// program itself.
var reported = map[spec.Code]string{
	spec.CodeConfigInvalid:         "the plugin does not accept its configuration",
	spec.CodeVersionUnsupported:    "the plugin does not support this protocol version",
	spec.CodeCapabilityUnavailable: "the plugin cannot provide what the plan needs",
	spec.CodeSourceChanged:         "the plugin reported that the backup changed while it was being read",
	spec.CodeSourceUnavailable:     "the plugin cannot reach the backup",
	spec.CodeIntegrityMismatch:     "the plugin found damaged data",
	spec.CodeLimitExceeded:         "the plugin would exceed a limit of the plan",
	spec.CodeUnsafePath:            "the plugin found an unsafe path",
	spec.CodeTimeout:               "the plugin reached a time limit",
	spec.CodeAssertionFailed:       "the plugin found that the assertion does not hold",
	spec.CodeEvidenceUnknown:       "the plugin could not determine the result",
	spec.CodeCleanupIncomplete:     "the plugin could not remove everything",
}

// translate keeps only the code. The plugin's own words go to the log on the
// screen, because they could contain anything.
func (s *session) translate(e *plugin.Error) error {
	code := spec.CodeAdapterError
	message := "the plugin reported an error"
	retryable := false
	if e.Data != nil {
		retryable = e.Data.Retryable
		if m, ok := reported[e.Data.Code]; ok {
			code, message = e.Data.Code, m
		}
	}
	s.p.store.Log.Warn("message from a plugin", "plugin", s.p.desc.Name, "message", shorten(e.Message))
	return &spec.Error{Code: code, Message: message, Retryable: retryable}
}

func shorten(s string) string {
	const limit = 300
	r := []rune(s)
	if len(r) > limit {
		return string(r[:limit]) + "..."
	}
	return s
}
