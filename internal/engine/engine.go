// SPDX-License-Identifier: Apache-2.0

// Package engine runs a plan from acceptance to cleanup.
package engine

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"os"
	"runtime"
	"slices"
	"syscall"
	"time"

	"github.com/edgar4/thawtest/internal/journal"
	"github.com/edgar4/thawtest/internal/planner"
	"github.com/edgar4/thawtest/internal/registry"
	"github.com/edgar4/thawtest/internal/report"
	"github.com/edgar4/thawtest/internal/workspace"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

const workspaceID = "workspace"

// Host is what the operator allows on this machine.
type Host interface {
	Check(path string) error
	Admit(images []string, dedicatedHost bool, maxBytes int64) error
	Open(path string) (*os.File, error)
	CheckEndpoint(url string) error
	CheckCredential(name string) error
	Credential(name string) ([]byte, error)
	Digest() (string, error)
}

type Engine struct {
	Store        *journal.Store
	Registry     *registry.Registry
	Version      string
	BinarySHA256 string
	Now          func() time.Time
	Log          *slog.Logger
}

type run struct {
	*Engine
	plan     *planner.Plan
	host     Host
	lock     *journal.Lock
	start    time.Time // of the lock, with the monotonic clock
	journal  *journal.Run
	user     context.Context // cancelled only by the user
	evidence report.Evidence
	env      sdk.Environment
	resource *journal.Resource
	space    sdk.Workspace
	points   map[string]sdk.Point
	parts    int
	stopped  string // why the remaining tasks are not run
	lost     bool
}

// maxParts keeps journals and reports far below the size that can be read again.
const maxParts = 32768

// Admit decides whether the operator approved everything that the plan names.
func Admit(p *planner.Plan, host Host) error {
	paths, endpoints, credentials := p.Uses()
	for _, need := range []struct {
		values []string
		check  func(string) error
	}{{paths, host.Check}, {endpoints, host.CheckEndpoint}, {credentials, host.CheckCredential}} {
		for _, value := range need.values {
			if err := need.check(value); err != nil {
				return err
			}
		}
	}
	return host.Admit(p.Images, p.DedicatedHost, p.Recovery.Spec.Policies.MaxBytes)
}

// Run executes the plan. An error means that no report exists: either the
// plan was refused before the run began, or the evidence could not be stored.
func (e *Engine) Run(ctx context.Context, p *planner.Plan, host Host, accepted func(runID string)) (*spec.Report, error) {
	if err := Admit(p, host); err != nil {
		return nil, err
	}
	start := e.Now()
	lock, err := e.newLock(p, host, start.UTC())
	if err != nil {
		return nil, err
	}
	if lock.Target != nil && lock.Target.After(lock.AcceptedAt) {
		return nil, spec.NewError(spec.CodeConfigInvalid, "the recovery point is in the future")
	}
	j, err := e.Store.Create(lock, e.Now)
	if err != nil {
		return nil, err
	}
	defer j.Close()
	if accepted != nil {
		accepted(lock.RunID)
	}
	r := &run{
		Engine: e, plan: p, host: host, start: start, lock: lock, journal: j, user: ctx, points: map[string]sdk.Point{},
		evidence: report.Evidence{Lock: lock, Results: map[string]spec.TaskResult{}},
		env:      p.Adapter(p.Recovery.Spec.Environment.Adapter).(sdk.Environment),
	}
	runCtx, cancel := context.WithTimeout(ctx, p.Recovery.Spec.Policies.MaxDuration.Std())
	r.execute(runCtx)
	cancel()
	r.skipRest()
	r.cleanup()
	return r.finish()
}

