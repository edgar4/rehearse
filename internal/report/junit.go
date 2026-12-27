// SPDX-License-Identifier: Apache-2.0

package report

import (
	"encoding/xml"
	"fmt"
	"strconv"
	"time"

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

func (s *junitSuite) add(class, name string, ms int64, status spec.Status, code spec.Code, message string, required bool) {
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

// finish adds a last test case that carries the outcome of the whole run, so
// that no failure depends on a single check.
func (s *junitSuite) finish(objectives spec.ObjectiveResults, outcome spec.Outcome, exit int) ([]byte, error) {
	for _, o := range objectives.Set() {
		s.add("objective", o.ID, 0, o.Status, "", "the objective is "+string(o.Status), true)
	}
	status := spec.StatusPassed
	if exit != ExitPassed {
		status = spec.StatusError
		if outcome == spec.OutcomeFailed {
			status = spec.StatusFailed
		}
	}
	s.add("run", "outcome", 0, status, "", fmt.Sprintf("the outcome is %s (exit %d)", outcome, exit), true)
	s.Tests = len(s.Cases)
	b, err := xml.MarshalIndent(s, "", "  ")
	return append([]byte(xml.Header), append(b, '\n')...), err
}

func newSuite(name string, start, end time.Time) *junitSuite {
	return &junitSuite{Name: "thawtest." + name, Timestamp: start.Format("2006-01-02T15:04:05"), Time: seconds(end.Sub(start).Milliseconds())}
}

type junitResult struct {
	Type    string `xml:"type,attr,omitempty"`
	Message string `xml:"message,attr"`
}

func seconds(ms int64) string { return strconv.FormatFloat(float64(ms)/1000, 'f', 3, 64) }

// JUnit renders the report for CI systems.
func JUnit(r *spec.Report) ([]byte, error) {
	s := newSuite(r.PlanName, r.StartedAt, r.FinishedAt)
	for _, x := range r.Steps {
		s.add("step", x.ID, x.DurationMs, x.Status, x.Code, x.Message, x.Required)
	}
	for _, x := range r.Checks {
		s.add("check", x.ID, x.DurationMs, x.Status, x.Code, x.Message, x.Required)
	}
	return s.finish(r.Objectives, r.Outcome, r.ExitCode)
}

// JUnitRehearsal has one test case for every member.
func JUnitRehearsal(r *spec.RehearsalReport) ([]byte, error) {
	s := newSuite(r.Name, r.StartedAt, r.FinishedAt)
	for _, x := range r.Members {
		var took int64
		if x.Report != nil {
			took = x.Report.FinishedAt.Sub(x.Report.StartedAt).Milliseconds()
		}
		s.add("member", x.ID, took, x.Status, x.Code, x.Message, true)
	}
	return s.finish(r.Objectives, r.Outcome, r.ExitCode)
}
