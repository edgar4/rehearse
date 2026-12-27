// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/edgar4/thawtest/internal/planner"
	"github.com/edgar4/thawtest/internal/rooted"
	"github.com/edgar4/thawtest/pkg/plugin"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

// host answers what a plugin asks for during one operation. It gives no more
// than the manifest declares and the config names.
type host struct {
	p         *installed
	runtime   sdk.Runtime
	workspace sdk.Workspace
	images    []string
	sources   []string
	output    string
	denied    atomic.Pointer[spec.Error]
}

func (p *installed) host(w sdk.Workspace, cfg json.RawMessage, output string) (*host, error) {
	if !p.manifest.Permissions.ExecutionScoped {
		return nil, nil
	}
	rt, ok := w.(sdk.Runtime)
	if !ok {
		return nil, spec.NewError(spec.CodeCapabilityUnavailable, "this environment cannot run programs")
	}
	return &host{p: p, runtime: rt, workspace: w, images: planner.Properties(cfg, p.desc.ImageRefs), sources: planner.Properties(cfg, p.desc.SourceRefs), output: output}, nil
}

const (
	codeUnknownMethod = -32601
	codeParams        = -32602
	codeHost          = -32001
)

func (h *host) answer(ctx context.Context, m *plugin.Message) plugin.Message {
	v, err := h.do(ctx, m)
	var b []byte
	if err == nil {
		b, err = json.Marshal(v)
	}
	if err == nil {
		return plugin.Message{ID: m.ID, Result: b}
	}
	e := &plugin.Error{Code: codeHost, Message: "the operation failed", Data: &plugin.ErrorData{Code: spec.CodeAdapterError}}
	if s, ok := errors.AsType[*spec.Error](err); ok {
		e.Message, e.Data.Code = s.Message, s.Code
		if s.Code == spec.CodePolicyDenied {
			h.denied.Store(s)
		}
	} else if errors.Is(err, context.DeadlineExceeded) {
		e.Data.Code = spec.CodeTimeout
	} else if ctx.Err() != nil {
		e.Data.Code = spec.CodeCancelled
	}
	if e.Data.Code == spec.CodeConfigInvalid {
		e.Code = codeParams
	}
	return plugin.Message{ID: m.ID, Error: e}
}

func (h *host) do(ctx context.Context, m *plugin.Message) (any, error) {
	wrong := spec.NewError(spec.CodeConfigInvalid, "the parameters are not valid")
	switch m.Method {
	case plugin.MethodStartService:
		var p plugin.StartServiceParams
		if plugin.Decode(m.Params, &p) != nil {
			return nil, wrong
		}
		if !slices.Contains(h.images, p.Image) {
			return nil, spec.NewError(spec.CodePolicyDenied, "the plugin may only start an image that its config names")
		}
		s := sdk.Service{Name: p.Name, Image: p.Image, Command: p.Command, Env: p.Env, User: p.User, Aliases: p.Aliases}
		for _, f := range p.Files {
			if !h.p.manifest.Permissions.ReadWorkspace {
				return nil, spec.NewError(spec.CodePolicyDenied, "the plugin has no permission to read restored files")
			}
			if !absolute(f.Target) {
				return nil, wrong
			}
			s.Files = append(s.Files, sdk.ServiceFiles{Path: f.Path, Target: f.Target})
		}
		for list, dst := range map[*[]plugin.Scratch]*[]sdk.Scratch{&p.Scratch: &s.Scratch, &p.Disk: &s.Disk} {
			for _, x := range *list {
				if !absolute(x.Target) || x.Bytes < 1 {
					return nil, wrong
				}
				*dst = append(*dst, sdk.Scratch{Target: x.Target, Bytes: x.Bytes})
			}
		}
		return struct{}{}, h.runtime.StartService(ctx, s)
	case plugin.MethodWaitPort:
		var p plugin.WaitPortParams
		if plugin.Decode(m.Params, &p) != nil || !port(p.Port) {
			return nil, wrong
		}
		return struct{}{}, h.runtime.WaitPort(ctx, p.Service, p.Port)
	case plugin.MethodExec:
		var p plugin.ExecParams
		if plugin.Decode(m.Params, &p) != nil || len(p.Command) == 0 {
			return nil, wrong
		}
		req := sdk.ExecRequest{Service: p.Service, Command: p.Command, Env: p.Env, MaxOutput: chunk(p.MaxOutput)}
		if p.Stdin != nil {
			in, err := h.input(ctx, *p.Stdin)
			if err != nil {
				return nil, err
			}
			defer in.Close()
			req.Stdin = in
		}
		r, err := h.runtime.Exec(ctx, req)
		if err == nil && req.Stdin != nil {
			// The end of a compressed input proves that it is intact.
			if _, err := io.Copy(io.Discard, req.Stdin); err != nil {
				return nil, spec.NewError(spec.CodeIntegrityMismatch, "the input cannot be read completely")
			}
		}
		return plugin.ExecResult{ExitCode: r.ExitCode, Stdout: append([]byte{}, r.Stdout...)}, err
	case plugin.MethodExchange:
		var p plugin.ExchangeParams
		if plugin.Decode(m.Params, &p) != nil || !port(p.Port) {
			return nil, wrong
		}
		b, err := h.runtime.Exchange(ctx, p.Service, p.Port, p.Request, chunk(p.MaxResponse))
		return plugin.ExchangeResult{Response: append([]byte{}, b...)}, err
	}
	return nil, spec.NewError(spec.CodeCapabilityUnavailable, "Thawtest has no such method")
}

