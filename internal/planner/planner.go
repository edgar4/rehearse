// SPDX-License-Identifier: Apache-2.0

// Package planner checks the meaning of a plan against the installed adapters.
// It reads no source files and writes nothing.
package planner

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/edgar4/thawtest/internal/config"
	"github.com/edgar4/thawtest/internal/registry"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
	"github.com/edgar4/thawtest/schemas"
)

var (
	baseline         = []string{sdk.CapWorkspaceContainment, sdk.CapCleanupOwnership, sdk.CapLimitsBytes, sdk.CapLimitsFiles}
	workloadBaseline = []string{sdk.CapExecutionScoped, sdk.CapNetworkEgressDeny, sdk.CapLimitsCPU, sdk.CapLimitsMemory}
)

// PinnedImage matches an image that is named by digest.
var PinnedImage = regexp.MustCompile(`^[a-z0-9][a-z0-9._:/-]{0,254}@sha256:[a-f0-9]{64}$`)

// Plan is a normalized plan that is ready to run.
type Plan struct {
	Recovery     *spec.RecoveryPlan
	Digest       string
	Tasks        []Task // dependencies come first
	Parallel     int    // how many tasks may run at the same time
	Adapters     []sdk.Descriptor
	Capabilities []string
	Warnings     []string
	Images       []string // container images that must be trusted
	// Target replaces the recovery point that the plan states.
	Target  *time.Time
	undated error // why no recovery point is possible
	// DedicatedHost tells whether the operator must set this machine aside.
	DedicatedHost bool

	resolved map[string]sdk.Adapter
}

// Task is a step or a check.
type Task struct {
	ID        string
	Adapter   string
	Config    json.RawMessage
	Timeout   spec.Duration
	DependsOn []string
	Check     bool
	Required  bool // steps always are
}

// Adapter returns a resolved adapter by name.
func (p *Plan) Adapter(name string) sdk.Adapter { return p.resolved[name] }

// Aim replaces the recovery point of the plan, unless target is nil.
func (p *Plan) Aim(target *time.Time) error {
	if target != nil && p.undated != nil {
		return p.undated
	}
	p.Target = target
	return nil
}

// Uses lists what the sources and steps want from outside the recovery
// environment.
func (p *Plan) Uses() (paths, endpoints, credentials []string) {
	use := func(adapter string, cfg json.RawMessage) {
		d := p.Adapter(adapter).Describe()
		paths = append(paths, Properties(cfg, d.HostPaths)...)
		endpoints = append(endpoints, Properties(cfg, d.EndpointKeys)...)
		credentials = append(credentials, Properties(cfg, d.CredentialKeys)...)
	}
	for _, x := range p.Recovery.Spec.Sources {
		use(x.Adapter, x.Config)
	}
	for _, x := range p.Recovery.Spec.Steps {
		use(x.Adapter, x.Config)
	}
	return paths, endpoints, credentials
}

func fail(code spec.Code, task, format string, args ...any) error {
	return &spec.Error{Code: code, Message: fmt.Sprintf(format, args...), Stage: "validate", TaskID: task}
}