func (e *Engine) newLock(p *planner.Plan, host Host, start time.Time) (*journal.Lock, error) {
	policy, err := host.Digest()
	if err != nil {
		return nil, spec.NewError(spec.CodeJournalError, "the local policy cannot be recorded")
	}
	l := &journal.Lock{
		RunID: journal.NewRunID(), EngineVersion: e.Version, Platform: runtime.GOOS + "/" + runtime.GOARCH,
		PlanSHA256: p.Digest, PolicySHA256: policy, Capabilities: p.Capabilities, Plan: p.Recovery,
	}
	for _, d := range p.Adapters {
		l.Adapters = append(l.Adapters, spec.LockedAdapter{Name: d.Name, Kind: string(d.Kind), Version: d.Version, SHA256: cmp.Or(d.SHA256, e.BinarySHA256)})
	}
	category := func(name string) string {
		if c := p.Adapter(name).Describe().Category; c != "" {
			return c
		}
		return sdk.CategoryData
	}
	for _, t := range p.Tasks {
		if !t.Check {
			l.Steps = append(l.Steps, journal.Task{ID: t.ID, Adapter: t.Adapter, Category: category(t.Adapter), Required: true})
		}
	}
	for _, c := range p.Recovery.Spec.Checks {
		l.Checks = append(l.Checks, journal.Task{ID: c.ID, Adapter: c.Adapter, Category: category(c.Adapter), Required: c.IsRequired()})
	}
	l.AcceptedAt = start
	if l.Target = p.Target; l.Target == nil {
		l.Target, err = p.Recovery.Spec.RecoveryPoint.At(l.AcceptedAt)
	}
	return l, err
}

// record makes an event durable. If that fails, no further work is started.
func (r *run) record(ev journal.Event) bool {
	err := r.journal.Append(ev)
	if err != nil {
		if !r.lost {
			r.lost = true
			r.evidence.Causes = append(r.evidence.Causes, r.failure(r.user, err, "journal", ""))
		}
		r.stop("the journal cannot be written")
	}
	return err == nil
}

func (r *run) stop(why string) {
	if r.stopped == "" {
		r.stopped = why
	}
}

// fail records a failure that belongs to no step or check.
func (r *run) fail(ctx context.Context, err error, stage, id string) {
	c := r.failure(ctx, err, stage, id)
	r.evidence.Causes = append(r.evidence.Causes, c)
	r.record(journal.Event{Type: journal.EventCause, Cause: &c})
	what := stage
	if id != "" {
		what += " of " + id
	}
	r.stop("the " + what + " did not succeed")
	r.Log.Error(stage+" failed", "id", id, "code", c.Code, "reason", c.Message)
}

// failure turns any error into one that is safe to store. Unknown errors keep
// only the operating system's reason, because their text contains paths.
func (r *run) failure(ctx context.Context, err error, stage, id string) spec.Error {
	out := spec.Error{Code: spec.CodeAdapterError, Message: "the operation failed", Stage: stage, TaskID: id}
	if e, ok := errors.AsType[*spec.Error](err); ok {
		out.Code, out.Message, out.Retryable = e.Code, e.Message, e.Retryable
	} else if e, ok := errors.AsType[syscall.Errno](err); ok {
		out.Message = "the operation failed: " + e.Error()
	}
	switch {
	case out.Code == spec.CodeUnsafePath, out.Code == spec.CodePolicyDenied, out.Code == spec.CodeCapabilityUnavailable:
		// A safety violation outranks whatever ended the run at the same time.
	case r.user.Err() != nil:
		out.Code, out.Message = spec.CodeCancelled, "cancelled by the user"
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		out.Code, out.Message = spec.CodeTimeout, "the time limit was reached"
	}
	const limit = 1024
	if len(out.Message) > limit {
		out.Message = out.Message[:limit]
	}
	return out
}

// call runs adapter code, which must not be able to take the engine down
// before cleanup.
func call(f func() error) (err error) {
	defer func() {
		if recover() != nil {
			err = spec.NewError(spec.CodeAdapterError, "the adapter crashed")
		}
	}()
	return f()
}

func (r *run) execute(ctx context.Context) {
	s := r.plan.Recovery.Spec
	for _, src := range s.Sources {
		if !r.discover(ctx, src) {
			return
		}
	}
	if !r.prepare(ctx) || !r.fits(ctx) {
		return
	}
	for i, src := range s.Sources {
		if !r.fetch(ctx, src, &r.evidence.Points[i]) {
			return
		}
	}
	r.work(ctx)
}

