// SPDX-License-Identifier: Apache-2.0

package adapters

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

func at(minute int) *time.Time {
	t := time.Date(2026, 1, 1, 0, minute, 0, 0, time.UTC)
	return &t
}

func entry(id, kind, link string, minute int) spec.CatalogEntry {
	e := spec.CatalogEntry{ID: id, Type: kind, Path: "files/" + id, RecoveredAt: *at(minute), SHA256: sum([]byte(id)), SizeBytes: int64(len(id))}
	if kind == spec.BackupFull {
		e.FirstLog = link
	} else {
		e.Parent = link
	}
	return e
}

func encode(t *testing.T, entries ...spec.CatalogEntry) []byte {
	t.Helper()
	b, err := json.Marshal(spec.BackupCatalog{Version: "1", Backups: entries})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestChoiceOfAChain(t *testing.T) {
	second := entry("i2", "incremental", "i1", 40)
	second.FirstLog = "w4"
	entries := []spec.CatalogEntry{
		entry("f1", "full", "w1", 10), entry("w1", "log", "", 12), entry("w2", "log", "w1", 15), entry("w3", "log", "w2", 30),
		entry("i1", "incremental", "f1", 20), second, entry("w4", "log", "w3", 45), entry("w6", "log", "w5", 60),
	}
	for name, tt := range map[string]struct {
		target *time.Time
		want   string
		at     int
		stop   bool
	}{
		"newest":               {nil, "f1 i1 i2 w4", 45, false},
		"before every backup":  {at(9), "", 0, false},
		"exactly a backup":     {at(10), "f1 w1", 10, true},
		"between two logs":     {at(13), "f1 w1 w2", 13, true},
		"exactly a log":        {at(15), "f1 w1 w2", 15, true},
		"backup without a log": {at(35), "f1 i1", 20, true},
		"after the last log":   {at(50), "f1 i1 i2 w4", 45, true},
		"in the last log":      {at(44), "f1 i1 i2 w4", 44, true},
	} {
		c, _, err := choose(&spec.BackupCatalog{Backups: entries}, tt.target)
		if tt.want == "" {
			if spec.CodeOf(err) != spec.CodeSourceUnavailable {
				t.Errorf("%s: %v", name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var got []string
		for _, p := range c.Parts {
			got = append(got, p.ID)
		}
		if s := strings.Join(got, " "); s != tt.want || !c.RecoveredAt.Equal(*at(tt.at)) || (c.Target != nil) != tt.stop {
			t.Errorf("%s: %s at %s, stop %v", name, s, c.RecoveredAt, c.Target)
		}
	}
	older := []spec.CatalogEntry{entry("f", "full", "w", 10), entry("w", "log", "", 8)}
	if c, _, err := choose(&spec.BackupCatalog{Backups: older}, nil); err != nil || !c.RecoveredAt.Equal(*at(8)) {
		t.Errorf("log that ends before the backup: %+v, %v", c, err)
	}
	for name, bad := range map[string][]spec.CatalogEntry{
		"twice":            {entry("a", "full", "", 1), entry("a", "full", "", 2)},
		"missing parent":   {entry("a", "incremental", "x", 1)},
		"log as parent":    {entry("w", "log", "", 1), entry("a", "incremental", "w", 1)},
		"circle":           {entry("a", "incremental", "b", 1), entry("b", "incremental", "a", 1)},
		"newer parent":     {entry("f", "full", "", 1), entry("p", "incremental", "f", 3), entry("a", "incremental", "p", 4), entry("p2", "full", "", 9), entry("b", "incremental", "p2", 9), entry("c", "incremental", "late", 9), entry("late", "full", "", 10), entry("d", "incremental", "late2", 11), entry("late2", "full", "", 12), entry("z", "incremental", "late3", 13), entry("late3", "log", "", 14)},
		"fork":             {entry("a", "full", "w", 1), entry("w", "log", "", 2), entry("x", "log", "w", 3), entry("y", "log", "w", 3)},
		"missing log":      {entry("a", "full", "w", 1)},
		"path out of here": {{ID: "a", Type: "full", Path: "../a", RecoveredAt: *at(1)}},
	} {
		if _, _, err := choose(&spec.BackupCatalog{Backups: bad}, nil); spec.CodeOf(err) != spec.CodeAdapterError {
			t.Errorf("%s: %v", name, err)
		}
	}
	long := []spec.CatalogEntry{entry("f", "full", "w0", 1), entry("w0", "log", "", 1)}
	for i := range 5000 {
		long = append(long, entry(fmt.Sprintf("w%d", i+1), "log", fmt.Sprintf("w%d", i), 1))
	}
	if _, _, err := choose(&spec.BackupCatalog{Backups: long}, nil); spec.CodeOf(err) != spec.CodeLimitExceeded {
		t.Errorf("long chain: %v", err)
	}
}

func TestCatalogsAreChecked(t *testing.T) {
	full := entry("a", "full", "", 1)
	full.Parent = "x"
	log := entry("w", "log", "", 1)
	log.FirstLog = "w"
	for name, text := range map[string]string{
		"not JSON": `{`, "duplicate key": `{"version":"1","version":"1","backups":[]}`, "empty": `{"version":"1","backups":[]}`,
		"full with parent": string(encode(t, full)), "log with a first log": string(encode(t, log)), "incremental without parent": string(encode(t, entry("a", "incremental", "", 1))),
	} {
		if _, err := readCatalog(strings.NewReader(text)); spec.CodeOf(err) != spec.CodeAdapterError {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := readCatalog(strings.NewReader(`{"version":"2","more":{}}`)); spec.CodeOf(err) != spec.CodeVersionUnsupported {
		t.Errorf("a newer version: %v", err)
	}
	if _, err := readCatalog(strings.NewReader(`{"version":"1","backups":[],"/srv/secret/backup":1}`)); err == nil || strings.Contains(err.Error(), "secret") {
		t.Errorf("the error shows the catalog: %v", err)
	}
}

// fetched runs a chain source and stores its artifact in a new workspace.
func fetched(t *testing.T, s sdk.Source, config string, target *time.Time, secret func(string) ([]byte, error)) (sdk.Workspace, sdk.Point, error) {
	t.Helper()
	p, err := s.Discover(context.Background(), sdk.DiscoverRequest{Config: json.RawMessage(config), Open: openAny, MaxBytes: 1 << 20, Target: target, Credential: secret})
	if err != nil {
		return nil, p, err
	}
	_, w := space(t, 1<<20, 100)
	out, err := w.CreateArtifact("backup")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	return w, p, s.Fetch(context.Background(), sdk.FetchRequest{Config: json.RawMessage(config), Open: openAny, Point: p, Dest: out, Credential: secret})
}

func TestChainSources(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	put := func(name string, b []byte) {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(name)), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	put("catalog.json", encode(t, entry("base", "full", "w1", 1), entry("w1", "log", "", 2), entry("w2", "log", "w1", 9)))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(r.URL.Path, "/backups/daily//"))))
		if err != nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Write(b)
	}))
	defer srv.Close()
	path, _ := json.Marshal(filepath.Join(dir, "catalog.json"))
	for name, x := range map[string]struct {
		s      sdk.Source
		config string
	}{
		"filesystem": {FilesystemChain{}, `{"catalog": ` + string(path) + `}`},
		"s3":         {S3Chain{}, `{"endpoint": "` + srv.URL + `", "region": "us-east-1", "bucket": "backups", "catalog": "daily//catalog.json", "credential": "k"}`},
	} {
		secret := func(string) ([]byte, error) { return []byte(`{"accessKeyId":"a","secretAccessKey":"b"}`), nil }
		for _, id := range []string{"base", "w1", "w2"} {
			put("files/"+id, []byte(id))
		}
		w, p, err := fetched(t, x.s, x.config, at(5), secret)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(p.Parts) != 3 || !p.RecoveredAt.Equal(*at(5)) || p.SizeBytes != 8 || p.ID != "w2" {
			t.Errorf("%s: %+v", name, p)
		}
		c, err := openChain(w, "backup")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		in, err := c.open(context.Background(), 1)
		if err != nil {
			t.Fatal(err)
		}
		if b, err := io.ReadAll(in); string(b) != "w1" || err != nil || !c.Target.Equal(*at(5)) {
			t.Errorf("%s: %q, %v", name, b, err)
		}
		c.Close()
		for change, content := range map[string][]byte{"other content": []byte("xx"), "longer": []byte("w22"), "shorter": []byte("w")} {
			put("files/w2", content)
			if _, _, err := fetched(t, x.s, x.config, at(5), secret); spec.CodeOf(err) != spec.CodeIntegrityMismatch {
				t.Errorf("%s, %s: %v", name, change, err)
			}
		}
		if err := os.Remove(filepath.Join(dir, "files", "w2")); err != nil {
			t.Fatal(err)
		}
		if _, _, err := fetched(t, x.s, x.config, at(5), secret); spec.CodeOf(err) != spec.CodeSourceUnavailable {
			t.Errorf("%s, missing log: %v", name, err)
		}
	}
	_, w := space(t, 100, 10)
	out, _ := w.CreateArtifact("backup")
	out.Write([]byte("something else"))
	out.Close()
	if _, err := openChain(w, "backup"); spec.CodeOf(err) != spec.CodeIntegrityMismatch {
		t.Errorf("not a chain: %v", err)
	}
}