func port(n int) bool { return n > 0 && n < 1<<16 }

func chunk(n int64) int64 {
	if n < 1 || n > plugin.MaxChunk {
		return plugin.MaxChunk
	}
	return n
}

// absolute accepts only plain paths, because Docker gives a meaning to some
// characters in its arguments.
func absolute(path string) bool {
	rest, ok := strings.CutPrefix(path, "/")
	return ok && sdk.CheckPath(rest) == nil && !strings.ContainsAny(path, ",:=\" ")
}

type input struct {
	io.Reader
	io.Closer
}

func (h *host) input(ctx context.Context, in plugin.Input) (io.ReadCloser, error) {
	given := 0
	for _, s := range []string{in.Artifact, in.File, in.Output, in.Text} {
		if s != "" {
			given++
		}
	}
	if given != 1 {
		return nil, spec.NewError(spec.CodeConfigInvalid, "exactly one input must be named")
	}
	if in.Text != "" {
		return io.NopCloser(strings.NewReader(in.Text)), nil
	}
	f, err := h.open(in)
	if err != nil {
		return nil, err
	}
	r := sdk.ContextReader(ctx, f)
	if in.Gzip {
		if r, err = gzip.NewReader(r); err != nil {
			f.Close()
			return nil, spec.NewError(spec.CodeIntegrityMismatch, "the input is not a gzip file")
		}
	}
	return input{r, f}, nil
}

func (h *host) open(in plugin.Input) (*os.File, error) {
	missing := spec.NewError(spec.CodeReferenceInvalid, "the input does not exist or is not allowed")
	var f *os.File
	var err error
	switch {
	case in.Artifact != "" && slices.Contains(h.sources, in.Artifact):
		f, err = h.workspace.OpenArtifact(in.Artifact)
	case in.File != "" && h.p.manifest.Permissions.ReadWorkspace:
		f, err = h.workspace.Open(in.File)
	case in.Output != "" && h.output != "" && sdk.CheckPath(in.Output) == nil:
		root, rerr := os.OpenRoot(h.output)
		if rerr != nil {
			return nil, rerr
		}
		defer root.Close()
		f, err = rooted.Open(root, strings.Split(in.Output, "/"))
	default:
		return nil, missing
	}
	if err != nil && spec.CodeOf(err) == "" {
		return nil, missing
	}
	return f, err
}