// work runs the tasks as their dependencies and the limit allow. Only this
// goroutine touches the journal and the evidence.
func (r *run) work(ctx context.Context) {
	type finished struct {
		task planner.Task
		res  spec.TaskResult
	}
	done := make(chan finished, r.plan.Parallel)
	pending, running, passed := slices.Clone(r.plan.Tasks), 0, map[string]bool{}
	left := 0 // tasks that the result needs
	for _, t := range pending {
		if t.Required {
			left++
		}
	}
	for {
		// A result that is waiting could be a reason to start nothing more.
		for running < r.plan.Parallel && len(done) == 0 && r.stopped == "" && ctx.Err() == nil {
			i := slices.IndexFunc(pending, func(t planner.Task) bool {
				return !slices.ContainsFunc(t.DependsOn, func(dep string) bool { return !passed[dep] })
			})
			if i < 0 || !r.record(journal.Event{Type: journal.EventStarted, TaskID: pending[i].ID}) {
				break
			}
			t := pending[i]
			pending = slices.Delete(pending, i, i+1)
			running++
			go func() { done <- finished{t, r.task(ctx, t)} }()
		}
		if running == 0 {
			break
		}
		f := <-done
		running--
		r.evidence.Results[f.task.ID] = f.res
		r.record(journal.Event{Type: journal.EventFinished, TaskID: f.task.ID, Result: &f.res})
		if f.res.Status != spec.StatusPassed {
			if !f.task.Check {
				r.stop("step " + f.task.ID + " did not pass")
			}
			continue
		}
		passed[f.task.ID] = true
		if f.task.Required {
			if left--; left == 0 {
				// Measured so that a changed clock has no effect.
				r.evidence.VerifiedAt = r.lock.AcceptedAt.Add(r.Now().Sub(r.start))
			}
		}
	}
	if r.stopped != "" || ctx.Err() != nil {
		return
	}
	// What is left waits for a check that did not pass.
	cause := map[string]string{}
	for _, t := range pending {
		for _, dep := range t.DependsOn {
			if !passed[dep] {
				cause[t.ID] = cmp.Or(cause[dep], dep)
				break
			}
		}
		r.evidence.Results[t.ID] = spec.TaskResult{Status: spec.StatusSkipped, Code: spec.CodeEvidenceUnknown, Message: "not run because check " + cause[t.ID] + " did not pass"}
	}
}

func (r *run) discover(ctx context.Context, src spec.Source) bool {
	r.Log.Info("looking for a backup", "source", src.ID)
	a := r.plan.Adapter(src.Adapter).(sdk.Source)
	var p sdk.Point
	err := call(func() (err error) {
		p, err = a.Discover(ctx, sdk.DiscoverRequest{RunID: r.lock.RunID, Config: src.Config, Open: r.host.Open, Credential: r.host.Credential, MaxBytes: r.plan.Recovery.Spec.Policies.MaxBytes, Target: r.lock.Target})
		if err == nil && r.lock.Target != nil {
			if p.RecoveredAt == nil {
				return spec.NewError(spec.CodeEvidenceUnknown, "the source does not state the time of its backup, so it cannot be compared with the recovery point of the plan")
			}
			if p.RecoveredAt.After(*r.lock.Target) {
				return spec.NewError(spec.CodeSourceUnavailable, "the backup is newer than the recovery point of the plan")
			}
		}
		if r.parts += len(p.Parts); err == nil && r.parts > maxParts {
			return spec.NewError(spec.CodeLimitExceeded, "the sources have more than 32768 backups and logs together")
		}
		return err
	})
	if err = errors.Join(err, ctx.Err()); err != nil {
		r.fail(ctx, err, "discover", src.ID)
		return false
	}
	r.points[src.ID] = p
	public := spec.RecoveryPoint{SourceID: src.ID, PointID: p.ID, RecoveredAt: p.RecoveredAt, Provenance: p.Provenance, SizeBytes: p.SizeBytes, Parts: p.Parts}
	if p.SHA256 != "" {
		public.SHA256 = &p.SHA256
	}
	if p.ConsistencyGroup != "" {
		public.ConsistencyGroup = &p.ConsistencyGroup
	}
	r.evidence.Points = append(r.evidence.Points, public)
	return r.record(journal.Event{Type: journal.EventPoint, Point: &public})
}

