// SPDX-License-Identifier: Apache-2.0

// Package sdk is the interface between the engine and adapters.
//
// An adapter is one of four kinds: Source, Environment, Step or Check. The
// engine calls them in this order, and each call at most once per run unless
// its documentation says otherwise:
//
//	Describe                       at any time, also without a run
//	Source.Discover                for every source, before anything is written
//	Environment.Prepare            once
//	Source.Fetch                   for every source
//	Step.Run, Check.Verify         as their dependencies allow
//	Environment.Inspect, Destroy   once, and again by thawtest cleanup
//
// These rules hold for every call that has a context:
//
//   - It returns soon after ctx is done. Its deadline is the timeout of the
//     task or of the run, whichever is earlier.
//   - It starts no program on the host, and leaves nothing running or open.
//   - It returns a *spec.Error with a fixed code where one fits. Any other
//     error becomes ADAPTER_ERROR, and its text is not reported.
//   - Messages contain no secrets, restored data or absolute paths.
//   - Nothing is retried. A failed or interrupted call can have had an effect,
//     which only Destroy removes.
//
// Calls for different tasks may come from different goroutines, so an adapter
// keeps no state between them.
package sdk

import (
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"time"

	"github.com/edgar4/thawtest/pkg/spec"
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
	WorkspacePaths []string // paths inside the workspace; optional ones may be empty
	HostPaths      []string // host paths that need approval before reading
	ManifestSHA256 string   // of a plugin
	EndpointKeys   []string // servers that need approval before contact
	CredentialKeys []string // names of credentials that the operator supplies
	PointTimeKey   string   // property that supplies the recovery point time
	ImageRefs      []string // container images, which the operator must trust

	// DedicatedHost means that the operator must confirm that this machine is
	// set aside for recovery tests.
	DedicatedHost bool

	// Deprecated says why the adapter should be replaced. Plans that use it get
	// a warning.
	Deprecated string

	// SHA256 is the approved digest of an adapter that is its own program. It
	// is empty for adapters inside this program.
	SHA256 string
}

type Adapter interface {
	// Describe has no side effects and always returns the same.
	Describe() Descriptor
}

// OpenHostFunc opens a regular host file that the operator approved for
// reading. It refuses links and anything outside the approved folders.
type OpenHostFunc func(path string) (*os.File, error)

// Source finds a backup and copies it. It never changes the place that it reads.
type Source interface {
	Adapter
	// Discover selects one immutable recovery point without writing anything.
	// It reports a time only if the backup or its catalog states one.
	Discover(ctx context.Context, req DiscoverRequest) (Point, error)
	// Fetch copies exactly that point to req.Dest, or fails with
	// SOURCE_CHANGED if it is no longer the same.
	Fetch(ctx context.Context, req FetchRequest) error
}

type DiscoverRequest struct {
	RunID    string
	Config   json.RawMessage
	Open     OpenHostFunc
	MaxBytes int64
	// Credential returns a secret that the operator supplied under this name.
	Credential func(name string) ([]byte, error)
	// Target asks for the newest point that is not after it. A source that has
	// only one point ignores it, and the engine refuses a point that is newer
	// or has no time.
	Target *time.Time
}

type FetchRequest struct {
	RunID  string
	Config json.RawMessage
	Open   OpenHostFunc
	Point  Point
	Dest   io.Writer
	// Scratch makes an empty folder that is removed with the workspace.
	Scratch    func() (string, error)
	Credential func(name string) ([]byte, error)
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
	// Parts are the backups and logs that lead to this point, oldest first.
	Parts []spec.PointPart
}

// Environment makes the place in which a run restores. It claims in Provides
// only what it enforces itself.
type Environment interface {
	Adapter
	// Prepare creates something new and empty that carries the token of the
	// identity, or leaves only what Destroy can find by it.
	Prepare(ctx context.Context, req PrepareRequest) (Workspace, error)
	// Inspect tells whether the resource exists and carries the token. It
	// changes nothing.
	Inspect(ctx context.Context, id Identity) (Ownership, error)
	// Destroy removes the resource only if Inspect would report OwnershipProven.
	// Destroying an absent resource succeeds.
	Destroy(ctx context.Context, id Identity) error
}

// Runtime is implemented by workspaces that can also run workloads. It is the
// only way to start a program: adapters must never start one on the host.
type Runtime interface {
	// StartService runs a long-lived container that other services can reach
	// by its name.
	StartService(ctx context.Context, s Service) error
	// WaitPort returns once a service accepts TCP connections, and fails if the
	// service stops or ctx ends first.
	WaitPort(ctx context.Context, service string, port int) error
	// Exec runs a command inside a running service, without a shell.
	Exec(ctx context.Context, req ExecRequest) (ExecResult, error)
	// Exchange sends bytes to a TCP port of a service and returns the answer.
	Exchange(ctx context.Context, service string, port int, request []byte, maxResponse int64) ([]byte, error)
}

type Service struct {
	Name    string
	Image   string // pinned as name@sha256:digest
	Command []string
	Env     map[string]string
	User    string
	// Files are copied from the workspace and mounted read-only.
	Files []ServiceFiles
	// Scratch are writable in-memory folders; everything else is read-only.
	Scratch []Scratch
	// Disk are writable folders on disk. Their size counts against the limits
	// of the workspace, and a service that exceeds it is stopped.
	Disk []Scratch
	// Aliases are further names under which other services reach this one, such
	// as the host name of an external system that it stands in for.
	Aliases []string
}

type ServiceFiles struct {
	Path   string // in the workspace
	Target string // absolute path in the container
}

type Scratch struct {
	Target string
	Bytes  int64
}

type ExecRequest struct {
	Service   string
	Command   []string
	Env       map[string]string
	Stdin     io.Reader
	MaxOutput int64
}

type ExecResult struct {
	ExitCode int
	Stdout   []byte
}

// Identity names one resource and carries the proof that a run created it.
type Identity struct {
	RunID  string
	Token  string
	Config json.RawMessage
}

type PrepareRequest struct {
	Identity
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

// LocalWorkspace is implemented by workspaces that are a folder on this
// machine. Adapters in other programs need it, because they get real paths.
type LocalWorkspace interface {
	// Dir is the folder with the restored files.
	Dir() string
	// Scratch makes an empty folder outside the restored files.
	Scratch() (string, error)
	// Import copies everything below a scratch folder into the workspace, with
	// the same rules and limits as Create.
	Import(ctx context.Context, scratch string) error
	// Remaining tells how much may still be written.
	Remaining() (bytes, files int64)
}

// Step changes the workspace or the running services.
type Step interface {
	Adapter
	// Run returns nil only when its effect is complete, so that a dependent
	// task can rely on it.
	Run(ctx context.Context, req StepRequest) error
}

type StepRequest struct {
	RunID     string
	Config    json.RawMessage
	Workspace Workspace
	// Credential returns a secret that the operator supplied under this name.
	Credential func(name string) ([]byte, error)
}

// Check observes and changes nothing.
type Check interface {
	Adapter
	// Verify returns nil if the assertion holds and an ASSERTION_FAILED error
	// if it does not. Any other error means the check could not be made.
	Verify(ctx context.Context, req CheckRequest) error
}

type CheckRequest struct {
	RunID     string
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