// layers reads the archives that testdata/incremental.sh made with GNU tar.
func layers(t *testing.T) [][]byte {
	t.Helper()
	f, err := os.Open("testdata/incremental.tar")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out [][]byte
	for tr := tar.NewReader(f); ; {
		if _, err := tr.Next(); err == io.EOF {
			return out
		} else if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, b)
	}
}

func restoreLayers(t *testing.T, parts ...[]byte) (map[string]string, error) {
	t.Helper()
	dir := t.TempDir()
	var entries []spec.CatalogEntry
	for i, b := range parts {
		e := entry(fmt.Sprint(i), "incremental", fmt.Sprint(i-1), i)
		if i == 0 {
			e = entry("0", "full", "", 0)
		}
		e.Path, e.SHA256, e.SizeBytes = fmt.Sprint(i), sum(b), int64(len(b))
		entries = append(entries, e)
		if err := os.WriteFile(filepath.Join(dir, e.Path), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "catalog.json"), encode(t, entries...), 0o600); err != nil {
		t.Fatal(err)
	}
	path, _ := json.Marshal(filepath.Join(dir, "catalog.json"))
	w, _, err := fetched(t, FilesystemChain{}, `{"catalog": `+string(path)+`}`, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := (ArchiveExtract{}).Run(context.Background(), sdk.StepRequest{Workspace: w, Config: json.RawMessage(`{"source": "backup", "destination": "out", "format": "tar.gz-incremental"}`)}); err != nil {
		return nil, err
	}
	got := map[string]string{}
	root := filepath.Join(w.(sdk.LocalWorkspace).Dir(), "out")
	return got, filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == root {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		if d.IsDir() {
			got[filepath.ToSlash(rel)] = "/"
			return nil
		}
		b, err := os.ReadFile(p)
		got[filepath.ToSlash(rel)] = strings.TrimSpace(string(b))
		return err
	})
}

