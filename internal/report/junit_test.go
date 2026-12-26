// SPDX-License-Identifier: Apache-2.0

package report

import (
	"encoding/xml"
	"testing"

	"github.com/edgar4/rehearse/pkg/spec"
)

func TestJUnitNeverHidesAFailure(t *testing.T) {
	for name, tt := range map[string]struct {
		change  func(*Evidence)
		bad     int
		skipped int
	}{
		"passed":             {func(*Evidence) {}, 0, 0},
		"failed check":       {set("must", spec.StatusFailed, spec.CodeAssertionFailed), 3, 0},
		"optional check":     {set("may", spec.StatusFailed, spec.CodeAssertionFailed), 0, 1},
		"unsafe":             {cause(spec.CodeUnsafePath), 1, 0},
		"unknown backup age": {point(nil), 2, 0},
		"cleanup":            {func(e *Evidence) { e.Cleanup.Status = spec.CleanupIncomplete }, 1, 0},
	} {
		e := evidence()
		tt.change(&e)
		r := Build(e)
		b, err := JUnit(r)
		if err != nil {
			t.Fatal(err)
		}
		var s junitSuite
		if err := xml.Unmarshal(b, &s); err != nil {
			t.Fatal(err)
		}
		if s.Failures+s.Errors != tt.bad || s.Skipped != tt.skipped || s.Tests != len(s.Cases) || (tt.bad == 0) != (r.ExitCode == 0) {
			t.Errorf("%s: exit %d, %s", name, r.ExitCode, b)
		}
	}
}
