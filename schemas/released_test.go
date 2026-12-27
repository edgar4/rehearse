// SPDX-License-Identifier: Apache-2.0

package schemas

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"

	"github.com/edgar4/thawtest/pkg/spec"
)

// Documents in these versions exist outside this repository. Never update the
// digests: a change needs a new version.
func TestReleasedSchemasNeverChange(t *testing.T) {
	for name, want := range map[string]string{
		"v1alpha1/adapter-manifest.schema.json": "26d60c20c051322be752b952dfbdcaba2dbbbfbb6e9c0ddbcdf89588a98d2ae9",
		"v1alpha1/builtin-configs.json":         "83e9d7a74d5e0ac6efe1b2230202d0249008323e0e933daff1be2a3085c21637",
		"v1alpha1/recovery-plan.schema.json":    "b4192b85f71e02e572ff66ff1b41c76c95aa8ed223366bbfc18704dfd100a3a6",
		"v1alpha1/report.schema.json":           "c82170f86c011b57cbb5c87aba9f6255621470cddd73181aa0c75ebd86617a0b",
		"v1alpha1/source-metadata.schema.json":  "6bc897f3b0f90893155a7cdcc2d64c9db9ddea94ce30609467bbe7eea6d93d5f",
		"v1alpha2/adapter-manifest.schema.json": "db63e8f3692a36b94b1a88a66f31ec8d13b97806736d3212f87d709d5b6da959",
		"v1alpha2/backup-catalog.schema.json":   "b32f1c33e958c2afbfebba356a889936a378cbe6d3737c1eed965766ceac11e7",
		"v1alpha2/recovery-plan.schema.json":    "188ebc8fa6b1060f72e45752a825dd5f8bc02c71f0d6c9a68cd6c320d82a2731",
		"v1alpha2/rehearsal-report.schema.json": "bb1a6eddba77e6216f0be398bd1616d7096145814d8f37931d5ae17301d93326",
		"v1alpha2/rehearsal.schema.json":        "8c538e9d49f9a56ed36e2af37664ea65ac096ee94f48d5b8dc30bc17cba51671",
		"v1alpha2/report.schema.json":           "155b02cd11fc18a18a55e718ef6f32b6830929a2b7a679406549e970c2ff71b2",
		"v1alpha3/recovery-plan.schema.json":    "386560d9db514810622c37536415dff5205863e6b8fd02db164fa3ead4801168",
	} {
		b, err := Bytes(name)
		if err != nil {
			t.Error(err)
			continue
		}
		if sum := sha256.Sum256(b); hex.EncodeToString(sum[:]) != want {
			t.Errorf("%s was changed after its release", name)
		}
	}
}

// Later versions can have more adapters, but no other settings for these.
func TestReleasedSettingsNeverChange(t *testing.T) {
	released, err := os.ReadFile("testdata/released/builtin-configs.v1alpha2.json")
	if err != nil {
		t.Fatal(err)
	}
	current, err := Bytes(BuiltinConfigs)
	if err != nil {
		t.Fatal(err)
	}
	var before, now map[string]any
	if err := errors.Join(json.Unmarshal(released, &before), json.Unmarshal(current, &now)); err != nil || len(before) == 0 {
		t.Fatal(err)
	}
	for name := range before {
		if !reflect.DeepEqual(before[name], now[name]) {
			t.Errorf("the settings of %s were changed after their release", name)
		}
	}
}

func TestReleasedReportIsReadable(t *testing.T) {
	b, err := os.ReadFile("testdata/released/report.1alpha1.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(ReportV1Alpha1, b); err != nil {
		t.Error(err)
	}
	if Validate(Report, b) == nil {
		t.Error("a report of an older version passed as the newest one")
	}
	var r spec.Report
	if err := json.Unmarshal(b, &r); err != nil || r.SchemaVersion != "1alpha1" || len(r.Steps) == 0 || r.Outcome == "" {
		t.Errorf("%v: %+v", err, r)
	}
}