func TestIncrementalArchives(t *testing.T) {
	parts := layers(t)
	states := []map[string]string{
		{"a.txt": "one", "keep": "/", "keep/k.txt": "stay", "gone": "/", "gone/g.txt": "bye", "del.txt": "del", "deep": "/", "deep/direct.txt": "direct", "deep/er": "/", "deep/er/d.txt": "deep", "left": "/", "left/l.txt": "left", "right": "/", "right/r.txt": "right"},
		{"a.txt": "two", "keep": "/", "keep/k.txt": "stay", "new": "/", "new/n.txt": "new", "deep": "/", "deep/direct.txt": "direct", "deep/er": "/", "deep/er/d.txt": "deep", "left": "/", "left/l.txt": "left", "right": "/", "right/r.txt": "right"},
		{"a.txt": "two", "del.txt": "again", "keep": "/", "new": "/", "new/n.txt": "three", "deep": "/", "deep/direct.txt": "direct", "deep/er": "/", "deep/er/d.txt": "deep", "left": "/", "left/l.txt": "left", "right": "/", "right/r.txt": "right"},
		{"a.txt": "two", "del.txt": "again", "keep": "/", "new": "/", "new/n.txt": "three", "moved": "/", "moved/direct.txt": "direct", "moved/er": "/", "moved/er/d.txt": "deep", "left": "/", "left/r.txt": "right", "right": "/", "right/l.txt": "left"},
	}
	for i, want := range states {
		if got, err := restoreLayers(t, parts[:i+1]...); err != nil || !maps.Equal(got, want) {
			t.Errorf("state %d: %v\n got %v\nwant %v", i, err, got, want)
		}
	}
	var plain bytes.Buffer
	z := gzip.NewWriter(&plain)
	tw := tar.NewWriter(z)
	tw.WriteHeader(&tar.Header{Name: "a.txt", Size: 1, Mode: 0o600})
	tw.Write([]byte("x"))
	tw.Close()
	z.Close()
	for name, bad := range map[string][][]byte{
		"a missing link": {parts[0], parts[3]}, "wrong order": {parts[2], parts[1]}, "no full backup": parts[1:],
		"ordinary archive": {plain.Bytes()}, "cut off": {parts[0], parts[1][:len(parts[1])-9]},
	} {
		if _, err := restoreLayers(t, bad...); spec.CodeOf(err) != spec.CodeIntegrityMismatch {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func dumpdir(name, list string, files ...tar.Header) []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: 0o700, PAXRecords: map[string]string{"GNU.dumpdir": list}})
	for _, h := range files {
		tw.WriteHeader(&h)
	}
	tw.Close()
	return b.Bytes()
}

