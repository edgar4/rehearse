// SPDX-License-Identifier: Apache-2.0

package schemas

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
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
