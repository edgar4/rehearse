// SPDX-License-Identifier: Apache-2.0

package docker

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/edgar4/thawtest/pkg/spec"
)

const (
	controlOutput = 4 << 20
	// createTimeout bounds commands that must not be interrupted halfway,
	// because the engine could finish creating something after cleanup.
	createTimeout = time.Minute
)

// engineEnv is all that the docker program gets from our environment.
var engineEnv = []string{"PATH", "HOME", "USERPROFILE", "SystemRoot", "TMPDIR", "TEMP", "XDG_RUNTIME_DIR",
	"DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "DOCKER_CERT_PATH", "DOCKER_TLS_VERIFY"}

var errTooMuchOutput = spec.NewError(spec.CodeLimitExceeded, "a program in the recovery environment printed more than is allowed")

// capped does not embed its buffer, because io.Copy would then use the ReadFrom
// method of the buffer and pass the limit by.
type capped struct {
	buf   bytes.Buffer
	left  int64
	over  bool
	first func()
}

func (c *capped) Write(p []byte) (int, error) {
	if c.first != nil {
		c.first()
	}
	if int64(len(p)) > c.left {
		c.over = true
		return 0, errTooMuchOutput
	}
	c.left -= int64(len(p))
	return c.buf.Write(p)
}

// docker runs the docker program without a shell. The exit code is only
// meaningful if err is nil.
func docker(ctx context.Context, stdin io.Reader, limit int64, args ...string) (stdout []byte, exit int, err error) {
	out, diag, code, err := start(ctx, stdin, &capped{left: limit}, args)
	if err != nil {
		return nil, 0, err
	}
	if code != 0 && args[0] != "exec" {
		return nil, code, explain(diag)
	}
	return out, code, nil
}

func program(ctx context.Context, args []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "docker", args...)
	for _, name := range engineEnv {
		if v, ok := os.LookupEnv(name); ok {
			cmd.Env = append(cmd.Env, name+"="+v)
		}
	}
	cmd.WaitDelay = 5 * time.Second
	detach(cmd)
	return cmd
}

// Missing returns the images that are not on this machine.
func (Environment) Missing(ctx context.Context, images []string) ([]string, error) {
	if _, _, err := Probe(ctx); err != nil {
		return nil, err
	}
	var out []string
	for _, image := range images {
		_, exit, err := docker(ctx, nil, controlOutput, "image", "inspect", image)
		if exit == 0 && err != nil {
			return nil, err
		}
		if exit != 0 {
			out = append(out, image)
		}
	}
	return out, nil
}

// Fetch downloads one image. Its digest makes sure that it is the right one.
func (Environment) Fetch(ctx context.Context, image string, progress io.Writer) error {
	cmd := program(ctx, []string{"pull", image})
	diag := &tail{}
	cmd.Stdout, cmd.Stderr = progress, diag
	err := cmd.Run()
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case strings.Contains(diag.String(), "no matching manifest"):
		return spec.NewError(spec.CodeCapabilityUnavailable, "this image does not exist for the processor of this machine: "+image)
	}
	return spec.NewError(spec.CodeCapabilityUnavailable, "this image could not be downloaded: "+image)
}

func start(ctx context.Context, stdin io.Reader, out *capped, args []string) ([]byte, string, int, error) {
	cmd := program(ctx, args)
	diag := &tail{}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, out, diag
	err := cmd.Run()
	if ctx.Err() != nil {
		return nil, "", 0, ctx.Err()
	}
	if out.over {
		return nil, "", 0, errTooMuchOutput
	}
	if errors.Is(err, exec.ErrNotFound) {
		return nil, "", 0, spec.NewError(spec.CodeCapabilityUnavailable, "the docker program is not installed")
	}
	if _, ok := errors.AsType[*exec.ExitError](err); err != nil && !ok {
		return nil, "", 0, spec.NewError(spec.CodeAdapterError, "the docker program could not be run")
	}
	return out.buf.Bytes(), diag.String(), cmd.ProcessState.ExitCode(), nil
}

// tail keeps the start of the diagnostics and drops the rest.
type tail struct{ b bytes.Buffer }

func (t *tail) Write(p []byte) (int, error) {
	if room := 4096 - t.b.Len(); room > 0 {
		t.b.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

func (t *tail) String() string { return t.b.String() }

// explain maps diagnostics to fixed messages. The text itself is not passed
// on, because it can contain local paths.
func explain(diag string) error {
	d := strings.ToLower(diag)
	switch {
	case strings.Contains(d, "cannot connect"), strings.Contains(d, "failed to connect"), strings.Contains(d, "no such host"):
		return spec.NewError(spec.CodeCapabilityUnavailable, "the Docker engine is not running or cannot be reached")
	case strings.Contains(d, "no such image"):
		return spec.NewError(spec.CodeCapabilityUnavailable, "an image of the plan is not on this machine; pull it by digest before the run")
	case strings.Contains(d, "permission denied"):
		return spec.NewError(spec.CodeCapabilityUnavailable, "this user may not use the Docker engine")
	case strings.Contains(d, "memory"), strings.Contains(d, "cpus"):
		return spec.NewError(spec.CodeCapabilityUnavailable, "the Docker engine does not accept the memory or CPU limit")
	}
	return spec.NewError(spec.CodeAdapterError, "the Docker engine refused a request")
}

// create runs a command that creates something and always waits for it.
func create(ctx context.Context, args ...string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), createTimeout)
	defer cancel()
	out, _, err := docker(c, nil, controlOutput, args...)
	return out, err
}