// dumpdirs has the list as content, as in the old format of GNU tar.
func dumpdirs(name, list string) []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	tw.WriteHeader(&tar.Header{Typeflag: 'D', Name: name, Mode: 0o700, Size: int64(len(list)), Format: tar.FormatGNU})
	io.WriteString(tw, list)
	tw.Close()
	return b.Bytes()
}

func TestIncrementalArchivesAreNotTrusted(t *testing.T) {
	var twins bytes.Buffer
	tw := tar.NewWriter(&twins)
	for name, list := range map[string]string{"./": "Db\x00Dc\x00Ra\x00Tb\x00Ra\x00Tc\x00\x00", "b/": "Nf\x00\x00", "c/": "Nf\x00\x00"} {
		tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: name, Mode: 0o700, PAXRecords: map[string]string{"GNU.dumpdir": list}})
	}
	tw.Close()
	if _, err := restoreLayers(t, dumpdir("./a/", "Yf\x00\x00", tar.Header{Typeflag: tar.TypeReg, Name: "a/f", Mode: 0o600}), twins.Bytes()); err == nil || !strings.Contains(err.Error(), "same origin") {
		t.Errorf("two files with one origin: %v", err)
	}
	file := tar.Header{Typeflag: tar.TypeReg, Name: "a", Mode: 0o600}
	link := tar.Header{Typeflag: tar.TypeSymlink, Name: "a", Linkname: "/etc"}
	for name, tt := range map[string]struct {
		b    []byte
		want spec.Code
	}{
		"absolute folder":     {dumpdir("/x/", "\x00"), spec.CodeUnsafePath},
		"folder outside":      {dumpdir("../x/", "\x00"), spec.CodeUnsafePath},
		"name with a slash":   {dumpdir("./", "Y../a\x00\x00"), spec.CodeUnsafePath},
		"parent as a name":    {dumpdir("./", "Y..\x00\x00", tar.Header{Typeflag: tar.TypeReg, Name: "..", Mode: 0o600}), spec.CodeUnsafePath},
		"link":                {dumpdir("./", "Ya\x00\x00", link), spec.CodeUnsafePath},
		"same file twice":     {dumpdir("./", "Ya\x00\x00", file, file), spec.CodeUnsafePath},
		"not listed":          {dumpdir("./", "\x00", file), spec.CodeIntegrityMismatch},
		"listed, not there":   {dumpdir("./", "Ya\x00\x00"), spec.CodeIntegrityMismatch},
		"folder is not there": {dumpdir("./", "Da\x00\x00"), spec.CodeIntegrityMismatch},
		"unchanged, but new":  {dumpdir("./", "Na\x00\x00"), spec.CodeIntegrityMismatch},
		"unknown mark":        {dumpdir("./", "Qa\x00\x00"), spec.CodeIntegrityMismatch},
	} {
		if _, err := restoreLayers(t, tt.b); spec.CodeOf(err) != tt.want {
			t.Errorf("%s: %v, want %s", name, err, tt.want)
		}
	}
}