// fits reports whether the disk has room for the copies of the backups.
func (r *run) fits(ctx context.Context) bool {
	w, ok := r.space.(sdk.LocalWorkspace)
	if !ok {
		return true
	}
	var need uint64
	for _, p := range r.points {
		need += uint64(p.SizeBytes)
	}
	free, known := workspace.Free(w.Dir())
	if !known || need <= free {
		return true
	}
	const message = "the disk with the workspace has less free space than the backups need"
	if runtime.GOOS == "darwin" {
		// The system can delete caches and snapshots that count as used here.
		r.Log.Warn(message)
		return true
	}
	r.fail(ctx, spec.NewError(spec.CodeLimitExceeded, message), "fetch", "")
	return false
}

func (r *run) prepare(ctx context.Context) bool {
	s := r.plan.Recovery.Spec
	r.Log.Info("preparing the workspace")
	res := &journal.Resource{ID: workspaceID, Adapter: s.Environment.Adapter, Token: rand.Text()}
	if !r.record(journal.Event{Type: journal.EventIntent, Resource: res}) {
		return false
	}
	r.resource = res
	err := call(func() (err error) {
		r.space, err = r.env.Prepare(ctx, sdk.PrepareRequest{
			Identity: identity(r.lock, res),
			MaxBytes: s.Policies.MaxBytes, MaxFiles: s.Policies.MaxFiles,
		})
		return err
	})
	if err = errors.Join(err, ctx.Err()); err != nil {
		r.fail(ctx, err, "prepare", "")
		return false
	}
	return r.record(journal.Event{Type: journal.EventCreated, Resource: res})
}

func identity(l *journal.Lock, res *journal.Resource) sdk.Identity {
	return sdk.Identity{RunID: l.RunID, Token: res.Token, Config: l.Plan.Spec.Environment.Config}
}

func (r *run) fetch(ctx context.Context, src spec.Source, point *spec.RecoveryPoint) bool {
	r.Log.Info("copying the backup", "source", src.ID)
	start := r.Now()
	err := call(func() error {
		dest, err := r.space.CreateArtifact(src.ID)
		if err != nil {
			return err
		}
		err = r.plan.Adapter(src.Adapter).(sdk.Source).Fetch(ctx, sdk.FetchRequest{RunID: r.lock.RunID, Config: src.Config, Open: r.host.Open, Credential: r.host.Credential, Point: r.points[src.ID], Dest: dest, Scratch: r.scratch})
		if cerr := dest.Close(); err == nil {
			err = cerr
		}
		return err
	})
	took := max(0, r.Now().Sub(start).Milliseconds())
	point.FetchDurationMs = &took
	if err = errors.Join(err, ctx.Err()); err != nil {
		r.fail(ctx, err, "fetch", src.ID)
		return false
	}
	return true
}

func (r *run) scratch() (string, error) {
	w, ok := r.space.(sdk.LocalWorkspace)
	if !ok {
		return "", spec.NewError(spec.CodeCapabilityUnavailable, "this source needs an environment on this machine")
	}
	return w.Scratch()
}

func statusOf(code spec.Code) spec.Status {
	switch code {
	case spec.CodeAssertionFailed, spec.CodeIntegrityMismatch:
		return spec.StatusFailed
	case spec.CodeCancelled:
		return spec.StatusCancelled
	case spec.CodeEvidenceUnknown:
		return spec.StatusUnknown
	}
	return spec.StatusError
}

// task runs one step or check. Success after the deadline does not count.
func (r *run) task(ctx context.Context, t planner.Task) spec.TaskResult {
	ctx, cancel := context.WithTimeout(ctx, t.Timeout.Std())
	defer cancel()
	start := r.Now()
	err := errors.Join(call(func() error {
		if t.Check {
			return r.plan.Adapter(t.Adapter).(sdk.Check).Verify(ctx, sdk.CheckRequest{RunID: r.lock.RunID, Config: t.Config, Workspace: r.space})
		}
		return r.plan.Adapter(t.Adapter).(sdk.Step).Run(ctx, sdk.StepRequest{RunID: r.lock.RunID, Config: t.Config, Workspace: r.space, Credential: r.host.Credential})
	}), ctx.Err())
	res := spec.TaskResult{ID: t.ID, Adapter: t.Adapter, Status: spec.StatusPassed, Code: spec.CodeOK, DurationMs: max(0, r.Now().Sub(start).Milliseconds())}
	if err != nil {
		c := r.failure(ctx, err, "", t.ID)
		res.Status, res.Code, res.Message = statusOf(c.Code), c.Code, c.Message
		r.Log.Error("did not pass", "id", t.ID, "code", c.Code, "reason", c.Message)
	} else {
		r.Log.Info("passed", "id", t.ID)
	}
	return res
}

