// SPDX-License-Identifier: Apache-2.0

package config

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/edgar4/thawtest/pkg/spec"
	"github.com/edgar4/thawtest/schemas"
)

func example(t testing.TB) string {
	t.Helper()
	b, err := os.ReadFile("../../examples/filesystem.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestDecodeExample(t *testing.T) {
	p, err := Decode("plan.yaml", []byte(example(t)))
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyDefaults(p); err != nil {
		t.Fatal(err)
	}
	if p.Spec.Policies.MaxBytes != 10485760 || p.Spec.Steps[0].Timeout != 120_000 || !*p.Spec.Checks[2].Required {
		t.Errorf("unexpected plan: %+v", p.Spec)
	}
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := schemas.Validate(schemas.Plan, b); err != nil {
		t.Errorf("the normalized plan no longer matches the schema: %v", err)
	}
	again, err := Decode("plan.json", b)
	if err != nil {
		t.Fatal(err)
	}
	if err := ApplyDefaults(again); err != nil {
		t.Fatal(err)
	}
	d1, _ := Digest(p)
	d2, _ := Digest(again)
	if d1 != d2 || len(d1) != 64 {
		t.Errorf("YAML digest %s, JSON digest %s", d1, d2)
	}
}

func TestDigestIgnoresFormattingButNotMeaning(t *testing.T) {
	digest := func(s string) string {
		p, err := Decode("p.yaml", []byte(s))
		if err != nil {
			t.Fatal(err)
		}
		if err := ApplyDefaults(p); err != nil {
			t.Fatal(err)
		}
		d, err := Digest(p)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	base := digest(example(t))
	same := []string{
		"# comment\n" + example(t),
		strings.Replace(example(t), "maxDuration: 2m", "maxDuration: 120s", 1),
		strings.Replace(example(t), "    maxParallel: 1\n", "", 1),
		strings.Replace(example(t), "      required: true\n", "", 1),
	}
	for i, s := range same {
		if digest(s) != base {
			t.Errorf("variant %d changed the digest", i)
		}
	}
	if digest(strings.Replace(example(t), "maxFiles: 100", "maxFiles: 101", 1)) == base {
		t.Error("a different limit gave the same digest")
	}
}

func TestDecodeRejects(t *testing.T) {
	ex := example(t)
	deep := strings.Repeat("[", 40) + strings.Repeat("]", 40)
	for name, in := range map[string]string{
		"empty":            "",
		"only comment":     "# x\n",
		"scalar":           "hello",
		"invalid UTF-8":    "apiVersion: \xff",
		"duplicate key":    ex + "kind: RecoveryPlan\n",
		"nested duplicate": strings.Replace(ex, "  name: filesystem-demo", "  name: filesystem-demo\n  name: other", 1),
		"anchor":           strings.Replace(ex, "config: {}", "config: &c {}", 1),
		"alias":            strings.Replace(ex, "name: filesystem-demo", "labels: {a: &x y, b: *x}\n  name: filesystem-demo", 1),
		"tag":              strings.Replace(ex, "maxFiles: 100", "maxFiles: !!int 100", 1),
		"custom tag":       strings.Replace(ex, "name: filesystem-demo", "name: !x filesystem-demo", 1),
		"two documents":    ex + "---\n" + ex,
		"second is broken": ex + "---\n[",
		"non-string key":   strings.Replace(ex, "metadata:\n", "1: x\nmetadata:\n", 1),
		"unknown field":    ex + "extra: 1\n",
		"infinite":         strings.Replace(ex, "maxBytes: 10485760", "maxBytes: .inf", 1),
		"huge integer":     strings.Replace(ex, "maxBytes: 10485760", "maxBytes: 9007199254740992", 1),
		"underscores":      strings.Replace(ex, "maxFiles: 100", "maxFiles: 1_00", 1),
		"compound time":    strings.Replace(ex, "maxDuration: 2m", "maxDuration: 1m30s", 1),
		"overflowing time": strings.Replace(ex, "maxDuration: 2m", "maxDuration: 99999999999999999d", 1),
		"no required":      strings.ReplaceAll(ex, "required: true", "required: false"),
		"deep":             strings.Replace(ex, "config: {}", "config: {a: "+deep+"}", 1),
		"too large":        ex + "#" + strings.Repeat("x", MaxPlanBytes),
	} {
		_, err := Decode("p.yaml", []byte(in))
		if spec.CodeOf(err) != spec.CodeConfigInvalid {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	for name, in := range map[string]string{
		"duplicate":    `{"kind":"a","kind":"b"}`,
		"trailing":     `{} {}`,
		"huge integer": `{"a":9007199254740993}`,
		"huge float":   `{"a":1e300}`,
		"deep":         deep,
		"truncated":    `{"a":`,
	} {
		if _, err := Decode("p.json", []byte(in)); spec.CodeOf(err) != spec.CodeConfigInvalid {
			t.Errorf("json %s: err = %v", name, err)
		}
	}
}

func TestDecodeUnsupportedVersion(t *testing.T) {
	_, err := Decode("p.yaml", []byte(strings.Replace(example(t), "v1alpha2", "v9", 1)))
	if spec.CodeOf(err) != spec.CodeVersionUnsupported {
		t.Errorf("err = %v", err)
	}
}

func TestPlainScalarsFollowYAML12(t *testing.T) {
	for in, want := range map[string]any{
		"0777": int64(777), "0o17": int64(15), "0x1F": int64(31), "+5": int64(5), "-5": int64(-5),
		"2026-01-02": "2026-01-02", "1_000": "1_000", "yes": "yes", "on": "on", "0b11": "0b11", "1:30": "1:30",
		"TRUE": true, "~": nil, "1.5": 1.5, "<<": "<<", "1e3": 1000.0,
	} {
		got, err := parseYAML([]byte("a: " + in))
		if err != nil {
			t.Errorf("%s: %v", in, err)
			continue
		}
		if v := got.(map[string]any)["a"]; v != want {
			t.Errorf("%s = %#v, want %#v", in, v, want)
		}
	}
	got, err := parseYAML([]byte(`a: "0777"`))
	if err != nil || got.(map[string]any)["a"] != "0777" {
		t.Errorf("quoted scalar = %v, %v", got, err)
	}
}

func TestTimeLimits(t *testing.T) {
	for _, change := range [][2]string{
		{"maxDuration: 2m", "maxDuration: 25h"},
		{"cleanupTimeout: 1m", "cleanupTimeout: 61m"},
		{"- id: extract\n", "- id: extract\n      timeout: 3m\n"},
	} {
		p, err := Decode("p.yaml", []byte(strings.Replace(example(t), change[0], change[1], 1)))
		if err != nil {
			t.Fatal(err)
		}
		if err := ApplyDefaults(p); spec.CodeOf(err) != spec.CodeConfigInvalid {
			t.Errorf("%s: err = %v", change[1], err)
		}
	}
}

func TestNormalizeConfig(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{"path":{"type":"string"},"type":{"enum":["regular","directory"],"default":"regular"}},"required":["path"]}`)
	got, err := NormalizeConfig(schema, json.RawMessage(`{"path":"a"}`))
	if err != nil || string(got) != `{"path":"a","type":"regular"}` {
		t.Errorf("got %s, %v", got, err)
	}
	for _, bad := range []string{`{}`, `{"path":1}`, `{"path":"a","x":1}`} {
		if _, err := NormalizeConfig(schema, json.RawMessage(bad)); spec.CodeOf(err) != spec.CodeConfigInvalid {
			t.Errorf("%s: err = %v", bad, err)
		}
	}
}

func FuzzDecode(f *testing.F) {
	f.Add("p.yaml", []byte(example(f)))
	f.Add("p.json", []byte(`{"apiVersion":"thawtest/v1alpha2"}`))
	f.Fuzz(func(t *testing.T, name string, data []byte) {
		if p, err := Decode(name, data); err == nil {
			if _, err := Digest(p); err != nil {
				t.Error(err)
			}
		}
	})
}

func TestDecodeRehearsal(t *testing.T) {
	good, err := os.ReadFile("../../examples/rehearsal.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if r, err := DecodeRehearsal("r.yaml", good); err != nil || len(r.Spec.Members) != 2 || r.Spec.Objectives.Skew == 0 {
		t.Errorf("%+v, %v", r, err)
	}
	for name, edit := range map[string][2]string{
		"version":       {"thawtest/v1alpha2", "thawtest/v1alpha3"},
		"kind":          {"RecoveryRehearsal", "RecoveryPlan"},
		"address":       {"machine: db-host", "machine: root@db-host"},
		"plan is path":  {"plan: shop-database", "plan: ../x"},
		"unknown field": {"  policies:", "  command: x\n  policies:"},
		"two targets":   {"age: 1h", "age: 1h\n    time: 2026-01-01T00:00:00Z"},
		"too long":      {"maxDuration: 2h", "maxDuration: 25h"},
	} {
		if _, err := DecodeRehearsal("r.yaml", []byte(strings.Replace(string(good), edit[0], edit[1], 1))); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