// scripted answers the n-th command with the n-th exit code, and then with 0.
type scripted struct {
	fakeRuntime
	exits  []int
	output string
	// timeline is the one that the server followed.
	timeline string
}

func (s *scripted) Exec(ctx context.Context, r sdk.ExecRequest) (sdk.ExecResult, error) {
	res, err := s.fakeRuntime.Exec(ctx, r)
	if n := len(s.commands); n <= len(s.exits) {
		res.ExitCode = s.exits[n-1]
	}
	if r.Command[0] == "psql" {
		res.Stdout = []byte(s.output)
		if strings.Contains(r.Command[len(r.Command)-1], ".history") {
			res.Stdout = []byte(cmp.Or(s.timeline, "00000001"))
		}
	}
	return res, err
}

func TestPostgresRecoverRefusals(t *testing.T) {
	const log = "0000000100000000000000A"
	dir := t.TempDir()
	var entries []spec.CatalogEntry
	for i, e := range []spec.CatalogEntry{
		{ID: "f", Type: "full", FirstLog: "1", Path: "f"}, {ID: "i", Type: "incremental", Parent: "f", FirstLog: "1", Path: "i"},
		{ID: "1", Type: "log", Path: log + "1"}, {ID: "2", Type: "log", Parent: "1", Path: log + "2"},
	} {
		content := files(tar.Header{Typeflag: tar.TypeReg, Name: "PG_VERSION"})
		e.RecoveredAt, e.SHA256, e.SizeBytes = *at(i + 1), sum(content), int64(len(content))
		if err := os.WriteFile(filepath.Join(dir, e.Path), content, 0o600); err != nil {
			t.Fatal(err)
		}
		entries = append(entries, e)
	}
	if err := os.WriteFile(filepath.Join(dir, "catalog.json"), encode(t, entries...), 0o600); err != nil {
		t.Fatal(err)
	}
	path, _ := json.Marshal(filepath.Join(dir, "catalog.json"))
	stopped := at(4).Add(-time.Second)
	// The commands: unpack twice, examine, verify twice, combine, examine, logs,
	// configure, start.
	for name, tt := range map[string]struct {
		target   *time.Time
		exits    []int
		reached  string
		want     spec.Code
		commands int
	}{
		"complete":                  {nil, nil, "00000000000000A2", "", 13},
		"stopped at the target":     {&stopped, nil, "", "", 12},
		"nothing after the target":  {&stopped, []int{0, 0, 0, 0, 0, 0, 0, 0, 0, 15}, "00000000000000A2", "", 15},
		"then a gap":                {&stopped, []int{0, 0, 0, 0, 0, 0, 0, 0, 0, 15}, "00000000000000A1", spec.CodeIntegrityMismatch, 14},
		"gap":                       {nil, nil, "00000000000000A1", spec.CodeIntegrityMismatch, 12},
		"backup is not complete":    {nil, []int{0, 0, 0, 0, 1}, "", spec.CodeIntegrityMismatch, 5},
		"last segment is damaged":   {nil, []int{0, 0, 0, 0, 0, 0, 0, 0, 0, 17}, "00000000000000A2", spec.CodeIntegrityMismatch, 12},
		"ends in the backup itself": {nil, []int{0, 0, 0, 0, 0, 0, 0, 0, 0, 17}, "00000000000000A3", "", 13},
		"broken archive":            {nil, []int{0, 2}, "", spec.CodeIntegrityMismatch, 2},
		"other version":             {nil, []int{0, 0, 12}, "", spec.CodeConfigInvalid, 3},
		"tablespaces":               {nil, []int{0, 0, 13}, "", spec.CodeCapabilityUnavailable, 3},
		"no pg_combinebackup":       {nil, []int{0, 0, 0, 0, 0, 14}, "", spec.CodeCapabilityUnavailable, 6},
		"broken log":                {nil, []int{0, 0, 0, 0, 0, 0, 0, 1}, "", spec.CodeIntegrityMismatch, 8},
		"log does not go far":       {nil, []int{0, 0, 0, 0, 0, 0, 0, 0, 0, 16}, "", spec.CodeIntegrityMismatch, 10},
		"server does not start":     {nil, []int{0, 0, 0, 0, 0, 0, 0, 0, 0, 1}, "", spec.CodeIntegrityMismatch, 10},
		"user is no superuser here": {nil, []int{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 2}, "", spec.CodeAdapterError, 11},
	} {
		w, _, err := fetched(t, FilesystemChain{}, `{"catalog": `+string(path)+`}`, tt.target, nil)
		if err != nil {
			t.Fatal(err)
		}
		rt := &scripted{fakeRuntime: fakeRuntime{Workspace: w}, exits: tt.exits, output: tt.reached}
		err = PostgresRecover{}.Run(context.Background(), sdk.StepRequest{Workspace: rt, Config: json.RawMessage(`{"image": "x", "service": "db", "source": "backup", "user": "postgres", "storageBytes": 1, "storage": "disk"}`)})
		if spec.CodeOf(err) != tt.want || len(rt.commands) != tt.commands {
			t.Errorf("%s: %v after %d commands", name, err, len(rt.commands))
		}
		if tt.want == "" {
			rt := &scripted{fakeRuntime: fakeRuntime{Workspace: w}, exits: tt.exits, output: tt.reached, timeline: "00000002"}
			if err := (PostgresRecover{}).Run(context.Background(), sdk.StepRequest{Workspace: rt, Config: json.RawMessage(`{"image": "x", "service": "db", "source": "backup", "user": "postgres", "storageBytes": 1, "storage": "disk"}`)}); spec.CodeOf(err) != spec.CodeIntegrityMismatch {
				t.Errorf("%s, on another timeline: %v", name, err)
			}
		}
	}
}

