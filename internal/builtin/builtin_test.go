// SPDX-License-Identifier: Apache-2.0

package builtin

import (
	"encoding/json"
	"flag"
	"os"
	"testing"

	"github.com/edgar4/thawtest/internal/adapters"
	"github.com/edgar4/thawtest/internal/registry"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
	"github.com/edgar4/thawtest/schemas"
)

var update = flag.Bool("update", false, "rewrite schemas/v1alpha2/builtin-configs.json")

func TestPublishedConfigsMatchDescriptors(t *testing.T) {
	type entry struct {
		Kind         sdk.Kind        `json:"kind"`
		Category     string          `json:"category,omitempty"`
		ConfigSchema json.RawMessage `json:"configSchema"`
	}
	all := map[string]entry{}
	for _, a := range All("") {
		d := a.Describe()
		all[d.Name] = entry{d.Kind, d.Category, d.ConfigSchema}
	}
	want, err := json.MarshalIndent(all, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want = append(want, '\n')
	if *update {
		if err := os.WriteFile("../../schemas/v1alpha2/builtin-configs.json", want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := schemas.Bytes(schemas.BuiltinConfigs)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Error("builtin-configs.json is out of date: run go test ./internal/builtin -update")
	}
}

func TestResolve(t *testing.T) {
	r, err := registry.New(All("")...)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		kind          sdk.Kind
		name, version string
		want          spec.Code
	}{
		{sdk.KindSource, "filesystem", "", ""},
		{sdk.KindSource, "filesystem", "0.1.0", ""},
		{sdk.KindSource, "filesystem", "0.1", spec.CodeVersionUnsupported},
		{sdk.KindCheck, "filesystem", "", spec.CodeReferenceInvalid},
		{sdk.KindSource, "Filesystem", "", spec.CodeReferenceInvalid},
		{sdk.KindEnvironment, "docker.privileged", "", spec.CodeReferenceInvalid},
	} {
		if _, err := r.Resolve(tt.kind, tt.name, tt.version); spec.CodeOf(err) != tt.want {
			t.Errorf("%s %s %q: err = %v, want %q", tt.kind, tt.name, tt.version, err, tt.want)
		}
	}
	if _, err := registry.New(adapters.Filesystem{}, adapters.Filesystem{}); err == nil {
		t.Error("a duplicate name was accepted")
	}
}
