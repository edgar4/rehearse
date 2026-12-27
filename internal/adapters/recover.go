// SPDX-License-Identifier: Apache-2.0

package adapters

import (
	"archive/tar"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

// PostgresRecover restores a physical backup of PostgreSQL, applies incremental
// ones, and replays the write-ahead log up to the recovery point.
type PostgresRecover struct{}

var _ sdk.Step = PostgresRecover{}

func (PostgresRecover) Describe() sdk.Descriptor {
	return sdk.Descriptor{
		Name: "postgres.recover", Kind: sdk.KindStep, Version: version, Category: sdk.CategoryData,
		Requires: workload, SourceRefs: []string{"source"}, ImageRefs: []string{"image"},
		ConfigSchema: json.RawMessage(`{
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"image": {"type": "string", "maxLength": 400, "description": "the same major version as the backup"},
				"service": {` + servicePattern + `},
				"source": {"type": "string", "pattern": "^[a-z][a-z0-9-]{0,62}$", "description": "a source with a chain of backups, such as filesystem.chain"},
				"user": {"type": "string", "pattern": "^[A-Za-z_][A-Za-z0-9_-]{0,62}$", "default": "postgres", "description": "a superuser in the backup"},
				"storageBytes": {"type": "integer", "minimum": 67108864, "maximum": 1099511627776, "default": 1073741824, "description": "space for the backups, the logs and the database"},
				"storage": {` + storageSchema + `}
			},
			"required": ["image", "service", "source"]
		}`),
	}
}

const (
	postgresHome = "/var/lib/postgresql"

	unpackBackup = `mkdir -m 700 "$1" && tar -x -C "$1" -f - && chmod 700 "$1"`

	examineBackup = `cd "$1" && [ -f PG_VERSION ] && [ -f global/pg_control ] || exit 10
read -r have < PG_VERSION
[ "$have" -ge 14 ] || exit 11
[ "$have" = "$(postgres --version | sed 's/[^0-9]*\([0-9]*\).*/\1/')" ] || exit 12
[ ! -s tablespace_map ] && [ -z "$(ls -A pg_tblspc)" ] || exit 13`

	verifyBackup = `[ -f "$1/backup_manifest" ] && pg_verifybackup --no-parse-wal --quiet "$1" > /dev/null 2>&1`

	combineBackups = `command -v pg_combinebackup > /dev/null || exit 14
pg_combinebackup "$@" -o thawtest > /dev/null 2>&1 && rm -rf "$@"`

	unpackLogs = `mkdir archive && tar -x -C archive -f - || exit 1
for f in archive/*.gz; do [ ! -e "$f" ] || gzip -t "$f" || exit 1; done`

	configureServer = `cat > server.conf && cat > hba.conf <<END
local all all trust
host all all all trust
END
cd thawtest && rm -f postmaster.pid standby.signal && : > postgresql.auto.conf && touch recovery.signal || exit 1
echo "max_prepared_transactions = $(LC_ALL=C pg_controldata . | sed -n 's/^max_prepared_xacts setting: *//p')" >> ../server.conf`

	startServer = `rm -f server.log
pg_ctl start --silent --wait --timeout 86400 --pgdata "$PWD/thawtest" --log server.log --options "-c config_file=$PWD/server.conf" > /dev/null 2>&1
# pg_ctl does not wait for the end of the recovery if hot_standby is off.
while pg_ctl status --pgdata "$PWD/thawtest" > /dev/null; do
  if pg_isready --quiet; then
    # A damaged record looks like the end of the log.
    ! grep -q 'incorrect resource manager data checksum' server.log || exit 16
    ! grep -Eq 'LOG: .*(invalid|incorrect|unexpected pageaddr|out-of-|contrecord|too long|BKP|BLK|different database system)' server.log || exit 17
    exit 0
  fi
  sleep 0.2
done
grep -q 'before configured recovery target was reached' server.log && exit 15
grep -q 'WAL ends before\|requested WAL segment\|could not locate a valid checkpoint\|could not locate required checkpoint\|requested recovery stop point is before' server.log && exit 16
exit 1`
)

// endedEarly is no error if the log ended in what the backup itself contains.
const endedEarly = 17

var recoverErrors = map[int]error{
	10: spec.NewError(spec.CodeIntegrityMismatch, "the full backup is not a data folder of PostgreSQL, as pg_basebackup makes it"),
	11: spec.NewError(spec.CodeCapabilityUnavailable, "backups of PostgreSQL before version 14 are not supported"),
	12: spec.NewError(spec.CodeConfigInvalid, "the image has another major version of PostgreSQL than the backup"),
	13: spec.NewError(spec.CodeCapabilityUnavailable, "backups with tablespaces are not supported"),
	14: spec.NewError(spec.CodeCapabilityUnavailable, "incremental backups need an image with pg_combinebackup, which PostgreSQL has since version 17"),
	16: spec.NewError(spec.CodeIntegrityMismatch, "the write-ahead log does not have everything that the backup needs"),
}

// walFile finds the timeline and the position of a segment. The files that end
// a backup or start a timeline have no position.
var walFile = regexp.MustCompile(`^([0-9A-F]{8})(?:([0-9A-F]{16})|[0-9A-F]{16}\.[0-9A-F]{8}\.backup|(\.history))(?:\.gz)?$`)

// lastSegment gives the newest timeline and the position on it that a complete
// replay has to reach.
func lastSegment(logs []chainPart) (newest, last string, err error) {
	first, on := "", ""
	begins, ends, latest := map[string]string{}, map[string]string{}, map[string]time.Time{}
	known, used, seen := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, x := range logs {
		name := path.Base(x.File)
		m := walFile.FindStringSubmatch(name)
		file := strings.TrimSuffix(name, ".gz")
		if seen[file] {
			return "", "", spec.NewError(spec.CodeIntegrityMismatch, "two logs have the same name")
		}
		seen[file] = true
		switch {
		case m == nil:
			return "", "", spec.NewError(spec.CodeIntegrityMismatch, "a log does not have the name of a file of the write-ahead log")
		case m[3] != "":
			known[m[1]], newest = true, max(newest, m[1])
		case m[2] != "":
			if first == "" {
				first = m[1]
			}
			used[m[1]], newest, on = true, max(newest, m[1]), max(on, m[1])
			begins[m[1]] = min(cmp.Or(begins[m[1]], m[2]), m[2])
			ends[m[1]] = max(ends[m[1]], m[2])
			if x.RecoveredAt.After(latest[m[1]]) {
				latest[m[1]] = x.RecoveredAt
			}
		}
	}
	if on == "" && len(logs) > 0 {
		return "", "", spec.NewError(spec.CodeIntegrityMismatch, "the logs have no segment of the write-ahead log")
	}
	for timeline := range used {
		// Without this file, PostgreSQL would stay on the older timeline.
		if timeline != first && !known[timeline] {
			return "", "", spec.NewError(spec.CodeIntegrityMismatch, "the .history file of a timeline is missing in the logs")
		}
		// Two timelines can both have the segment in which they part.
		abandoned := latest[timeline].After(latest[on])
		for newer, begin := range begins {
			abandoned = abandoned || newer > timeline && ends[timeline] > begin
		}
		if abandoned {
			return "", "", spec.NewError(spec.CodeIntegrityMismatch, "an old primary went on after a failover; the catalog must not list logs that the newer timeline does not contain")
		}
	}
	return newest, ends[on], nil
}

func (PostgresRecover) Run(ctx context.Context, req sdk.StepRequest) error {
	var cfg struct {
		Image, Service, Source, User, Storage string
		StorageBytes                          int64
	}
	if err := json.Unmarshal(req.Config, &cfg); err != nil {
		return err
	}
	rt, err := runtimeOf(req.Workspace)
	if err != nil {
		return err
	}
	c, err := openChain(req.Workspace, cfg.Source)
	if err != nil {
		return err
	}
	defer c.Close()

	if err := rt.StartService(ctx, stored(sdk.Service{
		Name: cfg.Service, Image: cfg.Image, User: "postgres", Command: []string{"tail", "-f", "/dev/null"},
		Scratch: []sdk.Scratch{{Target: "/var/run/postgresql", Bytes: 1 << 20}, {Target: "/tmp", Bytes: 16 << 20}},
	}, cfg.Storage, sdk.Scratch{Target: postgresHome, Bytes: cfg.StorageBytes})); err != nil {
		return err
	}
	run := func(script string, stdin io.Reader, args ...string) (int, error) {
		res, err := rt.Exec(ctx, sdk.ExecRequest{Service: cfg.Service, Stdin: stdin, MaxOutput: maxSQLResult,
			Command: append([]string{"sh", "-c", "cd " + postgresHome + " || exit 1\n" + script, "sh"}, args...)})
		return res.ExitCode, err
	}
	must := func(what, script string, stdin io.Reader, args ...string) error {
		exit, err := run(script, stdin, args...)
		if err != nil || exit == 0 {
			return err
		}
		if known, ok := recoverErrors[exit]; ok {
			return known
		}
		return spec.NewError(spec.CodeIntegrityMismatch, what)
	}

	var folders []string
	backups := 0
	for backups < len(c.Parts) && c.Parts[backups].Type != spec.BackupLog {
		backups++
	}
	for i := range backups {
		folder := "thawtest"
		if backups > 1 {
			folder = fmt.Sprintf("backup-%d", i+1)
		}
		folders = append(folders, folder)
		in, err := c.open(ctx, i)
		if err != nil {
			return err
		}
		r, w := io.Pipe()
		checked := make(chan error, 1)
		go func() {
			err := copyBackup(w, in)
			w.CloseWithError(err)
			checked <- err
		}()
		err = must("a backup of the chain cannot be unpacked", unpackBackup, r, folder)
		r.Close()
		bad := <-checked
		if errors.Is(bad, io.ErrClosedPipe) {
			bad = nil
		}
		if err = errors.Join(in.failure(), bad, err); err != nil {
			return err
		}
	}
	if err := must("the full backup cannot be examined", examineBackup, nil, folders[0]); err != nil {
		return err
	}
	for _, folder := range folders {
		if err := must("a backup does not match its backup_manifest, or has none", verifyBackup, nil, folder); err != nil {
			return err
		}
	}
	if backups > 1 {
		if err := must("the incremental backups cannot be combined with the full one", combineBackups, nil, folders...); err != nil {
			return err
		}
		if err := must("the combined backup cannot be examined", examineBackup, nil, "thawtest"); err != nil {
			return err
		}
	}
	timeline, last, err := lastSegment(c.Parts[backups:])
	if err != nil {
		return err
	}
	r, w := io.Pipe()
	go func() { w.CloseWithError(c.packLogs(ctx, w, backups)) }()
	err = must("the logs cannot be unpacked", unpackLogs, r)
	r.Close()
	if err != nil {
		return err
	}
	server := `listen_addresses = '*'
hba_file = '` + postgresHome + `/hba.conf'
lc_messages = 'C'
hot_standby = off
archive_mode = off
restore_command = 'if [ -f "` + postgresHome + `/archive/%f.gz" ]; then gzip -dc "` + postgresHome + `/archive/%f.gz" > "%p"; else cp "` + postgresHome + `/archive/%f" "%p"; fi'
`
	stop := ""
	if c.Target != nil {
		stop = "recovery_target_action = promote\nrecovery_target_time = '" + c.Target.UTC().Format("2006-01-02 15:04:05.999999") + "+00'\n"
	}
	if err := must("the server cannot be configured", configureServer, strings.NewReader(server+stop)); err != nil {
		return err
	}
	exit, err := run(startServer, nil)
	if err != nil {
		return err
	}
	if exit == 15 && stop != "" {
		// Nothing was committed between the target and the end of the logs.
		stop = ""
		if err := must("the server cannot be configured", "sed -i /^recovery_target_/d server.conf", nil); err != nil {
			return err
		}
		if exit, err = run(startServer, nil); err != nil {
			return err
		}
	}
	if exit != 0 && exit != endedEarly {
		if known, ok := recoverErrors[exit]; ok {
			return known
		}
		return spec.NewError(spec.CodeIntegrityMismatch, "PostgreSQL could not recover from these backups")
	}
	if err := rt.WaitPort(ctx, cfg.Service, 5432); err != nil {
		return err
	}
	psql := func(sql string) (string, error) {
		res, err := rt.Exec(ctx, sdk.ExecRequest{Service: cfg.Service, MaxOutput: maxSQLResult,
			Command: []string{"psql", "--username", cfg.User, "--dbname", "template1", "--no-psqlrc", "--quiet", "--tuples-only", "--no-align", "--set", "ON_ERROR_STOP=1", "--command", sql}})
		if err == nil && res.ExitCode != 0 {
			err = spec.NewError(spec.CodeAdapterError, "the restored server refused a command; user must name a superuser in the backup")
		}
		return strings.TrimSpace(string(res.Stdout)), err
	}
	if last != "" {
		// The server started a new timeline. The last line of its history names
		// the one that it followed.
		followed, err := psql(`SELECT upper(lpad(to_hex((regexp_match(pg_read_file('pg_wal/' || substr(pg_walfile_name(pg_current_wal_lsn()), 1, 8) || '.history'), '(\d+)\t[^\n]*\s*$'))[1]::bigint), 8, '0'))`)
		if err != nil {
			return err
		}
		if followed != timeline {
			return spec.NewError(spec.CodeIntegrityMismatch, "PostgreSQL did not follow the newest timeline of the logs; the .history file of a timeline may be missing")
		}
	}
	if last != "" && stop == "" {
		// PostgreSQL treats a missing segment as the end of the log. At the
		// border of two segments, its versions disagree about the name.
		reached, err := psql("SELECT substr(pg_walfile_name(pg_last_wal_replay_lsn() - 1::numeric), 9)")
		if err != nil {
			return err
		}
		if reached < last {
			return spec.NewError(spec.CodeIntegrityMismatch, "the write-ahead log has a gap, so not all of it was replayed")
		}
		if reached == last && exit == endedEarly {
			return spec.NewError(spec.CodeIntegrityMismatch, "the last segment of the write-ahead log is damaged, so not all of it was replayed")
		}
	}
	_, err = psql("CREATE ROLE " + reader + " LOGIN; GRANT pg_read_all_data TO " + reader)
	return err
}

// maxBackupFiles is also the most that a plan can allow in its workspace.
const maxBackupFiles = 1_000_000

// copyBackup passes on only files and folders below the root of an archive.
func copyBackup(w io.Writer, r io.Reader) error {
	tr, tw := tar.NewReader(r), tar.NewWriter(w)
	seen := map[string]bool{}
	for n := 1; ; n++ {
		h, err := tr.Next()
		if err == io.EOF {
			if err := drain(r); err != nil {
				return err
			}
			return tw.Close()
		}
		if err != nil && !errors.Is(err, tar.ErrInsecurePath) {
			return damaged
		}
		name := path.Clean(h.Name)
		switch {
		case n > maxBackupFiles:
			return spec.NewError(spec.CodeLimitExceeded, "a backup has more than a million files")
		case h.Typeflag == tar.TypeSymlink && path.Dir(name) == "pg_tblspc":
			return recoverErrors[13]
		case h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeDir:
			return unsafeEntry(n, "is neither a file nor a folder")
		case err != nil || !fs.ValidPath(name):
			return unsafeEntry(n, "has an unsafe path")
		case seen[name]:
			return unsafeEntry(n, "is there twice")
		}
		seen[name] = true
		if name == "." {
			continue
		}
		// Every tar program understands this format.
		if err := tw.WriteHeader(&tar.Header{Typeflag: h.Typeflag, Name: name, Mode: h.Mode & 0o777, Size: h.Size, Format: tar.FormatGNU}); err != nil {
			return err
		}
		if _, err := io.Copy(tw, tr); err != nil {
			if errors.Is(err, io.ErrClosedPipe) {
				return err
			}
			return damaged
		}
	}
}

func (c *openedChain) packLogs(ctx context.Context, w io.Writer, from int) error {
	tw := tar.NewWriter(w)
	for i := from; i < len(c.Parts); i++ {
		x := c.Parts[i]
		if x.Type != spec.BackupLog {
			return notAChain
		}
		if err := tw.WriteHeader(&tar.Header{Name: path.Base(x.File), Mode: 0o600, Size: x.SizeBytes}); err != nil {
			return err
		}
		if _, err := io.Copy(tw, c.raw(ctx, i)); err != nil {
			return err
		}
	}
	return tw.Close()
}
