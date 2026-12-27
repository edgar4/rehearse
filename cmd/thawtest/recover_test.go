// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/edgar4/thawtest/internal/fixture"
	"github.com/edgar4/thawtest/internal/journal"
	"github.com/edgar4/thawtest/pkg/spec"
)

const postgres15Image = "postgres@sha256:fe0737ba566a2c5b2a28f34433c0a423261900ec17b9bf7ad115e1aae7e57f1b" // 15-alpine

// primary is a PostgreSQL server that is backed up with the scripts in
// examples/point-in-time.
type primary struct {
	t    *testing.T
	name string
}

func (p *primary) exec(command ...string) string {
	p.t.Helper()
	return containers(p.t, append([]string{"exec", "--user", "postgres", p.name}, command...)...)
}

func (p *primary) sql(query string) string {
	p.t.Helper()
	return p.exec("psql", "--no-psqlrc", "--quiet", "--tuples-only", "--no-align", "--set", "ON_ERROR_STOP=1", "--command", query)
}

func (p *primary) now() time.Time {
	p.t.Helper()
	at, err := time.Parse(time.RFC3339Nano, p.sql(`SELECT to_char(clock_timestamp() AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"')`))
	if err != nil {
		p.t.Fatal(err)
	}
	return at
}

func startPrimary(t *testing.T, image string, incremental bool) *primary {
	t.Helper()
	p := &primary{t: t, name: "thawtest-primary-" + strings.ToLower(journal.NewRunID())}
	args := []string{"run", "--detach", "--pull", "never", "--network", "none", "--name", p.name, "--env", "POSTGRES_HOST_AUTH_METHOD=trust", "--env", "BACKUPS=/tmp/backups", image,
		"postgres", "-c", "archive_mode=on", "-c", "archive_command=sh /tmp/scripts/archive-wal.sh %p %f"}
	if incremental {
		args = append(args, "-c", "summarize_wal=on")
	}
	containers(t, args...)
	t.Cleanup(func() { containers(t, "rm", "--force", "--volumes", p.name) })
	for i := 0; ; i++ {
		// The server that initializes the database does not listen on TCP.
		if exec.Command("docker", "exec", p.name, "pg_isready", "--host", "127.0.0.1").Run() == nil {
			containers(t, "exec", "--user", "postgres", p.name, "mkdir", "/tmp/backups")
			containers(t, "cp", "../../examples/point-in-time", p.name+":/tmp/scripts")
			return p
		}
		if i == 100 {
			t.Fatal("PostgreSQL did not start")
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// archive closes the current segment and waits until it has been archived.
func (p *primary) archive() string {
	p.t.Helper()
	name := p.sql("SELECT pg_walfile_name(pg_switch_wal())")
	p.archived(name)
	return name
}

func (p *primary) archived(name string) {
	p.t.Helper()
	for i := 0; exec.Command("docker", "exec", p.name, "test", "-e", "/tmp/backups/"+name+".gz").Run() != nil; i++ {
		if i == 200 {
			p.t.Fatal("the log was not archived")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// scripts repeats what was done already, and tries to replace it.
func (p *primary) scripts(segment string) {
	p.t.Helper()
	again := func(prepare string) error {
		return exec.Command("docker", "exec", "--user", "postgres", p.name, "sh", "-c",
			`cd /tmp/backups && gzip -dc "$1.gz" > /tmp/segment && cp "$1.gz" /tmp/good.gz && `+prepare+` && sh /tmp/scripts/archive-wal.sh /tmp/segment "$1"; exit=$?; cp /tmp/good.gz "$1.gz"; exit $exit`, "sh", segment).Run()
	}
	if err := again("true"); err != nil {
		p.t.Errorf("archiving a segment again: %v", err)
	}
	for _, change := range []string{`echo x >> /tmp/segment`, `head -c -4 /tmp/good.gz > "$1.gz"`} {
		if again(change) == nil {
			p.t.Errorf("%s: accepted", change)
		}
	}
	if exec.Command("docker", "exec", "--user", "postgres", p.name, "sh", "/tmp/scripts/base-backup.sh", "full").Run() == nil {
		p.t.Error("a backup was replaced")
	}
	p.exec("test", "-s", "/tmp/backups/full.tar.gz", "-a", "-s", "/tmp/backups/full.manifest")
	if exec.Command("docker", "exec", "--user", "postgres", p.name, "sh", "/tmp/scripts/base-backup.sh", `a"b`).Run() == nil {
		p.t.Error("an ID that breaks the catalog was accepted")
	}
	lost := `mkdir /tmp/lost && cd /tmp/lost && export BACKUPS=/tmp/lost && sh /tmp/scripts/archive-wal.sh /tmp/segment "$1" && rm catalog.list && `
	if out, err := exec.Command("docker", "exec", "--user", "postgres", p.name, "sh", "-c", lost+
		`sh /tmp/scripts/archive-wal.sh /tmp/segment "$1" && [ "$(wc -l < catalog.list)" = 1 ] && rm catalog.list && echo x > other && ! sh /tmp/scripts/archive-wal.sh other "$1"`, "sh", segment).CombinedOutput(); err != nil {
		p.t.Errorf("a lost catalog: %v\n%s", err, out)
	}
	if out, err := exec.Command("docker", "exec", "--user", "postgres", p.name, "sh", "-c", `cd /tmp/lost && export BACKUPS=/tmp/lost && printf '{"id":"%s","type":"lo' "$1" > catalog.list &&
sh /tmp/scripts/archive-wal.sh /tmp/segment "$1" && [ "$(grep -c '"id"' catalog.json)" = 1 ] && grep -q '"type":"log"' catalog.json && [ "$(stat -c %a "$1.gz" catalog.json | sort -u)" = 600 ]`, "sh", segment).CombinedOutput(); err != nil {
		p.t.Errorf("a line that was cut off: %v\n%s", err, out)
	}
}

// failover promotes a copy of the server, which starts a new timeline, and
// adds one row there.
func (p *primary) failover() {
	p.t.Helper()
	p.exec("pg_basebackup", "--pgdata", "/tmp/second", "--checkpoint", "fast", "--write-recovery-conf")
	p.exec("pg_ctl", "--pgdata", "/tmp/second", "--log", "/tmp/second.log", "--wait", "--options",
		"-p 5433 -c archive_mode=on -c archive_command='sh /tmp/scripts/archive-wal.sh %p %f'", "start")
	p.exec("pg_ctl", "--pgdata", "/tmp/second", "--wait", "promote")
	second := func(query string) string {
		return p.exec("psql", "--port", "5433", "--no-psqlrc", "--quiet", "--tuples-only", "--no-align", "--set", "ON_ERROR_STOP=1", "--command", query)
	}
	second("INSERT INTO t (name) VALUES ('h')")
	p.archived(second("SELECT pg_walfile_name(pg_switch_wal())"))
}

// damaged gives the catalog with other content for one of its entries.
func damaged(entries []spec.CatalogEntry, i int, content []byte) []spec.CatalogEntry {
	entries = slices.Clone(entries)
	entries[i].SHA256, entries[i].SizeBytes = fmt.Sprintf("%x", sha256.Sum256(content)), int64(len(content))
	return entries
}

// cutLog removes the last record of a segment.
func cutLog(t *testing.T, b []byte) []byte {
	b = unzip(t, b)
	end := len(bytes.TrimRight(b, "\x00"))
	clear(b[end-20 : end])
	return zip(t, b)
}

// withoutTable removes a file of the database from a backup.
func withoutTable(t *testing.T, b []byte) []byte {
	var out bytes.Buffer
	w, removed := tar.NewWriter(&out), false
	for r := tar.NewReader(bytes.NewReader(unzip(t, b))); ; {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if !removed && strings.HasPrefix(h.Name, "./base/") && h.Typeflag == tar.TypeReg {
			removed = true
			continue
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.Copy(w, r); err != nil {
			t.Fatal(err)
		}
	}
	w.Close()
	return zip(t, out.Bytes())
}

func unzip(t *testing.T, b []byte) []byte {
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	if b, err = io.ReadAll(r); err != nil {
		t.Fatal(err)
	}
	return b
}

func zip(t *testing.T, b []byte) []byte {
	var out bytes.Buffer
	w, _ := gzip.NewWriterLevel(&out, gzip.BestSpeed)
	w.Write(b)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

func (p *primary) insert(name string) time.Time {
	p.t.Helper()
	p.sql("INSERT INTO t (name) VALUES ('" + name + "')")
	time.Sleep(20 * time.Millisecond)
	at := p.now()
	time.Sleep(20 * time.Millisecond)
	return at
}

func TestApplicationPointInTime(t *testing.T) {
	for name, image := range map[string]string{"15": postgres15Image, "17 with incremental backups": postgresImage} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			needImages(t, image, redisImage)
			incremental := image == postgresImage
			p := startPrimary(t, image, incremental)
			p.sql("CREATE TABLE t (id serial, name text)")
			p.insert("a")
			p.exec("sh", "/tmp/scripts/base-backup.sh", "full")
			p.insert("b")
			p.scripts(p.archive())
			if incremental {
				p.insert("c")
				p.exec("sh", "/tmp/scripts/base-backup.sh", "one", "full")
				p.insert("d")
				p.exec("sh", "/tmp/scripts/base-backup.sh", "two", "one")
			} else {
				p.insert("c")
				p.insert("d")
			}
			afterE := p.insert("e")
			p.archive()
			p.insert("f")
			p.archive()
			p.insert("g")
			time.Sleep(1100 * time.Millisecond)
			afterG := p.now()
			time.Sleep(2100 * time.Millisecond)
			p.archive()
			dir := filepath.Join(t.TempDir(), "backups")
			containers(t, "cp", p.name+":/tmp/backups", dir)
			var catalog, later spec.BackupCatalog
			if err := json.Unmarshal(read(t, filepath.Join(dir, "catalog.json")), &catalog); err != nil {
				t.Fatal(err)
			}
			p.failover()
			dir = filepath.Join(t.TempDir(), "later")
			containers(t, "cp", p.name+":/tmp/backups", dir)
			if err := json.Unmarshal(read(t, filepath.Join(dir, "catalog.json")), &later); err != nil {
				t.Fatal(err)
			}
			history := slices.IndexFunc(later.Backups, func(e spec.CatalogEntry) bool { return e.ID == "00000002.history" })
			if history < 1 || !later.Backups[history].RecoveredAt.Equal(later.Backups[history-1].RecoveredAt) || slices.ContainsFunc(later.Backups, func(e spec.CatalogEntry) bool { return strings.HasSuffix(e.ID, ".partial") }) {
				t.Errorf("the start of a timeline: %+v", later.Backups)
			}
			last := slices.IndexFunc(catalog.Backups, func(e spec.CatalogEntry) bool {
				return !slices.ContainsFunc(catalog.Backups, func(o spec.CatalogEntry) bool {
					return o.Type == spec.BackupLog && (e.Type != spec.BackupLog || o.Parent == e.ID)
				})
			})
			gap := slices.Clone(catalog.Backups)
			missing := slices.IndexFunc(gap, func(e spec.CatalogEntry) bool { return e.ID == gap[last].Parent })
			gap[last].Parent = gap[missing].Parent
			gap = slices.Delete(gap, missing, missing+1)
			cut := cutLog(t, read(t, filepath.Join(dir, catalog.Backups[last].Path)))
			full := slices.IndexFunc(catalog.Backups, func(e spec.CatalogEntry) bool { return e.Type == spec.BackupFull })
			unknown := slices.Clone(later.Backups)
			for i := range unknown {
				if unknown[i].Parent == "00000002.history" {
					unknown[i].Parent = unknown[history].Parent
				}
			}
			unknown = slices.Delete(unknown, history, history+1)
			partial := withoutTable(t, read(t, filepath.Join(dir, catalog.Backups[full].Path)))

			for name, tt := range map[string]struct {
				entries  []spec.CatalogEntry
				target   *time.Time
				expected string
				problem  string
				replace  []byte
			}{
				"everything":            {catalog.Backups, nil, "a,b,c,d,e,f,g", "", nil},
				"a moment":              {catalog.Backups, &afterE, "a,b,c,d,e", "", nil},
				"after the last change": {catalog.Backups, &afterG, "a,b,c,d,e,f,g", "", nil},
				"after a failover":      {later.Backups, nil, "a,b,c,d,e,f,g,h", "", nil},
				"an unknown timeline":   {unknown, nil, "", ".history", nil},
				"a gap in the log":      {gap, nil, "", "gap", nil},
				"a damaged end":         {damaged(catalog.Backups, last, cut), nil, "", "last segment", cut},
				"a file is missing":     {damaged(catalog.Backups, full, partial), nil, "", "backup_manifest", partial},
			} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					target := ""
					if tt.target != nil {
						target = "  recoveryPoint: {time: \"" + tt.target.Format(time.RFC3339Nano) + "\"}\n  objectives: {rpo: 1s}\n"
					}
					s, flags := containerPlan(t, nil, target+`
  steps:
    - {id: db, adapter: postgres.recover, config: {image: `+image+`, service: db, source: backup, storage: disk}}
  checks:
    - {id: rows, adapter: sql.query, config: {service: db, database: postgres, query: "SELECT string_agg(name, ',' ORDER BY id) FROM t", expected: "`+tt.expected+`"}}
    - {id: x, adapter: container.check, config: {service: db, command: ["true"], expected: ""}}`, image)
					plan := read(t, filepath.Join(s.dir, "thawtest.yaml"))
					s.write("thawtest.yaml", []byte(strings.NewReplacer("{id: backup, adapter: filesystem, config: {path: fixtures/backup}}", "{id: backup, adapter: filesystem.chain, config: {catalog: fixtures/catalog.json}}", "maxBytes: 1073741824", "maxBytes: 4294967296").Replace(string(plan))))
					for _, e := range tt.entries {
						content := read(t, filepath.Join(dir, e.Path))
						if int64(len(content)) != e.SizeBytes {
							content = tt.replace
						}
						s.write("fixtures/"+e.Path, content)
					}
					b, err := json.Marshal(spec.BackupCatalog{Version: "1", Backups: tt.entries})
					if err != nil {
						t.Fatal(err)
					}
					s.write("fixtures/catalog.json", b)
					r, rep := s.run(flags...)
					exit := 0
					if tt.problem != "" {
						exit = 1
					}
					if r.exit != exit || len(rep.RecoveryPoints) != 1 || len(rep.RecoveryPoints[0].Parts) < 2 {
						t.Fatalf("exit %d\n%s\n%s", r.exit, r.stdout, r.stderr)
					}
					at := rep.RecoveryPoints[0].RecoveredAt
					if tt.target != nil && !at.Equal(*tt.target) {
						t.Errorf("recovered to %s instead of %s", at, tt.target)
					}
					if !strings.Contains(stepByID(rep, "db").Message, tt.problem) {
						t.Error(stepByID(rep, "db").Message)
					}
					if left := owned(t, rep.RunID); left != "" {
						t.Errorf("left behind: %s", left)
					}
					t.Log(fmt.Sprintf("%d parts, %s", len(rep.RecoveryPoints[0].Parts), time.Duration(stepByID(rep, "db").DurationMs)*time.Millisecond))
				})
			}
		})
	}
}

func TestTargetTimeOfARun(t *testing.T) {
	made := time.Date(2026, 1, 31, 2, 0, 0, 0, time.UTC)
	s := setup(t, fixture.Default, made, "  objectives:\n", "  recoveryPoint: {time: 2026-01-31T09:30:00Z}\n  objectives:\n")
	if r := s.exec("plan"); r.exit != 0 || !strings.Contains(r.stdout, "2026-01-31T09:30:00Z") {
		t.Errorf("plan: %+v", r)
	}
	for _, tt := range []struct {
		flags []string
		exit  int
		at    time.Time
	}{
		{nil, 0, made.Add(7*time.Hour + 30*time.Minute)},
		{[]string{"--target-time", "2026-01-31T04:00:00+01:00"}, 0, made.Add(time.Hour)},
		{[]string{"--target-time", "2026-01-31T01:59:59Z"}, 3, made.Add(-time.Second)},
	} {
		r, rep := s.run(tt.flags...)
		if h := s.exec("history", "--format", "json", "--state-dir", "state"); tt.exit == 0 && tt.flags != nil {
			var runs []struct{ BackupAgeMs int64 }
			if err := json.Unmarshal([]byte(h.stdout), &runs); err != nil || len(runs) == 0 || time.Duration(runs[0].BackupAgeMs)*time.Millisecond < rep.StartedAt.Sub(made)-time.Second {
				t.Errorf("age of the backup: %s, %v", h.stdout, err)
			}
		}
		if r.exit != tt.exit || rep.RecoveryTarget == nil || !rep.RecoveryTarget.Equal(tt.at) {
			t.Errorf("%v: exit %d, target %v\n%s", tt.flags, r.exit, rep.RecoveryTarget, r.stderr)
		}
	}
	for _, bad := range []string{"", "yesterday", "2026-01-31", "2999-01-01T00:00:00Z"} {
		if r, _ := s.run("--target-time", bad); r.exit != 2 {
			t.Errorf("%s: %+v", bad, r)
		}
	}
	s = setup(t, fixture.Default, made, "        metadata: fixtures/backup.metadata.json\n", "")
	if r, _ := s.run("--target-time", "2026-01-31T09:30:00Z"); r.exit != 2 || !strings.Contains(r.stderr, "metadata") {
		t.Errorf("a source without a time: %+v", r)
	}
}
