// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

func moreSteps(ids ...string) string {
	var out strings.Builder
	for _, id := range ids {
		id, deps, _ := strings.Cut(id, "<")
		out.WriteString("    - id: " + id + "\n      adapter: archive.extract\n      dependsOn: [" + deps + "]\n      config: {source: files, destination: both/" + id + ", format: tar.gz}\n")
	}
	return out.String()
}

func status(rep *spec.Report) map[string]spec.Status {
	out := map[string]spec.Status{}
	for _, list := range [][]spec.TaskResult{rep.Steps, rep.Checks} {
		for _, r := range list {
			out[r.ID] = r.Status
		}
	}
	return out
}

// until waits for something that has to happen, however slow the machine is.
func until(ok func() bool) {
	for end := time.Now().Add(10 * time.Second); !ok() && time.Now().Before(end); {
		time.Sleep(time.Millisecond)
	}
}

func TestTasksRunAtTheSameTime(t *testing.T) {
	for _, limit := range []string{"1", "2", "4"} {
		l := newLab(t)
		l.edits = []string{"  checks:\n", moreSteps("a", "b", "c", "d", "e", "f") + "  checks:\n", "maxParallel: 1", "maxParallel: " + limit}
		var now, most atomic.Int32
		l.wrap = replace("archive.extract", fakeStep{f: func(context.Context) error {
			n := now.Add(1)
			for old := most.Load(); n > old && !most.CompareAndSwap(old, n); old = most.Load() {
			}
			until(func() bool { return most.Load() >= int32(limit[0]-'0') })
			time.Sleep(30 * time.Millisecond)
			now.Add(-1)
			return nil
		}})
		rep := l.must(0)
		if want := int32(limit[0] - '0'); most.Load() != want {
			t.Errorf("limit %s: %d ran at the same time", limit, most.Load())
		}
		if !strings.Contains(strings.Join(rep.Limitations, "\n"), map[string]string{"1": "one at a time", "2": "Up to 2 ", "4": "Up to 4 "}[limit]) {
			t.Errorf("limit %s: %q", limit, rep.Limitations)
		}
		l.clean()
	}
}

func TestAFailedStepLetsRunningOnesFinish(t *testing.T) {
	l := newLab(t)
	l.edits = []string{"  checks:\n", moreSteps("a", "b", "c<a", "d<b") + "  checks:\n", "maxParallel: 1", "maxParallel: 3"}
	var n atomic.Int32
	l.wrap = replace("archive.extract", fakeStep{f: func(context.Context) error {
		first := n.Add(1) == 1
		until(func() bool { return n.Load() == 3 })
		if first {
			return spec.NewError(spec.CodeIntegrityMismatch, "damaged")
		}
		time.Sleep(100 * time.Millisecond)
		return nil
	}})
	got := map[spec.Status]int{}
	for _, s := range status(l.must(1)) {
		got[s]++
	}
	if got[spec.StatusFailed] != 1 || got[spec.StatusPassed] != 2 || got[spec.StatusSkipped] != 5 {
		t.Errorf("results = %v", got)
	}
	l.clean()
}

func TestAFailedGateStopsOnlyWhatWaitsForIt(t *testing.T) {
	l := newLab(t)
	l.edits = []string{
		"  checks:\n", moreSteps("after<gate", "later<after") + "  checks:\n    - {id: gate, adapter: file.exists, dependsOn: [extract], config: {path: recovered/none}}\n",
		"    - id: file-present\n", "    - id: file-present\n      dependsOn: [extract]\n",
	}
	rep := l.must(1)
	want := map[string]spec.Status{"extract": "passed", "gate": "failed", "after": "skipped", "later": "skipped", "file-present": "passed", "file-integrity": "skipped", "nested-present": "skipped"}
	for id, s := range status(rep) {
		if s != want[id] {
			t.Errorf("%s: %s, want %s", id, s, want[id])
		}
	}
	for _, s := range rep.Steps[1:] {
		if !strings.Contains(s.Message, "check gate did not pass") {
			t.Errorf("%s: %q", s.ID, s.Message)
		}
	}
	if rep.RecoveryDurationMs != nil {
		t.Error("a recovery that was not finished has a duration")
	}
	l.clean()
}

func TestTheRecoveryTimeIncludesStepsAfterTheLastCheck(t *testing.T) {
	l := newLab(t)
	deps := "      dependsOn: [extract]\n"
	l.edits = []string{"  checks:\n", moreSteps("after<file-present") + "  checks:\n",
		"    - id: file-present\n", "    - id: file-present\n" + deps, "    - id: file-integrity\n", "    - id: file-integrity\n" + deps, "    - id: nested-present\n", "    - id: nested-present\n" + deps}
	var n atomic.Int32
	l.wrap = replace("archive.extract", fakeStep{f: func(context.Context) error {
		if n.Add(1) == 2 {
			time.Sleep(200 * time.Millisecond)
		}
		return nil
	}})
	if rep := l.must(0); rep.RecoveryDurationMs == nil || *rep.RecoveryDurationMs < 200 {
		t.Errorf("duration = %v", rep.RecoveryDurationMs)
	}
	l.clean()
}

func TestExternalDependenciesAreReported(t *testing.T) {
	l := newLab(t)
	l.edits = []string{"  objectives:\n", "  externalDependencies: [{name: Mail server}, {name: payments.example.com, step: extract}]\n  objectives:\n"}
	text := strings.Join(l.must(0).Limitations, "\n")
	if !strings.Contains(text, "Mail server was not available") || !strings.Contains(text, "payments.example.com has a stand-in in this plan (step extract)") {
		t.Errorf("limitations = %s", text)
	}
}

func TestSourcesOfOneSnapshotHaveACommonAge(t *testing.T) {
	for group, exit := range map[string]int{"": 6, "nightly": 0} {
		l := newLab(t)
		l.group = group
		l.edits = []string{"  environment:\n", "    - {id: second, adapter: filesystem, config: {path: fixtures/backup.tar.gz, metadata: fixtures/backup.metadata.json}}\n  environment:\n",
			"  checks:\n", "    - {id: other, adapter: archive.extract, config: {source: second, destination: other, format: tar.gz}}\n  checks:\n"}
		if rep := l.must(exit); exit == 0 && rep.Objectives.RPO.Status != spec.StatusPassed {
			t.Errorf("rpo = %+v", rep.Objectives.RPO)
		}
	}
}

type violated struct{ sdk.Environment }

type violatedSpace struct{ sdk.Workspace }

func (v violated) Prepare(ctx context.Context, req sdk.PrepareRequest) (sdk.Workspace, error) {
	w, err := v.Environment.Prepare(ctx, req)
	return violatedSpace{w}, err
}

func (v violatedSpace) Close() error {
	return errors.Join(spec.NewError(spec.CodeLimitExceeded, "too much disk"), v.Workspace.Close())
}

func TestAViolationThatNoTaskNoticedFailsTheRun(t *testing.T) {
	l := newLab(t)
	l.wrap = func(a sdk.Adapter) sdk.Adapter {
		if e, ok := a.(sdk.Environment); ok {
			return violated{e}
		}
		return a
	}
	if rep := l.must(3); rep.Causes[0].Code != spec.CodeLimitExceeded {
		t.Errorf("causes = %+v", rep.Causes)
	}
	l.clean()
}
