// SPDX-License-Identifier: Apache-2.0

package report

import (
	"encoding/xml"
	"fmt"
	"strconv"

	"github.com/edgar4/thawtest/pkg/spec"
)

type junitSuite struct {
	XMLName   xml.Name    `xml:"testsuite"`
	Name      string      `xml:"name,attr"`
	Tests     int         `xml:"tests,attr"`
	Failures  int         `xml:"failures,attr"`
	Errors    int         `xml:"errors,attr"`
	Skipped   int         `xml:"skipped,attr"`
	Time      string      `xml:"time,attr"`
	Timestamp string      `xml:"timestamp,attr"`
	Cases     []junitCase `xml:"testcase"`
}

type junitCase struct {
	Class   string       `xml:"classname,attr"`
	Name    string       `xml:"name,attr"`
	Time    string       `xml:"time,attr"`
	Failure *junitResult `xml:"failure"`
	Error   *junitResult `xml:"error"`
	Skipped *junitResult `xml:"skipped"`
}

type junitResult struct {
	Type    string `xml:"type,attr,omitempty"`
	Message string `xml:"message,attr"`
}

func seconds(ms int64) string { return strconv.FormatFloat(float64(ms)/1000, 'f', 3, 64) }

// JUnit renders the report for CI systems. The last test case always carries
// the outcome of the whole run, so that no failure depends on a single check.
func JUnit(r *spec.Report) ([]byte, error) {
	s := junitSuite{Name: "thawtest." + r.PlanName, Timestamp: r.StartedAt.Format("2006-01-02T15:04:05"),
		Time: seconds(r.FinishedAt.Sub(r.StartedAt).Milliseconds())}
	add := func(class, name string, ms int64, status spec.Status, code spec.Code, message string, required bool) {
		c := junitCase{Class: s.Name + "." + class, Name: name, Time: seconds(ms)}
		res := &junitResult{Type: string(code), Message: message}
		switch {
		case status == spec.StatusPassed:
		case !required:
			res.Message = "optional: " + message
			c.Skipped = res
			s.Skipped++
		case status == spec.StatusFailed:
			c.Failure = res
			s.Failures++
		default:
			c.Error = res
			s.Errors++
		}
		s.Cases = append(s.Cases, c)
	}
	for _, x := range r.Steps {
		add("step", x.ID, x.DurationMs, x.Status, x.Code, x.Message, x.Required)
	}
	for _, x := range r.Checks {
		add("check", x.ID, x.DurationMs, x.Status, x.Code, x.Message, x.Required)
	}
	for i, o := range []spec.ObjectiveResult{r.Objectives.RTO, r.Objectives.RPO} {
		if o.Status != spec.StatusNotApplicable {
			add("objective", []string{"rto", "rpo"}[i], 0, o.Status, "", "the objective is "+string(o.Status), true)
		}
	}
	status := spec.StatusPassed
	if r.ExitCode != ExitPassed {
		status = spec.StatusError
		if r.Outcome == spec.OutcomeFailed {
			status = spec.StatusFailed
		}
	}
	add("run", "outcome", 0, status, "", fmt.Sprintf("the outcome is %s (exit %d)", r.Outcome, r.ExitCode), true)
	s.Tests = len(s.Cases)
	b, err := xml.MarshalIndent(s, "", "  ")
	return append([]byte(xml.Header), append(b, '\n')...), err
}
