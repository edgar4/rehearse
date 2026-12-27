// SPDX-License-Identifier: Apache-2.0

package schemas

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/edgar4/thawtest/pkg/spec"
)

func sampleReport(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile("testdata/report.json")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSampleReportRoundTripsThroughGoTypes(t *testing.T) {
	want := sampleReport(t)
	b, _ := json.Marshal(want)
	if err := Validate(Report, b); err != nil {
		t.Fatal(err)
	}
	var r spec.Report
	if err := json.Unmarshal(b, &r); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(Report, b); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the Go types lost or added fields:\n got %v\nwant %v", got, want)
	}
}

func TestReportAllowsOneOutcomePerExitCode(t *testing.T) {
	allowed := map[string][]int{"passed": {0}, "failed": {1, 4}, "error": {3, 5}, "inconclusive": {6}, "cancelled": {130}}
	for outcome, codes := range allowed {
		for _, exit := range []int{0, 1, 2, 3, 4, 5, 6, 130} {
			ok := false
			for _, c := range codes {
				ok = ok || c == exit
			}
			r := sampleReport(t)
			r["outcome"], r["exitCode"] = outcome, exit
			b, _ := json.Marshal(r)
			if err := Validate(Report, b); (err == nil) != ok {
				t.Errorf("%s with exit %d: err = %v, want allowed = %v", outcome, exit, err, ok)
			}
		}
	}
}

func TestReportCausesMayBeRetryable(t *testing.T) {
	r := sampleReport(t)
	r["causes"] = []any{map[string]any{"code": "TIMEOUT", "message": "m", "stage": "fetch", "retryable": true}}
	b, _ := json.Marshal(r)
	if err := Validate(Report, b); err != nil {
		t.Error(err)
	}
}

func TestSourceMetadata(t *testing.T) {
	for doc, ok := range map[string]bool{
		`{"pointId":"a"}`: true,
		`{"pointId":"a","recoveredAt":"2026-01-02T03:04:05Z"}`: true,
		`{"recoveredAt":"2026-01-02T03:04:05Z"}`:               false,
		`{"pointId":"a","recoveredAt":"yesterday"}`:            false,
		`{"pointId":"a","sha256":"ABC"}`:                       false,
		`{"pointId":"a","note":"x"}`:                           false,
	} {
		if err := Validate(SourceMetadata, []byte(doc)); (err == nil) != ok {
			t.Errorf("%s: err = %v, want ok = %v", doc, err, ok)
		}
	}
}

func TestManifestMatchesGoType(t *testing.T) {
	b, err := json.Marshal(spec.Manifest{
		ManifestVersion: "1", Name: "example.verify", Kind: "verify", Version: "0.1.0",
		ProtocolVersions: []string{"1"}, Executable: "verify", ExecutableSHA256: strings.Repeat("a", 64),
		Platforms: []string{"linux/amd64"}, Capabilities: []string{}, RequiresCapabilities: []string{},
		ConfigSchema: json.RawMessage(`{"type":"object"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := Validate(Manifest, b); err != nil {
		t.Error(err)
	}
}

func TestErrorsNeverRepeatValues(t *testing.T) {
	err := Validate(SourceMetadata, []byte(`{"pointId":"a","sha256":"hunter2","recoveredAt":"hunter2"}`))
	if err == nil || strings.Contains(err.Error(), "hunter2") {
		t.Errorf("err = %v", err)
	}
}
