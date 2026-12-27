// SPDX-License-Identifier: Apache-2.0

package rehearsal

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/edgar4/thawtest/internal/journal"
	"github.com/edgar4/thawtest/internal/report"
	"github.com/edgar4/thawtest/pkg/spec"
)

func TestAddressesOfMachines(t *testing.T) {
	last := func(m Machine) string { return strings.Join(m.command([]string{"plans", "run", "x"}).Args, " ") }
	for in, want := range map[string]string{
		"a=local":                             "/bin/self plans run x --state-dir /state",
		"a=local:/other":                      "/bin/self plans run x --state-dir /other",
		"a=ssh://db":                          "-- db thawtest plans run x",
		"a=ssh://root@10.0.0.7:2222/srv/thaw": "-l root -p 2222 -- 10.0.0.7 thawtest plans run x --state-dir /srv/thaw",
		"a=ssh://[fe80::1]/":                  "-- fe80::1 thawtest plans run x",
		"a=ssh://win/C:/thaw":                 "-- win thawtest plans run x --state-dir C:/thaw",
	} {
		id, m, err := ParseMachine(in, "/bin/self", "/state", "thawtest")
		if err != nil || id != "a" || !strings.HasSuffix(last(m), want) {
			t.Errorf("%s: %v\n got %s\nwant %s", in, err, last(m), want)
		}
		if m.SSH != nil && !strings.Contains(last(m), " ControlPath=none ") {
			t.Errorf("%s could use an open connection: %s", in, last(m))
		}
	}
	for _, bad := range []string{
		"", "a", "a=", "A=local", "a=local:", "a=http://x", "a=ssh://", "a=ssh://-oProxyCommand=x", "a=ssh://x:y@host", "a=ssh://-l@host", "a=ssh://host:x",
		"a=ssh://host/a;b", "a=ssh://host/$(x)", "a=ssh://host/a%20b", "a=ssh://host/%60x%60", "a=ssh://host?x", "a=ssh://host#x", "a=ssh://ho%0ast", "a=ssh:host",
	} {
		if _, m, err := ParseMachine(bad, "/bin/self", "/state", "thawtest"); spec.CodeOf(err) != spec.CodeConfigInvalid {
			t.Errorf("%q was accepted: %v", bad, m)
		}
	}
	for address, same := range map[string]bool{"ssh://x@DB:22/other": true, "ssh://db:2222": false, "ssh://db2": false, "local": false} {
		_, a, _ := ParseMachine("a=ssh://db", "", "", "thawtest")
		_, b, err := ParseMachine("b="+address, "", "", "thawtest")
		if err != nil || (a.Address == b.Address) != same {
			t.Errorf("%s: %q, %v", address, b.Address, err)
		}
	}
	for _, bad := range []string{"", "-x", "a b", "a;b", "a'b", "a\nb"} {
		if _, _, err := ParseMachine("a=ssh://host", "/bin/self", "", bad); err == nil {
			t.Errorf("the program %q was accepted", bad)
		}
	}
}