func TestAbandonedTimeline(t *testing.T) {
	part := func(name string, minute int) chainPart {
		return chainPart{File: "0001/" + name, PointPart: spec.PointPart{RecoveredAt: *at(minute)}}
	}
	logs := []chainPart{part("0000000100000000000000A2", 5), part("00000002.history", 5), part("0000000200000000000000A2", 4)}
	if _, _, err := lastSegment(logs); spec.CodeOf(err) != spec.CodeIntegrityMismatch {
		t.Errorf("the old timeline has newer changes: %v", err)
	}
	logs[2].RecoveredAt = *at(6)
	if _, _, err := lastSegment(logs); err != nil {
		t.Error(err)
	}
}

func TestNamesOfLogs(t *testing.T) {
	const a, b = "0000000100000000000000A1", "0000000200000000000000A2"
	for names, want := range map[string]string{
		// The old primary went on after the failover.
		a + " " + a[:22] + "A9 00000002.history " + b:                                                "error",
		a + " " + a[:22] + "A9 00000002.history " + b + " 00000003.history 0000000300000000000000B0": "error",
		// Both have the segment in which the primary changed.
		a + " " + a[:23] + "2 00000002.history " + b: "00000000000000A2", a + " 00000002.history": "00000000000000A1",
		a: "00000000000000A1", a + ".gz " + a[:23] + "2.gz": "00000000000000A2", a + " " + a + ".00000028.backup": "00000000000000A1",
		"": "", a + " 00000002.history " + b: "00000000000000A2", b: "00000000000000A2",
		a + " " + b: "error", a + ".partial": "error", "log-" + a: "error", a + ".zst": "error",
		a + " " + a + ".gz": "error", "00000002.history": "error", a + ".00000028.backup": "error",
	} {
		var logs []chainPart
		for _, name := range strings.Fields(names) {
			logs = append(logs, chainPart{File: "0001/" + name})
		}
		timeline, got, err := lastSegment(logs)
		if err != nil {
			got = "error"
		} else if newest := strings.Contains(names, "00000002"); newest != (timeline == "00000002") {
			t.Errorf("%q: timeline %q", names, timeline)
		}
		if got != want {
			t.Errorf("%q: %q, %v", names, got, err)
		}
	}
}