// Build normalizes r in place and checks everything that can be known before
// a run.
func Build(r *spec.RecoveryPlan, reg *registry.Registry) (*Plan, error) {
	if err := config.ApplyDefaults(r); err != nil {
		return nil, err
	}
	p := &Plan{Recovery: r, resolved: map[string]sdk.Adapter{}}
	if r.APIVersion != spec.APIVersion {
		p.warn("the plan has the older version %s, which still works; thawtest migrate changes it to %s", r.APIVersion, spec.APIVersion)
	}
	s := &r.Spec

	sources := map[string]bool{}
	for i := range s.Sources {
		src := &s.Sources[i]
		if sources[src.ID] {
			return nil, fail(spec.CodeConfigInvalid, src.ID, "source %q is defined twice", src.ID)
		}
		sources[src.ID] = true
		d, err := p.use(reg, sdk.KindSource, src.ID, src.Adapter, src.Version, &src.Config, sources)
		if err != nil {
			return nil, err
		}
		if d.PointTimeKey != "" && property(src.Config, d.PointTimeKey) == "" {
			p.undated = fail(spec.CodeConfigInvalid, src.ID, "source %q needs %s, because a recovery point was requested", src.ID, d.PointTimeKey)
			if s.RecoveryPoint != nil {
				return nil, p.undated
			}
			if s.Objectives != nil && s.Objectives.RPO > 0 {
				p.warn("source %q has no %s, so the age of the backup is unknown and the rpo objective cannot pass", src.ID, d.PointTimeKey)
			}
		}
	}
	if s.Objectives != nil && s.Objectives.Skew > 0 && len(s.Sources) == 1 {
		return nil, fail(spec.CodeConfigInvalid, "", "the skew objective compares sources, and the plan has only one")
	}
	if s.Objectives != nil && s.Objectives.RPO > 0 && s.Objectives.Skew == 0 && len(s.Sources) > 1 {
		p.warn("the plan has several sources; the rpo objective cannot pass unless they prove that their backups belong together, or the plan has a skew objective")
	}
	if _, err := s.RecoveryPoint.At(time.Time{}); err != nil {
		return nil, err
	}

	env, err := p.use(reg, sdk.KindEnvironment, "", s.Environment.Adapter, s.Environment.Version, &s.Environment.Config, sources)
	if err != nil {
		return nil, err
	}

	p.Tasks = make([]Task, 0, len(s.Steps)+len(s.Checks))
	tasks := map[string]bool{}
	requires := slices.Concat(baseline, s.Policies.RequiredCapabilities)
	used := map[string]bool{}
	for i := range s.Steps {
		st := &s.Steps[i]
		if _, dup := tasks[st.ID]; dup {
			return nil, fail(spec.CodeConfigInvalid, st.ID, "step or check %q is defined twice", st.ID)
		}
		tasks[st.ID] = true
		d, err := p.use(reg, sdk.KindStep, st.ID, st.Adapter, st.Version, &st.Config, sources)
		if err != nil {
			return nil, err
		}
		requires = append(requires, d.Requires...)
		for _, key := range d.SourceRefs {
			used[property(st.Config, key)] = true
		}
		p.Tasks = append(p.Tasks, Task{ID: st.ID, Adapter: st.Adapter, Config: st.Config, Timeout: st.Timeout, DependsOn: st.DependsOn, Required: true})
	}
	slices.SortFunc(p.Tasks, func(a, b Task) int { return cmp.Compare(a.ID, b.ID) })
	steps := make([]string, len(p.Tasks))
	for i, t := range p.Tasks {
		steps[i] = t.ID
	}
	applicationCheck := false
	for i := range s.Checks {
		c := &s.Checks[i]
		if _, dup := tasks[c.ID]; dup {
			return nil, fail(spec.CodeConfigInvalid, c.ID, "step or check %q is defined twice", c.ID)
		}
		tasks[c.ID] = true
		d, err := p.use(reg, sdk.KindCheck, c.ID, c.Adapter, c.Version, &c.Config, sources)
		if err != nil {
			return nil, err
		}
		requires = append(requires, d.Requires...)
		applicationCheck = applicationCheck || c.IsRequired() && d.Category == sdk.CategoryApplication
		after := c.DependsOn
		if len(after) == 0 {
			after = steps
		}
		p.Tasks = append(p.Tasks, Task{ID: c.ID, Adapter: c.Adapter, Config: c.Config, Timeout: c.Timeout, DependsOn: after, Check: true, Required: c.IsRequired()})
	}
	for _, src := range s.Sources {
		if !used[src.ID] {
			p.warn("source %q is fetched but no step uses it", src.ID)
		}
	}

	for _, x := range s.ExternalDependencies {
		if x.Step != "" && !slices.Contains(steps, x.Step) {
			return nil, fail(spec.CodeReferenceInvalid, "", "the external dependency %q names the unknown step %q", x.Name, x.Step)
		}
	}
	for _, c := range s.Checks {
		if len(c.DependsOn) == 0 {
			if at := slices.IndexFunc(s.Steps, func(st spec.Step) bool { return slices.Contains(st.DependsOn, c.ID) }); at >= 0 {
				return nil, fail(spec.CodeReferenceInvalid, s.Steps[at].ID, "step %q cannot depend on check %q, which runs after all steps; give the check its own dependsOn", s.Steps[at].ID, c.ID)
			}
		}
	}
	if p.Tasks, err = order(p.Tasks); err != nil {
		return nil, err
	}
	p.Parallel = 1
	if r.APIVersion != spec.APIVersionV1Alpha1 {
		p.Parallel = s.Policies.MaxParallel
	}

	runs := slices.Contains(requires, sdk.CapExecutionScoped)
	if s.Policies.Workload == "" {
		s.Policies.Workload = spec.WorkloadData
		if runs || s.Scope == spec.ScopeApplication {
			s.Policies.Workload = spec.WorkloadTrusted
		}
	}
	if s.Policies.Workload == spec.WorkloadTrusted {
		requires = append(requires, workloadBaseline...)
	}
	if s.Scope == "" {
		s.Scope = spec.ScopeData
		if applicationCheck {
			s.Scope = spec.ScopeApplication
		}
	}

	slices.Sort(requires)
	p.Capabilities = slices.Compact(requires)
	for _, c := range p.Capabilities {
		if !slices.Contains(env.Provides, c) {
			return nil, fail(spec.CodeCapabilityUnavailable, "", "environment %q does not provide the required capability %q; the plan has to name another one", env.Name, c)
		}
	}
	if s.Policies.Workload == spec.WorkloadData && runs {
		return nil, fail(spec.CodeConfigInvalid, "", "a plan with the workload data-only cannot run programs; use trusted-workload")
	}
	if s.Scope == spec.ScopeApplication && !applicationCheck {
		return nil, fail(spec.CodeConfigInvalid, "", "an application plan needs at least one required check of the application itself")
	}
	if s.Policies.MaxParallel > p.Parallel {
		p.warn("maxParallel has no effect in %s; tasks run one at a time", r.APIVersion)
	}

	slices.SortFunc(p.Adapters, func(a, b sdk.Descriptor) int { return cmp.Compare(a.Name, b.Name) })
	p.Digest, err = config.Digest(r)
	return p, err
}

