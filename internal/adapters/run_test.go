// SPDX-License-Identifier: Apache-2.0

package adapters

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

var id = sdk.Identity{RunID: "run", Token: "token"}

func space(t *testing.T, maxBytes, maxFiles int64) (string, sdk.Workspace) {
	t.Helper()
	dir := t.TempDir()
	env := DataLocal{Dir: filepath.Join(dir, "ws")}
	if err := os.Mkdir(env.Dir, 0o700); err != nil {
		t.Fatal(err)
	}
	w, err := env.Prepare(context.Background(), sdk.PrepareRequest{Identity: id, MaxBytes: maxBytes, MaxFiles: maxFiles})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	return dir, w
}

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func openAny(path string) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, spec.NewError(spec.CodeSourceUnavailable, "missing")
	}
	return f, nil
}

func TestFilesystemSource(t *testing.T) {
	content := []byte("backup bytes")
	good := sum(content)
	for _, tt := range []struct {
		name, metadata string
		change         string
		maxBytes       int64
		discover, copy spec.Code
	}{
		{name: "no metadata"},
		{name: "full metadata", metadata: `{"pointId":"p1","recoveredAt":"2026-01-02T03:04:05+01:00","sha256":"` + good + `"}`},
		{name: "wrong checksum", metadata: `{"pointId":"p1","sha256":"` + strings.Repeat("0", 64) + `"}`, copy: spec.CodeIntegrityMismatch},
		{name: "malformed", metadata: `{"pointId":`, discover: spec.CodeAdapterError},
		{name: "duplicate key", metadata: `{"pointId":"a","pointId":"b"}`, discover: spec.CodeAdapterError},
		{name: "leap second", metadata: `{"pointId":"a","recoveredAt":"2016-12-31T23:59:60Z"}`, discover: spec.CodeAdapterError},
		{name: "missing metadata", metadata: "-", discover: spec.CodeSourceUnavailable},
		{name: "changed content", change: "BACKUP bytes", copy: spec.CodeSourceChanged},
		{name: "grown", change: "backup bytes and more", copy: spec.CodeSourceChanged},
		{name: "shrunk", change: "backup", copy: spec.CodeSourceChanged},
		{name: "too large", maxBytes: 5, discover: spec.CodeLimitExceeded},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path, meta := filepath.Join(dir, "b"), filepath.Join(dir, "m")
			os.WriteFile(path, content, 0o600)
			cfg := map[string]string{"path": path}
			if tt.metadata != "" {
				cfg["metadata"] = meta
				if tt.metadata != "-" {
					os.WriteFile(meta, []byte(tt.metadata), 0o600)
				}
			}
			raw, _ := json.Marshal(cfg)
			if tt.maxBytes == 0 {
				tt.maxBytes = 1000
			}
			ctx := context.Background()
			p, err := Filesystem{}.Discover(ctx, sdk.DiscoverRequest{Config: raw, Open: openAny, MaxBytes: tt.maxBytes})
			if spec.CodeOf(err) != tt.discover {
				t.Fatalf("discover: %v", err)
			}
			if err != nil {
				return
			}
			if tt.metadata == "" && (p.ID != "sha256:"+good || p.RecoveredAt != nil) {
				t.Errorf("point = %+v", p)
			}
			if tt.name == "full metadata" && (p.ID != "p1" || p.RecoveredAt.Format("15:04 MST") != "02:04 UTC") {
				t.Errorf("point = %+v", p)
			}
			if tt.change != "" {
				os.WriteFile(path, []byte(tt.change), 0o600)
			}
			var out bytes.Buffer
			err = Filesystem{}.Fetch(ctx, sdk.FetchRequest{Config: raw, Open: openAny, Point: p, Dest: &out})
			if spec.CodeOf(err) != tt.copy || (tt.copy == "" && err != nil) {
				t.Errorf("fetch: %v", err)
			}
			if err == nil && !bytes.Equal(out.Bytes(), content) {
				t.Errorf("copied %q", out.Bytes())
			}
		})
	}
}

type item struct {
	tar.Header
	body string
}

func file(name, body string) item { return item{tar.Header{Name: name, Mode: 0o4777}, body} }

