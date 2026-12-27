// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/edgar4/thawtest/pkg/spec"
)

// Runtime uses the isolated environment of the run. It needs protocol 2, the
// permission executionScoped, and an environment that can run programs.
type Runtime struct{ s *server }

// Runtime is available during Run and Verify.
func (p Params) Runtime() *Runtime { return p.runtime }

// StartService starts a container.
func (r *Runtime) StartService(ctx context.Context, p StartServiceParams) error {
	return r.call(ctx, MethodStartService, p, &struct{}{})
}

// WaitPort returns once a service accepts TCP connections.
func (r *Runtime) WaitPort(ctx context.Context, service string, port int) error {
	return r.call(ctx, MethodWaitPort, WaitPortParams{service, port}, &struct{}{})
}

// Exec runs a program in a running service, without a shell. A program that
// ends with another exit code than 0 is not an error.
func (r *Runtime) Exec(ctx context.Context, p ExecParams) (ExecResult, error) {
	var res ExecResult
	return res, r.call(ctx, MethodExec, p, &res)
}

// Exchange sends bytes to a TCP port of a service and returns the answer.
func (r *Runtime) Exchange(ctx context.Context, p ExchangeParams) ([]byte, error) {
	var res ExchangeResult
	err := r.call(ctx, MethodExchange, p, &res)
	return res.Response, err
}

func (r *Runtime) call(ctx context.Context, method string, params, result any) error {
	if r == nil || r.s.version == ProtocolVersion1 {
		return spec.NewError(spec.CodeCapabilityUnavailable, "the recovery environment needs protocol version 2")
	}
	b, err := json.Marshal(params)
	if err != nil {
		return err
	}
	answer := make(chan *Message, 1)
	r.s.mu.Lock()
	r.s.next++
	id := "p" + strconv.Itoa(r.s.next)
	r.s.waiting[id] = answer
	r.s.mu.Unlock()
	if err := r.s.send(Message{ID: &id, Method: method, Params: b}); err != nil {
		r.s.mu.Lock()
		delete(r.s.waiting, id)
		r.s.mu.Unlock()
		return spec.NewError(spec.CodeLimitExceeded, "the request cannot be sent; a message has at most 1 MiB")
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case m := <-answer:
		if m.Error != nil {
			code := spec.CodeAdapterError
			if m.Error.Data != nil {
				code = m.Error.Data.Code
			}
			return spec.NewError(code, m.Error.Message)
		}
		return Decode(m.Result, result)
	}
}
