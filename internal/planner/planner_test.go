// SPDX-License-Identifier: Apache-2.0

package planner

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/edgar4/thawtest/internal/builtin"
	"github.com/edgar4/thawtest/internal/config"
	"github.com/edgar4/thawtest/internal/registry"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

func build(t *testing.T, edits ...string) (*Plan, error) {
	t.Helper()
	return buildWith(t, nil, edits...)
}

func buildWith(t *testing.T, more []sdk.Adapter, edits ...string) (*Plan, error) {
	t.Helper()
	b, err := os.ReadFile("../fixture/plan.yaml")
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
	reg, err := registry.New(append(builtin.All(""), more...)...)
	if err != nil {
		t.Fatal(err)
	}
	return Build(r, reg)
}

const step = "    - id: extract\n      adapter: archive.extract\n"

const present = "    - id: file-present\n      adapter: file.exists\n"

func extraStep(id, deps string) string {
	return "    - id: " + id + "\n      adapter: archive.extract\n      dependsOn: [" + deps + "]\n      config: {source: files, destination: " + id + ", format: tar.gz}\n"
}

func TestStepOrderIsStable(t *testing.T) {
	p, err := build(t, step, extraStep("zed", "")+extraStep("beta", "zed")+extraStep("alpha", "zed")+step)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range p.Tasks {
		got = append(got, s.ID)
	}
	if want := []string{"extract", "zed", "alpha", "beta", "file-present", "file-integrity", "nested-present"}; !slices.Equal(got, want) {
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
		{"depends on an optional check", spec.CodeReferenceInvalid, []string{present + "      required: true\n", present + "      required: false\n      dependsOn: [extract]\n", step, extraStep("late", "file-present") + step}},
		{"circle through a check", spec.CodeReferenceInvalid, []string{present, present + "      dependsOn: [late]\n", step, extraStep("late", "file-present") + step}},
		{"check of an unknown step", spec.CodeReferenceInvalid, []string{present, present + "      dependsOn: [nope]\n"}},
		{"stand-in of an unknown step", spec.CodeReferenceInvalid, []string{"  objectives:\n", "  externalDependencies: [{name: mail, step: nope}]\n  objectives:\n"}},
		{"recovery point without a time of the backup", spec.CodeConfigInvalid, []string{"  objectives:\n", "  recoveryPoint: {age: 1h}\n  objectives:\n", "        metadata: fixtures/backup.metadata.json\n", ""}},
		{"leap second as recovery point", spec.CodeConfigInvalid, []string{"  objectives:\n", "  recoveryPoint: {time: \"2016-12-31T23:59:60Z\"}\n  objectives:\n"}},
		{"skew of one source", spec.CodeConfigInvalid, []string{"  objectives:\n", "  objectives:\n    skew: 1m\n"}},
		{"unknown source", spec.CodeReferenceInvalid, []string{"source: files", "source: other"}},
		{"unknown adapter", spec.CodeReferenceInvalid, []string{"adapter: data.local", "adapter: docker.privileged"}},
		{"wrong kind", spec.CodeReferenceInvalid, []string{"adapter: data.local", "adapter: filesystem"}},
		{"wrong version", spec.CodeVersionUnsupported, []string{"adapter: data.local", "adapter: data.local\n    version: 9.9.9"}},
		{"duplicate source", spec.CodeConfigInvalid, []string{"  environment:", "    - {id: files, adapter: filesystem, config: {path: x}}\n  environment:"}},
		{"step and check share an ID", spec.CodeConfigInvalid, []string{"id: file-present", "id: extract"}},
		{"unknown config key", spec.CodeConfigInvalid, []string{"config: {}", "config: {network: host}"}},
		{"newer setting in an older plan", spec.CodeConfigInvalid, []string{"thawtest/v1alpha3", "thawtest/v1alpha1", "format: tar.gz", "format: tar.gz-incremental"}},
		{"unsafe destination", spec.CodeConfigInvalid, []string{"destination: recovered", "destination: ../recovered"}},
		{"absolute check path", spec.CodeConfigInvalid, []string{"path: recovered/ready.txt", "path: /etc/passwd"}},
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
	if len(p.Warnings) != 3 || p.Parallel != 4 {
		t.Errorf("parallel = %d, warnings = %q", p.Parallel, p.Warnings)
	}
	p, err = build(t, spec.APIVersion, spec.APIVersionV1Alpha1, "maxParallel: 1", "maxParallel: 4")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Warnings) != 2 || p.Parallel != 1 {
		t.Errorf("older version: parallel = %d, warnings = %q", p.Parallel, p.Warnings)
	}
}

func TestStepsCanWaitForAGate(t *testing.T) {
	p, err := build(t, present, present+"      dependsOn: [extract]\n", step, extraStep("late", "file-present")+step)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, x := range p.Tasks {
		got = append(got, x.ID)
	}
	if want := []string{"extract", "file-present", "late", "file-integrity", "nested-present"}; !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
}