func (p *Plan) warn(format string, args ...any) {
	p.Warnings = append(p.Warnings, fmt.Sprintf(format, args...))
}

func (p *Plan) use(reg *registry.Registry, kind sdk.Kind, id, name, version string, cfg *json.RawMessage, sources map[string]bool) (sdk.Descriptor, error) {
	located := func(err error) error {
		if e, ok := errors.AsType[*spec.Error](err); ok {
			where := id
			if where == "" {
				where = "environment"
			}
			return fail(e.Code, id, "%s: %s", where, e.Message)
		}
		return err
	}
	a, err := reg.Resolve(kind, name, version)
	if err != nil {
		return sdk.Descriptor{}, located(err)
	}
	d := a.Describe()
	if p.Recovery.APIVersion == spec.APIVersionV1Alpha1 {
		if err := schemas.ValidateReleasedConfig(name, *cfg); err != nil {
			return d, fail(spec.CodeConfigInvalid, id, "%s: config: %s; settings that are newer than %s need %s", id, err, spec.APIVersionV1Alpha1, spec.APIVersion)
		}
	}
	normalized, err := config.NormalizeConfig(d.ConfigSchema, *cfg)
	if err != nil {
		return d, located(err)
	}
	*cfg = normalized
	// Nothing could be approved or checked in a list or an object.
	for _, key := range slices.Concat(d.HostPaths, d.SourceRefs, d.WorkspacePaths, d.EndpointKeys, d.CredentialKeys, d.ImageRefs) {
		if !textOrAbsent(normalized, key) {
			return d, fail(spec.CodeConfigInvalid, id, "%s: config %s must be text", id, key)
		}
	}
	for _, key := range d.SourceRefs {
		if ref := property(normalized, key); ref != "" && !sources[ref] {
			return d, fail(spec.CodeReferenceInvalid, id, "%s: config %s names the unknown source %q", id, key, ref)
		}
	}
	for _, key := range d.WorkspacePaths {
		if path := property(normalized, key); path != "" {
			if err := sdk.CheckPath(path); err != nil {
				return d, fail(spec.CodeConfigInvalid, id, "%s: config %s: %s", id, key, err)
			}
		}
	}
	for _, key := range d.ImageRefs {
		image := property(normalized, key)
		if image == "" && absent(normalized, key) {
			continue
		}
		if !PinnedImage.MatchString(image) {
			return d, fail(spec.CodeConfigInvalid, id, "config %s must name an image by digest, as name@sha256:...", key)
		}
		if !slices.Contains(p.Images, image) {
			p.Images = append(p.Images, image)
		}
	}
	p.DedicatedHost = p.DedicatedHost || d.DedicatedHost
	if _, seen := p.resolved[name]; !seen {
		p.resolved[name] = a
		p.Adapters = append(p.Adapters, d)
		if d.Deprecated != "" {
			p.warn("the adapter %s still works, but is deprecated: %s", name, d.Deprecated)
		}
	}
	return d, nil
}

