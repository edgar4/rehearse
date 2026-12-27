// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"sync"

	"github.com/edgar4/thawtest/pkg/spec"
)

// Adapter is an adapter in its own program. Only the functions of its kind
// are needed. Return a *spec.Error to report a specific code; never put file
// contents, secrets or absolute paths into its message.
type Adapter struct {
	Name         string
	Kind         string
	Version      string
	Capabilities []string
	Idempotent   bool

	Validate  func(config json.RawMessage) error
	Preflight func(ctx context.Context, p Params) error

	Discover func(ctx context.Context, p Params) (Point, error)
	Fetch    func(ctx context.Context, p Params) error

	Prepare func(ctx context.Context, p Params) (PrepareResult, error)
	Inspect func(ctx context.Context, p Params) (InspectResult, error)
	Destroy func(ctx context.Context, p Params) error

	Run    func(ctx context.Context, p Params) error
	Verify func(ctx context.Context, p Params) (VerifyResult, error)
}

// Main serves standard input and output and then ends the process.
func (a Adapter) Main() {
	if err := a.Serve(os.Stdin, os.Stdout); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

type server struct {
	Adapter
	mu      sync.Mutex
	out     io.Writer
	cancel  map[string]context.CancelFunc
	version string
	next    int
	waiting map[string]chan *Message
}

func (s *server) send(m Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Write(s.out, m)
}

func (s *server) fail(id string, code int, message string, data *ErrorData) {
	s.send(Message{ID: &id, Error: &Error{Code: code, Message: message, Data: data}})
}

// Serve handles requests until shutdown or the end of the input.
func (a Adapter) Serve(in io.Reader, out io.Writer) error {
	s := &server{Adapter: a, out: out, cancel: map[string]context.CancelFunc{}, waiting: map[string]chan *Message{}}
	ctx, stop := context.WithCancel(context.Background())
	var busy sync.WaitGroup
	defer busy.Wait()
	defer stop()
	r := NewReader(in)
	for {
		m, err := r.Read()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			s.fail("", codeParse, "the message is not valid", nil)
			return err
		}
		if m.ID == nil {
			var p CancelParams
			if m.Method == NotifyCancel && Decode(m.Params, &p) == nil {
				s.mu.Lock()
				if f := s.cancel[p.OperationID]; f != nil {
					f()
				}
				s.mu.Unlock()
			}
			continue
		}
		id := *m.ID
		switch {
		case m.Method == "":
			s.mu.Lock()
			answer := s.waiting[id]
			delete(s.waiting, id)
			s.mu.Unlock()
			if answer == nil {
				s.fail(id, codeInvalid, "a request was expected", nil)
				continue
			}
			answer <- m
		case m.Method == MethodInitialize:
			var p InitializeParams
			at := -1
			if Decode(m.Params, &p) == nil {
				at = slices.IndexFunc(ProtocolVersions, func(v string) bool { return slices.Contains(p.ProtocolVersions, v) })
			}
			if at < 0 {
				s.fail(id, codeInvalid, "this protocol version is not supported", &ErrorData{Code: spec.CodeVersionUnsupported})
				continue
			}
			s.version = ProtocolVersions[at]
			s.result(id, InitializeResult{s.version, a.Name, a.Kind, a.Version, append([]string{}, a.Capabilities...), a.Idempotent})
		case m.Method == MethodShutdown:
			s.result(id, struct{}{})
			return nil
		case s.version == "":
			s.fail(id, codeInvalid, "initialize must come first", nil)
		default:
			var p Params
			if Decode(m.Params, &p) != nil {
				s.fail(id, codeInvalid, "the parameters are not valid", nil)
				continue
			}
			p.runtime = &Runtime{s}
			call := s.method(m.Method)
			if call == nil {
				s.fail(id, codeUnknownMethod, "this adapter has no such method", nil)
				continue
			}
			c, cancel := context.WithCancel(ctx)
			if !p.Deadline.IsZero() {
				c, cancel = context.WithDeadline(ctx, p.Deadline)
			}
			s.mu.Lock()
			s.cancel[p.OperationID] = cancel
			s.mu.Unlock()
			busy.Go(func() {
				defer cancel()
				v, err := call(c, p)
				if err != nil {
					s.fail(id, codeAdapter, message(err), &ErrorData{Code: code(c, err)})
					return
				}
				s.result(id, v)
			})
		}
	}
}

func (s *server) result(id string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		s.fail(id, codeAdapter, "the result cannot be encoded", nil)
		return
	}
	if errors.Is(s.send(Message{ID: &id, Result: b}), errFrame) {
		s.fail(id, codeAdapter, "the result is too large for a message", &ErrorData{Code: spec.CodeLimitExceeded})
	}
}

func message(err error) string {
	if e, ok := errors.AsType[*spec.Error](err); ok {
		return e.Message
	}
	return "the operation failed"
}

func code(ctx context.Context, err error) spec.Code {
	switch {
	case spec.CodeOf(err) != "":
		return spec.CodeOf(err)
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return spec.CodeTimeout
	case ctx.Err() != nil:
		return spec.CodeCancelled
	}
	return spec.CodeAdapterError
}

func (s *server) method(name string) func(context.Context, Params) (any, error) {
	plain := func(f func(context.Context, Params) error) func(context.Context, Params) (any, error) {
		if f == nil {
			return nil
		}
		return func(ctx context.Context, p Params) (any, error) { return struct{}{}, f(ctx, p) }
	}
	switch name {
	case MethodValidate:
		return func(_ context.Context, p Params) (any, error) {
			if s.Validate == nil {
				return struct{}{}, nil
			}
			return struct{}{}, s.Validate(json.RawMessage(p.Config))
		}
	case MethodPreflight:
		return func(ctx context.Context, p Params) (any, error) {
			res := PreflightResult{append([]string{}, s.Capabilities...)}
			if s.Preflight == nil {
				return res, nil
			}
			return res, s.Preflight(ctx, p)
		}
	case MethodDiscover:
		if s.Discover == nil {
			return nil
		}
		return func(ctx context.Context, p Params) (any, error) {
			pt, err := s.Discover(ctx, p)
			if s.version == ProtocolVersion1 {
				pt.Parts = nil
			}
			return pt, err
		}
	case MethodFetch:
		return plain(s.Fetch)
	case MethodPrepare:
		return typed(s.Prepare)
	case MethodInspect:
		return typed(s.Inspect)
	case MethodDestroy:
		return plain(s.Destroy)
	case MethodRun:
		return plain(s.Run)
	case MethodVerify:
		return typed(s.Verify)
	}
	return nil
}

func typed[T any](f func(context.Context, Params) (T, error)) func(context.Context, Params) (any, error) {
	if f == nil {
		return nil
	}
	return func(ctx context.Context, p Params) (any, error) { return f(ctx, p) }
}
