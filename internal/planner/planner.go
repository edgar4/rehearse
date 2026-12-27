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

	"github.com/edgar4/thawtest/internal/config"
	"github.com/edgar4/thawtest/internal/registry"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

var (
	baseline         = []string{sdk.CapWorkspaceContainment, sdk.CapCleanupOwnership, sdk.CapLimitsBytes, sdk.CapLimitsFiles}
	workloadBaseline = []string{sdk.CapExecutionScoped, sdk.CapNetworkEgressDeny, sdk.CapLimitsCPU, sdk.CapLimitsMemory}
)

var pinnedImage = regexp.MustCompile(`^[a-z0-9][a-z0-9._:/-]{0,254}@sha256:[a-f0-9]{64}$`)

// Plan is a normalized plan that is ready to run.
type Plan struct {
	Recovery     *spec.RecoveryPlan
	Digest       string
	Steps        []spec.Step // in execution order
	Adapters     []sdk.Descriptor
	Capabilities []string
	Warnings     []string
	Images       []string // container images that must be trusted
	// DedicatedHost tells whether the operator must set this machine aside.
	DedicatedHost bool

	resolved map[string]sdk.Adapter
}

// Adapter returns a resolved adapter by name.
func (p *Plan) Adapter(name string) sdk.Adapter { return p.resolved[name] }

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
		if s.Objectives != nil && s.Objectives.RPO > 0 && d.PointTimeKey != "" && property(src.Config, d.PointTimeKey) == "" {
			p.warn("source %q has no %s, so the age of the backup is unknown and the rpo objective cannot pass", src.ID, d.PointTimeKey)
		}
	}
	if s.Objectives != nil && s.Objectives.RPO > 0 && len(s.Sources) > 1 {
		p.warn("the plan has several sources; the rpo objective cannot pass unless they prove that their backups belong together")
	}

	env, err := p.use(reg, sdk.KindEnvironment, "", s.Environment.Adapter, s.Environment.Version, &s.Environment.Config, sources)
	if err != nil {
		return nil, err
	}

	tasks := map[string]sdk.Kind{}
	requires := slices.Concat(baseline, s.Policies.RequiredCapabilities)
	if s.Scope == spec.ScopeApplication {
		requires = append(requires, workloadBaseline...)
	}
	used := map[string]bool{}
	for i := range s.Steps {
		st := &s.Steps[i]
		if _, dup := tasks[st.ID]; dup {
			return nil, fail(spec.CodeConfigInvalid, st.ID, "step or check %q is defined twice", st.ID)
		}
		tasks[st.ID] = sdk.KindStep
		d, err := p.use(reg, sdk.KindStep, st.ID, st.Adapter, st.Version, &st.Config, sources)
		if err != nil {
			return nil, err
		}
		requires = append(requires, d.Requires...)
		for _, key := range d.SourceRefs {
			used[property(st.Config, key)] = true
		}
	}
	applicationCheck := false
	for i := range s.Checks {
		c := &s.Checks[i]
		if _, dup := tasks[c.ID]; dup {
			return nil, fail(spec.CodeConfigInvalid, c.ID, "step or check %q is defined twice", c.ID)
		}
		tasks[c.ID] = sdk.KindCheck
		d, err := p.use(reg, sdk.KindCheck, c.ID, c.Adapter, c.Version, &c.Config, sources)
		if err != nil {
			return nil, err
		}
		requires = append(requires, d.Requires...)
		applicationCheck = applicationCheck || c.IsRequired() && d.Category == sdk.CategoryApplication
	}
	for _, src := range s.Sources {
		if !used[src.ID] {
			p.warn("source %q is fetched but no step uses it", src.ID)
		}
	}

	if p.Steps, err = order(s.Steps, tasks); err != nil {
		return nil, err
	}

	slices.Sort(requires)
	p.Capabilities = slices.Compact(requires)
	for _, c := range p.Capabilities {
		if !slices.Contains(env.Provides, c) {
			return nil, fail(spec.CodeCapabilityUnavailable, "", "environment %q does not provide the required capability %q", env.Name, c)
		}
	}
	if s.Scope == spec.ScopeData && slices.Contains(p.Capabilities, sdk.CapExecutionScoped) {
		return nil, fail(spec.CodeConfigInvalid, "", "a plan with data scope cannot run programs; use scope application")
	}
	if s.Scope == spec.ScopeApplication && !applicationCheck {
		return nil, fail(spec.CodeConfigInvalid, "", "an application plan needs at least one required check of the application itself")
	}
	if s.Policies.MaxParallel > 1 {
		p.warn("maxParallel is an upper limit; this version runs one task at a time")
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
	normalized, err := config.NormalizeConfig(d.ConfigSchema, *cfg)
	if err != nil {
		return d, located(err)
	}
	*cfg = normalized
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
		if !pinnedImage.MatchString(image) {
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

// order sorts steps so that dependencies come first; steps that could run at
// the same time are ordered by ID.
func order(steps []spec.Step, tasks map[string]sdk.Kind) ([]spec.Step, error) {
	byID := map[string]spec.Step{}
	waiting := map[string]int{}
	dependents := map[string][]string{}
	for _, s := range steps {
		byID[s.ID] = s
		waiting[s.ID] = len(s.DependsOn)
		for _, dep := range s.DependsOn {
			switch tasks[dep] {
			case sdk.KindStep:
				dependents[dep] = append(dependents[dep], s.ID)
			case sdk.KindCheck:
				return nil, fail(spec.CodeReferenceInvalid, s.ID, "step %q cannot depend on check %q", s.ID, dep)
			default:
				return nil, fail(spec.CodeReferenceInvalid, s.ID, "step %q depends on the unknown step %q", s.ID, dep)
			}
		}
	}
	var ready []string
	for id, n := range waiting {
		if n == 0 {
			ready = append(ready, id)
		}
	}
	slices.Sort(ready)
	out := make([]spec.Step, 0, len(steps))
	for len(ready) > 0 {
		id := ready[0]
		ready = ready[1:]
		out = append(out, byID[id])
		for _, next := range dependents[id] {
			if waiting[next]--; waiting[next] == 0 {
				at, _ := slices.BinarySearch(ready, next)
				ready = slices.Insert(ready, at, next)
			}
		}
	}
	if len(out) != len(steps) {
		return nil, fail(spec.CodeReferenceInvalid, "", "the steps depend on each other in a circle")
	}
	return out, nil
}