func (r *run) skipRest() {
	res := spec.TaskResult{Status: spec.StatusSkipped, Code: spec.CodeEvidenceUnknown, Message: "not run because " + r.stopped}
	if r.user.Err() != nil {
		c := spec.Error{Code: spec.CodeCancelled, Message: "cancelled by the user", Stage: "run"}
		r.evidence.Causes = append(r.evidence.Causes, c)
		r.record(journal.Event{Type: journal.EventCause, Cause: &c})
		res = spec.TaskResult{Status: spec.StatusCancelled, Code: spec.CodeCancelled, Message: "cancelled by the user"}
	} else if r.stopped == "" {
		res = spec.TaskResult{Status: spec.StatusError, Code: spec.CodeTimeout, Message: "the time limit of the run was reached"}
	}
	for _, tasks := range [][]journal.Task{r.lock.Steps, r.lock.Checks} {
		for _, t := range tasks {
			if _, done := r.evidence.Results[t.ID]; !done {
				r.evidence.Results[t.ID] = res
			}
		}
	}
}

// cleanup has its own time limit, so that neither a cancelled nor an expired
// run leaves anything behind.
func (r *run) cleanup() {
	r.evidence.Cleanup = spec.CleanupResult{Status: spec.CleanupNotNeeded}
	if r.space != nil {
		// It can report a violation that no step or check has noticed.
		if err := r.space.Close(); spec.CodeOf(err) != "" {
			r.fail(context.WithoutCancel(r.user), err, "run", "")
		}
	}
	if r.resource == nil {
		return
	}
	r.Log.Info("cleaning up")
	start := r.Now()
	r.record(journal.Event{Type: journal.EventCleanup})
	err := destroy(r.user, r.env, r.lock, r.resource)
	r.evidence.Cleanup = spec.CleanupResult{Status: spec.CleanupCompleted, DurationMs: max(0, r.Now().Sub(start).Milliseconds())}
	if err != nil {
		r.evidence.Cleanup.Status = spec.CleanupIncomplete
		r.evidence.Cleanup.RemainingResourceIDs = []string{r.resource.ID}
		r.Log.Error("cleanup is incomplete", "run", r.lock.RunID)
		return
	}
	r.record(journal.Event{Type: journal.EventDestroyed, Resource: r.resource})
}

// destroy removes a resource and then checks that it is really gone.
func destroy(ctx context.Context, env sdk.Environment, lock *journal.Lock, res *journal.Resource) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lock.Plan.Spec.Policies.CleanupTimeout.Std())
	defer cancel()
	id := identity(lock, res)
	if err := call(func() error { return env.Destroy(ctx, id) }); err != nil {
		return err
	}
	var left sdk.Ownership
	err := call(func() (err error) { left, err = env.Inspect(ctx, id); return err })
	if err == nil && left != sdk.OwnershipAbsent {
		err = spec.NewError(spec.CodeCleanupIncomplete, "the workspace is still there")
	}
	return err
}

func (r *run) finish() (*spec.Report, error) {
	r.evidence.FinishedAt = r.Now()
	rep := report.Build(r.evidence)
	return rep, store(r.journal, rep, r.evidence.Lock)
}

func store(j *journal.Run, rep *spec.Report, l *journal.Lock) error {
	b, err := report.Encode(rep)
	if err != nil {
		return spec.NewError(spec.CodeJournalError, "the report could not be produced")
	}
	var junit []byte
	if slices.Contains(l.Plan.Spec.Outputs, "junit") {
		if junit, err = report.JUnit(rep); err != nil {
			return spec.NewError(spec.CodeJournalError, "the JUnit report could not be produced")
		}
	}
	if err := j.WriteReport(b, junit); err != nil {
		return err
	}
	// The report is already durable, so a failure here loses nothing.
	j.Append(journal.Event{Type: journal.EventReported})
	return nil
}
