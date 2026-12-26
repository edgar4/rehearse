// SPDX-License-Identifier: Apache-2.0

// Package sdk is the interface between the engine and adapters.
package sdk

import (
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"time"
)

type Kind string

const (
	KindSource      Kind = "source"
	KindEnvironment Kind = "environment"
	KindStep        Kind = "step"
	KindCheck       Kind = "verify"
)

const (
	CapWorkspaceContainment = "workspace.containment"
	CapCleanupOwnership     = "cleanup.ownership"
	CapLimitsBytes          = "limits.bytes"
	CapLimitsFiles          = "limits.files"
	CapExecutionScoped      = "execution.scoped"
	CapNetworkEgressDeny    = "network.egress-deny"
	CapLimitsCPU            = "limits.cpu"
	CapLimitsMemory         = "limits.memory"
)

const (
	CategoryData           = "data"
	CategoryInfrastructure = "infrastructure"
	CategoryApplication    = "application"
)

// Descriptor is the static identity of an installed adapter.
type Descriptor struct {
	Name         string
	Kind         Kind
	Version      string
	Category     string
	Provides     []string
	Requires     []string
	ConfigSchema json.RawMessage

	// These name string properties of the config that the planner must
	// understand without knowing the adapter.
	SourceRefs     []string // IDs of plan sources
	WorkspacePaths []string // paths inside the workspace
	HostPaths      []string // host paths that need approval before reading
	PointTimeKey   string   // property that supplies the recovery point time
}

type Adapter interface {
	Describe() Descriptor
}

// OpenHostFunc opens a regular host file that the operator approved for
// reading. It refuses links and anything outside the approved folders.
type OpenHostFunc func(path string) (*os.File, error)

type Source interface {
	Adapter
	// Discover selects one immutable recovery point without writing anything.
	Discover(ctx context.Context, req DiscoverRequest) (Point, error)
	// Fetch copies exactly that point to req.Dest, or fails.
	Fetch(ctx context.Context, req FetchRequest) error
}

type DiscoverRequest struct {
	Config   json.RawMessage
	Open     OpenHostFunc
	MaxBytes int64
}

type FetchRequest struct {
	Config json.RawMessage
	Open   OpenHostFunc
	Point  Point
	Dest   io.Writer
}

type Point struct {
	ID          string
	RecoveredAt *time.Time
	Provenance  string
	SHA256      string
	SizeBytes   int64
	// Locator pins the content that was seen at discovery.
	Locator string
	// ConsistencyGroup is set only when the source can prove that all points
	// in the group belong to the same moment.
	ConsistencyGroup string
}

type Environment interface {
	Adapter
	Prepare(ctx context.Context, req PrepareRequest) (Workspace, error)
	Inspect(ctx context.Context, id Identity) (Ownership, error)
	// Destroy removes the resource only if Inspect would report OwnershipProven.
	// Destroying an absent resource succeeds.
	Destroy(ctx context.Context, id Identity) error
}

// Executor is implemented only by environments that can run workloads.
type Executor interface {
	Execute(ctx context.Context, req ExecuteRequest) (ExecuteResult, error)
}

type ExecuteRequest struct {
	Workspace string
	Command   []string
}

type ExecuteResult struct {
	ExitCode int
}

// Identity names one resource and carries the proof that a run created it.
type Identity struct {
	RunID string
	Token string
}

type PrepareRequest struct {
	Identity
	Config   json.RawMessage
	MaxBytes int64
	MaxFiles int64
}

type Ownership string

const (
	OwnershipAbsent   Ownership = "absent"
	OwnershipProven   Ownership = "proven"
	OwnershipUnproven Ownership = "unproven"
)

// Workspace gives adapters rooted file access. Every path is relative, uses
// forward slashes and must pass CheckPath. Links are never followed.
type Workspace interface {
	Open(path string) (*os.File, error)
	Stat(path string) (fs.FileInfo, error)
	// Create makes a new file and any missing parent folders. It never
	// overwrites, and writes count against the workspace limits.
	Create(path string) (io.WriteCloser, error)
	Mkdir(path string) error
	OpenArtifact(sourceID string) (*os.File, error)
	CreateArtifact(sourceID string) (io.WriteCloser, error)
	Close() error
}

type Step interface {
	Adapter
	Run(ctx context.Context, req StepRequest) error
}

type StepRequest struct {
	Config    json.RawMessage
	Workspace Workspace
}

type Check interface {
	Adapter
	// Verify returns nil if the assertion holds and an ASSERTION_FAILED error
	// if it does not. Any other error means the check could not be made.
	Verify(ctx context.Context, req CheckRequest) error
}

type CheckRequest struct {
	Config    json.RawMessage
	Workspace Workspace
}

// ContextReader stops reading once ctx is done.
func ContextReader(ctx context.Context, r io.Reader) io.Reader {
	return contextReader{ctx, r}
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
