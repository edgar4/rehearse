// SPDX-License-Identifier: Apache-2.0

package config

import (
	"os"
	"strings"
	"testing"

	"github.com/edgar4/thawtest/pkg/spec"
)

func released(t testing.TB, name string) string {
	t.Helper()
	b, err := os.ReadFile("../../schemas/testdata/released/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMigrateChangesOnlyTheVersion(t *testing.T) {
	for _, name := range []string{"filesystem.v1alpha1.yaml", "application.v1alpha1.yaml", "filesystem.rehearse.yaml"} {
		old := released(t, name)
		out, from, err := Migrate(name, []byte(old))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if want := strings.Replace(old, "apiVersion: "+from, "apiVersion: "+spec.APIVersion, 1); string(out) != want || want == old {
			t.Errorf("%s changed in other places:\n%s", name, out)
		}
		if again, from, err := Migrate(name, out); err != nil || from != spec.APIVersion || string(again) != string(out) {
			t.Errorf("%s: a second migration is not a no-op: %v", name, err)
		}
	}
}

func TestMigrateStyles(t *testing.T) {
	old := released(t, "filesystem.v1alpha1.yaml")
	head, body, _ := strings.Cut(old, "\n")
	for name, doc := range map[string]string{
		"double quotes": `apiVersion: "thawtest/v1alpha1" # version` + "\n" + body,
		"single quotes": "'apiVersion':   'thawtest/v1alpha1'\n" + body,
		"comment first": "# für thawtest/v1alpha1\n\n---\n" + old,
		"last":          body + "\n" + head + "\n",
		"windows lines": strings.ReplaceAll(old, "\n", "\r\n"),
		"next line":     "apiVersion:\n  thawtest/v1alpha1\n" + body,
	} {
		out, _, err := Migrate("p.yaml", []byte(doc))
		if err != nil || len(out) != len(doc) || strings.Count(string(out), spec.APIVersion) != 1 {
			t.Errorf("%s: %v\n%.120s", name, err, out)
		}
	}
	for name, doc := range map[string]string{
		"folded":  "apiVersion: >-\n  thawtest/v1alpha1\n" + body,
		"escaped": `apiVersion: "thawtest\/v1alpha1"` + "\n" + body,
	} {
		if _, _, err := Migrate("p.yaml", []byte(doc)); spec.CodeOf(err) != spec.CodeConfigInvalid || !strings.Contains(err.Error(), "by hand") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestMigrateJSON(t *testing.T) {
	doc := `{"kind": "RecoveryPlan", "metadata": {"name": "a", "labels": {"apiVersion": "thawtest/v1alpha1"}},
  "apiVersion" : "thawtest/v1alpha1", "spec": {"scope": "data",
  "sources": [{"id": "s", "adapter": "filesystem", "config": {"path": "b"}}], "environment": {"adapter": "data.local", "config": {}},
  "steps": [{"id": "x", "adapter": "archive.extract", "config": {}}], "checks": [{"id": "c", "adapter": "file.exists", "config": {}}],
  "policies": {"workload": "data-only", "productionAccess": "deny", "requiredCapabilities": [], "maxDuration": "1m", "maxBytes": 1, "maxFiles": 1},
  "cleanup": {"strategy": "always"}}}`
	out, _, err := Migrate("p.json", []byte(doc))
	if want := strings.Replace(doc, `"apiVersion" : "thawtest/v1alpha1"`, `"apiVersion" : "thawtest/v1alpha2"`, 1); err != nil || string(out) != want {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestMigrateRefusesUnknownVersions(t *testing.T) {
	for _, v := range []string{"thawtest/v1", "thawtest/v9alpha9", "other/v1alpha1", "1"} {
		_, _, err := Migrate("p.yaml", []byte(strings.Replace(released(t, "filesystem.v1alpha1.yaml"), "thawtest/v1alpha1", v, 1)))
		if spec.CodeOf(err) != spec.CodeVersionUnsupported {
			t.Errorf("%s: err = %v", v, err)
		}
	}
}

func FuzzMigrate(f *testing.F) {
	f.Add("p.yaml", []byte(released(f, "filesystem.v1alpha1.yaml")))
	f.Add("p.yaml", []byte("{ä: 1, apiVersion: thawtest/v1alpha1}"))
	f.Add("p.json", []byte(`{"apiVersion":"thawtest/v1alpha1"}`))
	f.Fuzz(func(t *testing.T, name string, data []byte) {
		out, _, err := Migrate(name, data)
		if err != nil {
			return
		}
		if p, err := Decode(name, out); err != nil || p.APIVersion != spec.APIVersion {
			t.Errorf("the migrated plan is not usable: %v", err)
		}
	})
}