// The digests were calculated by v0.1.0-alpha.2 and v0.1.0-alpha.4. Registered plans are bound to
// them, so an unchanged plan must keep its digest in every later version.
func TestReleasedPlansKeepTheirDigest(t *testing.T) {
	reg, err := registry.New(builtin.All("")...)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"filesystem.v1alpha1.yaml":  "ffe78e26389bfa99c53dcb5fe6d2597b001bcf71ec9310650f69bbd8c149dc84",
		"application.v1alpha1.yaml": "efd95ad7e59a28884421429f54a5c1a739f9e66cf0257e86ff32a3d7bbe67bde",
		"filesystem.v1alpha2.yaml":  "b45b439ef36b1acd1afa8eee7176f23efd8f54cee6a33ba0fd7f7ecaaf809995",
		"application.v1alpha2.yaml": "9082ad07a621aafbe90963eb9c97736b462545e2d8a006b040ea926d5955277a",
	} {
		b, err := os.ReadFile("../../schemas/testdata/released/" + name)
		if err != nil {
			t.Fatal(err)
		}
		r, err := config.Decode(name, b)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		p, err := Build(r, reg)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if p.Digest != want {
			t.Errorf("%s: digest %s, want %s", name, p.Digest, want)
		}
		if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "thawtest migrate") {
			t.Errorf("%s: warnings = %v", name, p.Warnings)
		}
	}
}

func TestShortPlansMeanTheSame(t *testing.T) {
	full, err := build(t)
	if err != nil {
		t.Fatal(err)
	}
	short, err := build(t, "  scope: data\n", "", "  environment:\n    adapter: data.local\n    config: {}\n", "",
		"    workload: data-only\n    productionAccess: deny\n    requiredCapabilities: [workspace.containment, cleanup.ownership, limits.bytes, limits.files]\n", "    requiredCapabilities: [workspace.containment, cleanup.ownership, limits.bytes, limits.files]\n",
		"  cleanup:\n    strategy: always\n", "", "  outputs: [json]\n", "", "    maxParallel: 1\n", "")
	if err != nil {
		t.Fatal(err)
	}
	if short.Digest != full.Digest {
		t.Errorf("%+v\n%+v", short.Recovery.Spec, full.Recovery.Spec)
	}
}

func TestDerivedScopeAndWorkload(t *testing.T) {
	const image = "x@sha256:0000000000000000000000000000000000000000000000000000000000000000"
	const start = "  environment: {adapter: docker.isolated, config: {probeImage: '" + image + "'}}\n"
	const plan = "apiVersion: thawtest/v1alpha3\nkind: RecoveryPlan\nmetadata: {name: x}\nspec:\n  sources: [{id: dump, adapter: filesystem, config: {path: x}}]\n" +
		"  steps: [{id: db, adapter: postgres.restore, config: {image: '" + image + "', service: db, database: app, source: dump, format: sql}}]\n"
	const query = "  checks:\n    - {id: rows, adapter: sql.query, config: {service: db, database: app, query: SELECT 1, expected: '1'}}\n"
	const page = "    - {id: page, adapter: http.json, config: {service: db, port: 80, pointer: '', expected: 1}}\n"
	reg, err := registry.New(builtin.All("")...)
	if err != nil {
		t.Fatal(err)
	}
	for name, tt := range map[string]struct {
		plan, scope string
		code        spec.Code
	}{
		"database":             {plan + start + query, spec.ScopeData, ""},
		"application":          {plan + start + query + page, spec.ScopeApplication, ""},
		"optional check":       {plan + start + query + strings.Replace(page, "id: page", "id: page, required: false", 1), spec.ScopeData, ""},
		"claimed application":  {plan + start + query + "  scope: application\n", "", spec.CodeConfigInvalid},
		"stated data":          {plan + start + query + page + "  scope: data\n", spec.ScopeData, ""},
		"data-only":            {plan + start + query + "  policies: {workload: data-only}\n", "", spec.CodeConfigInvalid},
		"without environment":  {plan + query, "", spec.CodeCapabilityUnavailable},
		"longer than the plan": {strings.Replace(plan, "id: db,", "id: db, timeout: 2h,", 1) + start + query, "", spec.CodeConfigInvalid},
	} {
		r, err := config.Decode("p.yaml", []byte(tt.plan))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		p, err := Build(r, reg)
		if spec.CodeOf(err) != tt.code {
			t.Errorf("%s: %v", name, err)
		} else if err == nil && (r.Spec.Scope != tt.scope || r.Spec.Policies.Workload != spec.WorkloadTrusted || !slices.Contains(p.Capabilities, sdk.CapLimitsMemory)) {
			t.Errorf("%s: %+v, %v", name, r.Spec, p.Capabilities)
		}
	}
}

type twoImages struct{ sdk.Step }

func (twoImages) Describe() sdk.Descriptor {
	return sdk.Descriptor{Name: "test.images", Kind: sdk.KindStep, Version: "1", ImageRefs: []string{"image", "second"},
		ConfigSchema: json.RawMessage(`{"type":"object","properties":{"image":{"type":"string"},"second":{"type":"string"}}}`)}
}

func TestImagesCanBeOptional(t *testing.T) {
	image := "x@sha256:" + strings.Repeat("a", 64)
	for cfg, ok := range map[string]bool{"{image: '" + image + "'}": true, "{image: '" + image + "', second: ''}": false, "{image: '" + image + "', second: latest}": false} {
		p, err := buildWith(t, []sdk.Adapter{twoImages{}}, step, "    - {id: images, adapter: test.images, config: "+cfg+"}\n"+step)
		if (err == nil) != ok || ok && !slices.Equal(p.Images, []string{image}) {
			t.Errorf("%s: %v", cfg, err)
		}
	}
}