func TestStepsCannotShareADestination(t *testing.T) {
	_, w := space(t, 1<<20, 1000)
	for i := range 50 {
		var made atomic.Int32
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				if newFolder(w, fmt.Sprintf("out/%d", i)) == nil {
					made.Add(1)
				}
			})
		}
		wg.Wait()
		if made.Load() != 1 {
			t.Fatalf("%d steps have the same destination", made.Load())
		}
	}
}

func TestListsOfNamesAreLimited(t *testing.T) {
	_, w := space(t, 1<<20, 10)
	if _, err := extractLayer(bytes.NewReader(dumpdirs("./", strings.Repeat("Na\x00", 1000))), w, "out", map[string]string{}); err != nil {
		t.Errorf("a list: %v", err)
	}
	if _, err := extractLayer(bytes.NewReader(dumpdirs("./", strings.Repeat("Na\x00", maxListed+1))), w, "out", map[string]string{}); spec.CodeOf(err) != spec.CodeLimitExceeded {
		t.Errorf("an endless list: %v", err)
	}
}

func TestFormerNamesOfFoldersAreLimited(t *testing.T) {
	long := strings.Repeat("n/", 1000)
	var l layer
	for range 100 {
		l.renamed = append(l.renamed, [2]string{"a/" + long + "x", "a"})
	}
	if name, err := l.before("a/"); err == nil {
		t.Errorf("a name of %d bytes", len(name))
	}
	l.renamed = [][2]string{{"a", "b"}, {"b/c", "d"}}
	for folder, want := range map[string]string{"": "", "d/e/": "a/c/e/", "bb/": "bb/", "b/": "a/"} {
		if got, err := l.before(folder); got != want || err != nil {
			t.Errorf("%q was %q, %v", folder, got, err)
		}
	}
}

func files(all ...tar.Header) []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, h := range all {
		h.Mode = 0o600
		tw.WriteHeader(&h)
	}
	tw.Close()
	return b.Bytes()
}

func TestPhysicalBackupsAreNotTrusted(t *testing.T) {
	file := tar.Header{Typeflag: tar.TypeReg, Name: "./base/1"}
	var out bytes.Buffer
	if err := copyBackup(&out, bytes.NewReader(files(tar.Header{Typeflag: tar.TypeDir, Name: "./"}, tar.Header{Typeflag: tar.TypeDir, Name: "./base/"}, file))); err != nil {
		t.Error(err)
	}
	if h, err := tar.NewReader(&out).Next(); err != nil || h.Name != "base" && h.Name != "base/" || h.Typeflag != tar.TypeDir {
		t.Errorf("%+v, %v", h, err)
	}
	for name, tt := range map[string]struct {
		archive []byte
		want    spec.Code
	}{
		"link":       {files(tar.Header{Typeflag: tar.TypeSymlink, Name: "base", Linkname: "/etc"}), spec.CodeUnsafePath},
		"hard link":  {files(file, tar.Header{Typeflag: tar.TypeLink, Name: "x", Linkname: "base/1"}), spec.CodeUnsafePath},
		"tablespace": {files(tar.Header{Typeflag: tar.TypeSymlink, Name: "./pg_tblspc/1", Linkname: "/data"}), spec.CodeCapabilityUnavailable},
		"outside":    {files(tar.Header{Typeflag: tar.TypeReg, Name: "../x"}), spec.CodeUnsafePath},
		"absolute":   {files(tar.Header{Typeflag: tar.TypeReg, Name: "/x"}), spec.CodeUnsafePath},
		"twice":      {files(file, tar.Header{Typeflag: tar.TypeReg, Name: "base/1"}), spec.CodeUnsafePath},
		"cut off":    {files(file, file)[:700], spec.CodeIntegrityMismatch},
	} {
		if err := copyBackup(io.Discard, bytes.NewReader(tt.archive)); spec.CodeOf(err) != tt.want {
			t.Errorf("%s: %v", name, err)
		}
	}
}