func TestOrderOfMembers(t *testing.T) {
	m := func(id, deps string) spec.Member {
		return spec.Member{ID: id, Machine: "x", Plan: "p", DependsOn: strings.Fields(deps)}
	}
	for name, tt := range map[string]struct {
		members []spec.Member
		want    string
	}{
		"dependencies first": {[]spec.Member{m("c", "b a"), m("b", "a"), m("a", ""), m("d", "")}, "a b c d"},
		"circle":             {[]spec.Member{m("a", "b"), m("b", "a"), m("c", "")}, ""},
		"itself":             {[]spec.Member{m("a", "a")}, ""},
		"unknown":            {[]spec.Member{m("a", "z")}, ""},
		"twice":              {[]spec.Member{m("a", ""), m("a", "")}, ""},
		"unknown machine":    {[]spec.Member{{ID: "a", Machine: "y"}}, ""},
	} {
		order, err := Check(&spec.Rehearsal{Spec: spec.RehearsalSpec{Members: tt.members}}, map[string]Machine{"x": {}})
		var got []string
		for _, x := range order {
			got = append(got, x.ID)
		}
		if strings.Join(got, " ") != tt.want || (err == nil) != (tt.want != "") {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}

func TestDiagnosticsOfAMember(t *testing.T) {
	var out bytes.Buffer
	var ids []string
	d := &diagnostics{prefix: "db", out: &out, started: func(id string) { ids = append(ids, id) }}
	id := "run-" + strings.Repeat("a", 26)
	for _, b := range []byte("\x1b[31mhello\r\nrun " + id + "\nrun run-" + strings.Repeat("b", 26) + "\nerror POLICY_DENIED: no") {
		d.Write([]byte{b})
	}
	d.flush()
	if d.runID != id || len(ids) != 1 || d.refused != spec.CodePolicyDenied || !strings.HasPrefix(out.String(), "db | [31mhello\ndb | run ") {
		t.Errorf("%+v %v %q", d, ids, out.String())
	}
	d.Write(bytes.Repeat([]byte("x"), 4<<20))
	if out.Len() > maxLog+5000 {
		t.Errorf("%d bytes of log", out.Len())
	}
}

func TestPruneKeepsWhatIsActive(t *testing.T) {
	s, err := journal.Open(filepath.Join(t.TempDir(), "state"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	now := time.Now()
	encode := func(letter string, at time.Time) (string, []byte) {
		id := "rehearsal-" + strings.Repeat(letter, 26)
		b, err := report.EncodeRehearsal(report.BuildRehearsal(report.RehearsalEvidence{ID: id, SHA256: strings.Repeat("a", 64), EngineVersion: "x",
			Rehearsal: &spec.Rehearsal{Metadata: spec.Metadata{Name: "x"}}, StartedAt: at, FinishedAt: at,
			Results: []spec.MemberResult{{ID: "a", Machine: "m", Plan: "p", Status: spec.StatusSkipped, Code: spec.CodeEvidenceUnknown}}}))
		if err != nil {
			t.Fatal(err)
		}
		return id, b
	}
	store := func(letter string, at time.Time) string {
		id, b := encode(letter, at)
		if err := s.WriteFile(file(id), b); err != nil {
			t.Fatal(err)
		}
		return id
	}
	damaged, b := encode("d", now)
	for name, content := range map[string]string{
		"nothing in it":           `{"rehearsalId": "` + damaged + `"}`,
		"passed without a report": strings.Replace(string(b), `"status": "skipped"`, `"status": "passed"`, 1),
		"empty report":            strings.Replace(string(b), `"status": "skipped"`, `"report": {}, "status": "skipped"`, 1),
	} {
		if err := s.WriteFile(file(damaged), []byte(content)); err != nil {
			t.Fatal(err)
		}
		if _, _, err := Read(s, damaged); spec.CodeOf(err) != spec.CodeJournalError || content == string(b) {
			t.Errorf("%s: %v", name, err)
		}
	}
	old, active, fresh := store("a", now.Add(-48*time.Hour)), store("b", now.Add(-48*time.Hour)), store("c", now)
	lock, err := s.Exclusive(active)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	for _, dryRun := range []bool{true, false} {
		if ids, err := Prune(s, now.Add(-time.Hour), dryRun); err != nil || len(ids) != 1 || ids[0] != old {
			t.Errorf("%v, %v", ids, err)
		}
	}
	all, err := List(s)
	if err != nil || len(all) != 2 || all[0].RehearsalID != fresh {
		t.Errorf("%v, %v", all, err)
	}
}

func TestPartOfAReportIsNoReport(t *testing.T) {
	x := spec.Member{ID: "a", Plan: "p"}
	d := &diagnostics{runID: "run-" + strings.Repeat("a", 26)}
	for exit, want := range map[int]spec.Code{255: spec.CodeMachineUnavailable, -1: spec.CodeMachineUnavailable, 0: spec.CodeAdapterError} {
		if r := (Machine{}).result(x, nil, answer{b: []byte(`{"schemaVersion": "1alpha2", "runId"`)}, exit, d); r.Code != want || r.Status != spec.StatusError {
			t.Errorf("exit %d: %+v", exit, r)
		}
	}
}