func archive(t testing.TB, items ...item) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, i := range items {
		i.Size = int64(len(i.body))
		if err := tw.WriteHeader(&i.Header); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, i.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func regzip(t testing.TB, raw []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	gz.Write(raw)
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func gunzip(t testing.TB, b []byte) []byte {
	t.Helper()
	gz, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(gz)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func extractInto(ctx context.Context, w sdk.Workspace, content []byte) error {
	f, err := w.CreateArtifact("files")
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return ArchiveExtract{}.Run(ctx, sdk.StepRequest{Workspace: w, Config: json.RawMessage(`{"source":"files","destination":"out","format":"tar.gz"}`)})
}

func TestExtract(t *testing.T) {
	dir, w := space(t, 1<<20, 100)
	err := extractInto(context.Background(), w, archive(t,
		item{Header: tar.Header{Name: "data/", Typeflag: tar.TypeDir, Mode: 0o777}}, file("data/items.json", "[1]"), file("deep/er/x", ""), item{Header: tar.Header{Name: "./", Typeflag: tar.TypeDir}}, file("./._.", "x"), file("./dot", "")))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(filepath.Join(dir, "ws/run/files/out/data/items.json"))
	if err != nil || string(b) != "[1]" {
		t.Errorf("content = %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "ws/run/files/out/dot")); err != nil {
		t.Error(err)
	}
	if err := (ArchiveExtract{}).Run(context.Background(), sdk.StepRequest{Workspace: w, Config: json.RawMessage(`{"source":"files","destination":"out"}`)}); spec.CodeOf(err) != spec.CodeUnsafePath {
		t.Errorf("existing destination: %v", err)
	}
}

func TestHostileArchives(t *testing.T) {
	link := func(kind byte, name, target string) item {
		return item{Header: tar.Header{Name: name, Linkname: target, Typeflag: kind}}
	}
	good := archive(t, file("a", strings.Repeat("content ", 1000)))
	flipped := bytes.Clone(good)
	flipped[len(flipped)-6] ^= 0xff
	oldSparse := gunzip(t, archive(t, item{Header: tar.Header{Name: "a", Format: tar.FormatGNU}, body: "x"}))
	oldSparse[156] = tar.TypeGNUSparse
	fixChecksum(oldSparse)
	sparse := gunzip(t, archive(t, item{Header: tar.Header{Name: "a", Format: tar.FormatPAX, PAXRecords: map[string]string{"XXX.sparse.major": "1", "XXX.sparse.minor": "0"}}, body: "0\n" + strings.Repeat("\x00", 510)}))
	sparse = bytes.ReplaceAll(sparse, []byte("XXX.sparse"), []byte("GNU.sparse"))
	second := gunzip(t, archive(t, file("b", "x")))
	for name, tt := range map[string]struct {
		content []byte
		want    spec.Code
	}{
		"parent":           {archive(t, file("../canary", "x")), spec.CodeUnsafePath},
		"dot parent":       {archive(t, file("./../canary", "x")), spec.CodeUnsafePath},
		"dot absolute":     {archive(t, file(".//tmp/canary", "x")), spec.CodeUnsafePath},
		"dot link":         {archive(t, link(tar.TypeSymlink, "./", "../..")), spec.CodeUnsafePath},
		"dot twice":        {archive(t, file("a", "1"), file("./a", "2")), spec.CodeUnsafePath},
		"hidden parent":    {archive(t, file("a/../../../../canary", "x")), spec.CodeUnsafePath},
		"absolute":         {archive(t, file("/tmp/canary", "x")), spec.CodeUnsafePath},
		"backslash":        {archive(t, file(`..\canary`, "x")), spec.CodeUnsafePath},
		"drive":            {archive(t, file("C:canary", "x")), spec.CodeUnsafePath},
		"reserved":         {archive(t, file("dir/NUL.txt", "x")), spec.CodeUnsafePath},
		"symlink":          {archive(t, link(tar.TypeSymlink, "l", "../../../../canary"), file("l", "x")), spec.CodeUnsafePath},
		"symlink folder":   {archive(t, link(tar.TypeSymlink, "l", "../../../.."), file("l/canary", "x")), spec.CodeUnsafePath},
		"hard link":        {archive(t, link(tar.TypeLink, "l", "../../../../canary")), spec.CodeUnsafePath},
		"fifo":             {archive(t, link(tar.TypeFifo, "p", "")), spec.CodeUnsafePath},
		"device":           {archive(t, link(tar.TypeChar, "d", "")), spec.CodeUnsafePath},
		"twice":            {archive(t, file("a", "1"), file("a", "2")), spec.CodeUnsafePath},
		"case":             {archive(t, file("a", "1"), file("A", "2")), spec.CodeUnsafePath},
		"file then folder": {archive(t, file("a", "1"), file("a/b", "2")), spec.CodeUnsafePath},
		"GNU sparse":       {regzip(t, oldSparse), spec.CodeUnsafePath},
		"PAX sparse":       {regzip(t, sparse), spec.CodeUnsafePath},
		"too many files":   {archive(t, file("1", ""), file("2", ""), file("3", ""), file("4", ""), file("5", ""), file("6", ""), file("7", ""), file("8", ""), file("9", "")), spec.CodeLimitExceeded},
		"too many bytes":   {archive(t, file("big", strings.Repeat("0", 1<<20))), spec.CodeLimitExceeded},
		"not gzip":         {[]byte("hello"), spec.CodeIntegrityMismatch},
		"empty":            {nil, spec.CodeIntegrityMismatch},
		"not tar":          {regzip(t, []byte(strings.Repeat("hello", 500))), spec.CodeIntegrityMismatch},
		"cut off":          {good[:len(good)/2], spec.CodeIntegrityMismatch},
		"wrong checksum":   {flipped, spec.CodeIntegrityMismatch},
		"second archive":   {regzip(t, append(gunzip(t, archive(t, file("a", "x"))), second...)), spec.CodeIntegrityMismatch},
	} {
		t.Run(name, func(t *testing.T) {
			dir, w := space(t, 64<<10, 10)
			canary := filepath.Join(dir, "canary")
			if err := os.WriteFile(canary, []byte("untouched"), 0o600); err != nil {
				t.Fatal(err)
			}
			err := extractInto(context.Background(), w, tt.content)
			if spec.CodeOf(err) != tt.want {
				t.Errorf("err = %v, want %s", err, tt.want)
			}
			if err != nil && strings.Contains(err.Error(), "canary") {
				t.Errorf("the error repeats a name from the archive: %v", err)
			}
			if b, _ := os.ReadFile(canary); string(b) != "untouched" {
				t.Errorf("canary = %q", b)
			}
			var size int64
			filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
				rel, _ := filepath.Rel(dir, path)
				if top, _, _ := strings.Cut(filepath.ToSlash(rel), "/"); top != "." && top != "ws" && top != "canary" {
					t.Errorf("%s was created outside the workspace", rel)
				}
				if info, err := d.Info(); err == nil && !d.IsDir() {
					size += info.Size()
				}
				return nil
			})
			if size > 64<<10+100 {
				t.Errorf("%d bytes were written", size)
			}
		})
	}
}

func fixChecksum(block []byte) {
	copy(block[148:156], "        ")
	var n int64
	for _, b := range block[:512] {
		n += int64(b)
	}
	copy(block[148:156], []byte{byte('0' + n>>15&7), byte('0' + n>>12&7), byte('0' + n>>9&7), byte('0' + n>>6&7), byte('0' + n>>3&7), byte('0' + n&7), 0, ' '})
}

func TestExtractStopsWhenCancelled(t *testing.T) {
	_, w := space(t, 1<<20, 10)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := extractInto(ctx, w, archive(t, file("a", "x"))); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
}

func TestChecks(t *testing.T) {
	_, w := space(t, 1<<20, 10)
	if err := extractInto(context.Background(), w, archive(t, file("a.txt", "hello"))); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		check sdk.Check
		cfg   string
		want  spec.Code
	}{
		{FileExists{}, `{"path":"out/a.txt","type":"regular"}`, ""},
		{FileExists{}, `{"path":"out","type":"directory"}`, ""},
		{FileExists{}, `{"path":"out","type":"regular"}`, spec.CodeAssertionFailed},
		{FileExists{}, `{"path":"out/a.txt","type":"directory"}`, spec.CodeAssertionFailed},
		{FileExists{}, `{"path":"out/none","type":"regular"}`, spec.CodeAssertionFailed},
		{FileExists{}, `{"path":"out/a.txt/x","type":"regular"}`, spec.CodeAssertionFailed},
		{FileExists{}, `{"path":"../x","type":"regular"}`, spec.CodeUnsafePath},
		{FileSHA256{}, `{"path":"out/a.txt","expected":"` + sum([]byte("hello")) + `"}`, ""},
		{FileSHA256{}, `{"path":"out/a.txt","expected":"` + sum([]byte("other")) + `"}`, spec.CodeAssertionFailed},
		{FileSHA256{}, `{"path":"out/a.txt","recordActual":true,"expected":"` + sum([]byte("other")) + `"}`, spec.CodeAssertionFailed},
		{FileSHA256{}, `{"path":"out/none","expected":""}`, spec.CodeAssertionFailed},
		{FileSHA256{}, `{"path":"out","expected":""}`, spec.CodeAssertionFailed},
	} {
		err := tt.check.Verify(context.Background(), sdk.CheckRequest{Config: json.RawMessage(tt.cfg), Workspace: w})
		if spec.CodeOf(err) != tt.want || (tt.want == "" && err != nil) {
			t.Errorf("%T %s: err = %v, want %q", tt.check, tt.cfg, err, tt.want)
		}
		if err != nil && strings.Contains(err.Error(), sum([]byte("hello"))) != strings.Contains(tt.cfg, `"recordActual":true`) {
			t.Errorf("%s: the actual checksum is recorded only on request: %v", tt.cfg, err)
		}
	}
}

// memory is a workspace without a disk, so that fuzzing is fast.
type memory struct {
	sdk.Workspace
	t     *testing.T
	bytes int
}

func (m *memory) check(path string) error {
	if err := sdk.CheckPath(path); err != nil || !strings.HasPrefix(path, "out/") {
		m.t.Errorf("unchecked path %q: %v", path, err)
	}
	return nil
}

func (m *memory) Mkdir(path string) error { return m.check(path) }

func (m *memory) Create(path string) (io.WriteCloser, error) { return m, m.check(path) }

func (m *memory) Write(p []byte) (int, error) {
	if m.bytes += len(p); m.bytes > 1<<16 {
		return 0, spec.NewError(spec.CodeLimitExceeded, "full")
	}
	return len(p), nil
}

func (m *memory) Close() error { return nil }

func FuzzExtract(f *testing.F) {
	f.Add(gunzip(f, archive(f, file("a", "x"), file("b/c", "y"))))
	f.Fuzz(func(t *testing.T, raw []byte) {
		if err := extract(bytes.NewReader(regzip(t, raw)), &memory{t: t}, "out"); err != nil && spec.CodeOf(err) == "" {
			t.Errorf("error without a code: %v", err)
		}
	})
}
