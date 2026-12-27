// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"io"
	"io/fs"
	"os"
	"sync"
	"syscall"

	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

// trialSpace answers a plugin without starting anything: every program
// succeeds and prints nothing.
type trialSpace struct {
	trial Trial

	mu       sync.Mutex
	services map[string]bool
}

var (
	_ sdk.Workspace = (*trialSpace)(nil)
	_ sdk.Runtime   = (*trialSpace)(nil)
)

func (s *trialSpace) Open(path string) (*os.File, error) {
	if s.trial.Workspace == "" {
		return nil, fs.ErrNotExist
	}
	root, err := os.OpenRoot(s.trial.Workspace)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return regular(root.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0))
}

func (s *trialSpace) OpenArtifact(string) (*os.File, error)         { return openHost(s.trial.Artifact) }
func (s *trialSpace) Stat(string) (fs.FileInfo, error)              { return nil, fs.ErrNotExist }
func (s *trialSpace) Create(string) (io.WriteCloser, error)         { return nil, fs.ErrPermission }
func (s *trialSpace) Mkdir(string) error                            { return fs.ErrPermission }
func (s *trialSpace) CreateArtifact(string) (io.WriteCloser, error) { return nil, fs.ErrPermission }
func (s *trialSpace) Close() error                                  { return nil }

func (s *trialSpace) known(service string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// A check uses services that steps before it have started.
	if s.services != nil && !s.services[service] {
		return spec.NewError(spec.CodeReferenceInvalid, "a service that was never started is used")
	}
	return nil
}

func (s *trialSpace) StartService(_ context.Context, x sdk.Service) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.services[x.Name] {
		return spec.NewError(spec.CodeConfigInvalid, "two services have the same name")
	}
	if s.services == nil {
		s.services = map[string]bool{}
	}
	s.services[x.Name] = true
	return nil
}

func (s *trialSpace) WaitPort(_ context.Context, service string, _ int) error {
	return s.known(service)
}

func (s *trialSpace) Exec(_ context.Context, req sdk.ExecRequest) (sdk.ExecResult, error) {
	if req.Stdin != nil {
		if _, err := io.Copy(io.Discard, req.Stdin); err != nil {
			return sdk.ExecResult{}, err
		}
	}
	return sdk.ExecResult{}, s.known(req.Service)
}

func (s *trialSpace) Exchange(_ context.Context, service string, _ int, _ []byte, _ int64) ([]byte, error) {
	return nil, s.known(service)
}