func property(cfg json.RawMessage, key string) string {
	var m map[string]json.RawMessage
	var s string
	if json.Unmarshal(cfg, &m) != nil || json.Unmarshal(m[key], &s) != nil {
		return ""
	}
	return s
}

func absent(cfg json.RawMessage, key string) bool {
	var m map[string]any
	return json.Unmarshal(cfg, &m) == nil && m[key] == nil
}

func textOrAbsent(cfg json.RawMessage, key string) bool {
	var m map[string]json.RawMessage
	var s *string
	return json.Unmarshal(cfg, &m) == nil && (m[key] == nil || json.Unmarshal(m[key], &s) == nil)
}

// Properties returns the text values of these config properties.
func Properties(cfg json.RawMessage, keys []string) []string {
	var out []string
	for _, key := range keys {
		if v := property(cfg, key); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// order puts dependencies first. Tasks that could run at the same time keep
// their order.
func order(tasks []Task) ([]Task, error) {
	at := map[string]int{}
	for i, t := range tasks {
		at[t.ID] = i
	}
	waiting := make([]int, len(tasks))
	dependents := make([][]int, len(tasks))
	for i, t := range tasks {
		kind := "step"
		if t.Check {
			kind = "check"
		}
		waiting[i] = len(t.DependsOn)
		for _, dep := range t.DependsOn {
			j, ok := at[dep]
			if !ok {
				return nil, fail(spec.CodeReferenceInvalid, t.ID, "%s %q depends on the unknown step or check %q", kind, t.ID, dep)
			}
			if !tasks[j].Required {
				return nil, fail(spec.CodeReferenceInvalid, t.ID, "%s %q cannot depend on check %q, because it is not required", kind, t.ID, dep)
			}
			dependents[j] = append(dependents[j], i)
		}
	}
	var ready []int
	for i, n := range waiting {
		if n == 0 {
			ready = append(ready, i)
		}
	}
	out := make([]Task, 0, len(tasks))
	for len(ready) > 0 {
		i := ready[0]
		ready = ready[1:]
		out = append(out, tasks[i])
		for _, next := range dependents[i] {
			if waiting[next]--; waiting[next] == 0 {
				k, _ := slices.BinarySearch(ready, next)
				ready = slices.Insert(ready, k, next)
			}
		}
	}
	if len(out) != len(tasks) {
		return nil, fail(spec.CodeReferenceInvalid, "", "the steps and checks depend on each other in a circle")
	}
	return out, nil
}
