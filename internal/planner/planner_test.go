// SPDX-License-Identifier: Apache-2.0

package planner

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/edgar4/rehearse/internal/adapters"
	"github.com/edgar4/rehearse/internal/config"
	"github.com/edgar4/rehearse/internal/registry"
	"github.com/edgar4/rehearse/pkg/spec"
)

func build(t *testing.T, edits ...string) (*Plan, error) {
	t.Helper()
	b, err := os.ReadFile("../../examples/filesystem.yaml")
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	for i := 0; i < len(edits); i += 2 {
		if !strings.Contains(text, edits[i]) {
			t.Fatalf("the example has no %q", edits[i])
		}
		text = strings.Replace(text, edits[i], edits[i+1], 1)
	}
	r, err := config.Decode("p.yaml", []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	reg, err := registry.New(adapters.Builtin("")...)
	if err != nil {
		t.Fatal(err)
	}
	return Build(r, reg)
}

const step = "    - id: extract\n      adapter: archive.extract\n"

func extraStep(id, deps string) string {
	return "    - id: " + id + "\n      adapter: archive.extract\n      dependsOn: [" + deps + "]\n      config: {source: files, destination: " + id + ", format: tar.gz}\n"
}

func TestStepOrderIsStable(t *testing.T) {
	p, err := build(t, step, extraStep("zed", "")+extraStep("beta", "zed")+extraStep("alpha", "zed")+step)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range p.Steps {
		got = append(got, s.ID)
	}
	if want := []string{"extract", "zed", "alpha", "beta"}; !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

func TestBuildRejects(t *testing.T) {
	for _, tt := range []struct {
		name  string
		code  spec.Code
		edits []string
	}{
		{"unknown step", spec.CodeReferenceInvalid, []string{step, step + "      dependsOn: [nope]\n"}},
		{"self", spec.CodeReferenceInvalid, []string{step, step + "      dependsOn: [extract]\n"}},
		{"circle", spec.CodeReferenceInvalid, []string{step, extraStep("a", "extract") + step + "      dependsOn: [a]\n"}},
		{"depends on check", spec.CodeReferenceInvalid, []string{step, step + "      dependsOn: [file-present]\n"}},
		{"unknown source", spec.CodeReferenceInvalid, []string{"source: files", "source: other"}},
		{"unknown adapter", spec.CodeReferenceInvalid, []string{"adapter: data.local", "adapter: docker.isolated"}},
		{"wrong kind", spec.CodeReferenceInvalid, []string{"adapter: data.local", "adapter: filesystem"}},
		{"wrong version", spec.CodeVersionUnsupported, []string{"adapter: data.local", "adapter: data.local\n    version: 9.9.9"}},
		{"duplicate source", spec.CodeConfigInvalid, []string{"  environment:", "    - {id: files, adapter: filesystem, config: {path: x}}\n  environment:"}},
		{"step and check share an ID", spec.CodeConfigInvalid, []string{"id: file-present", "id: extract"}},
		{"unknown config key", spec.CodeConfigInvalid, []string{"config: {}", "config: {network: host}"}},
		{"unsafe destination", spec.CodeConfigInvalid, []string{"destination: recovered", "destination: ../recovered"}},
		{"absolute check path", spec.CodeConfigInvalid, []string{"path: recovered/ready.txt", "path: /etc/passwd"}},
		{"junit", spec.CodeConfigInvalid, []string{"outputs: [json]", "outputs: [json, junit]"}},
		{"execution on data.local", spec.CodeCapabilityUnavailable, []string{"[workspace.containment,", "[execution.scoped, workspace.containment,"}},
		{"unknown capability", spec.CodeCapabilityUnavailable, []string{"[workspace.containment,", "[made.up, workspace.containment,"}},
		{"application on data.local", spec.CodeCapabilityUnavailable, []string{"scope: data", "scope: application", "workload: data-only", "workload: trusted-workload"}},
	} {
		if _, err := build(t, tt.edits...); spec.CodeOf(err) != tt.code {
			t.Errorf("%s: err = %v, want %s", tt.name, err, tt.code)
		}
	}
}

func TestDefaultsOfAdaptersAreInTheDigest(t *testing.T) {
	a, err := build(t)
	if err != nil {
		t.Fatal(err)
	}
	b, err := build(t, "        type: regular\n", "")
	if err != nil {
		t.Fatal(err)
	}
	if a.Digest != b.Digest {
		t.Error("writing a default explicitly changed the digest")
	}
}

func TestWarnings(t *testing.T) {
	p, err := build(t, "        metadata: fixtures/backup.metadata.json\n", "", "maxParallel: 1", "maxParallel: 4",
		"  environment:", "    - {id: spare, adapter: filesystem, config: {path: x, metadata: y}}\n  environment:")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Warnings) != 4 {
		t.Errorf("warnings = %q", p.Warnings)
	}
}
