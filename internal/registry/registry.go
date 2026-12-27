// SPDX-License-Identifier: Apache-2.0

// Package registry finds installed adapters by exact name, kind and version.
package registry

import (
	"fmt"
	"maps"
	"slices"

	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

type Registry struct {
	adapters map[string]sdk.Adapter
}

func New(adapters ...sdk.Adapter) (*Registry, error) {
	r := &Registry{adapters: map[string]sdk.Adapter{}}
	for _, a := range adapters {
		name := a.Describe().Name
		if _, dup := r.adapters[name]; dup {
			return nil, fmt.Errorf("adapter %s is registered twice", name)
		}
		r.adapters[name] = a
	}
	return r, nil
}

// Resolve returns the adapter with this exact name and kind. An empty version
// accepts the installed one.
func (r *Registry) Resolve(kind sdk.Kind, name, version string) (sdk.Adapter, error) {
	a, ok := r.adapters[name]
	if !ok {
		return nil, spec.NewError(spec.CodeReferenceInvalid, fmt.Sprintf("adapter %q is not installed", name))
	}
	d := a.Describe()
	if d.Kind != kind {
		return nil, spec.NewError(spec.CodeReferenceInvalid, fmt.Sprintf("adapter %q is a %s adapter and cannot be used as %s", name, d.Kind, kind))
	}
	if version != "" && version != d.Version {
		return nil, spec.NewError(spec.CodeVersionUnsupported, fmt.Sprintf("adapter %q is installed in version %s, not the version in the plan", name, d.Version))
	}
	return a, nil
}

// Descriptors lists every installed adapter by name.
func (r *Registry) Descriptors() []sdk.Descriptor {
	var out []sdk.Descriptor
	for _, name := range slices.Sorted(maps.Keys(r.adapters)) {
		out = append(out, r.adapters[name].Describe())
	}
	return out
}
