// SPDX-License-Identifier: Apache-2.0

package workspace

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

func setup(t *testing.T, maxBytes, maxFiles int64) (string, *os.Root, *Workspace) {
	t.Helper()
	dir := t.TempDir()
	parent, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	w, err := Create(parent, "ws", "token", maxBytes, maxFiles)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close(); parent.Close() })
	return dir, parent, w
}

func write(w *Workspace, path, content string) error {
	f, err := w.Create(path)
	if err != nil {
		return err
	}
	_, err = io.WriteString(f, content)
	return errors.Join(err, f.Close())
}

func TestFilesArePrivateAndReadable(t *testing.T) {
	dir, _, w := setup(t, 100, 10)
	if err := write(w, "a/b/c.txt", "hello"); err != nil {
		t.Fatal(err)
	}
	f, err := w.Open("a/b/c.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if b, _ := io.ReadAll(f); string(b) != "hello" {
		t.Errorf("content = %q", b)
	}
	if runtime.GOOS != "windows" {
		for path, want := range map[string]fs.FileMode{"ws": 0o700, "ws/files/a": 0o700, "ws/files/a/b/c.txt": 0o600} {
			info, err := os.Stat(filepath.Join(dir, path))
			if err != nil || info.Mode().Perm() != want {
				t.Errorf("%s: %v, %v", path, info.Mode(), err)
			}
		}
	}
}

func TestLimitsCountActualWrites(t *testing.T) {
	_, _, w := setup(t, 10, 3)
	if err := write(w, "a", "123456"); err != nil {
		t.Fatal(err)
	}
	if err := write(w, "b", "12345"); spec.CodeOf(err) != spec.CodeLimitExceeded {
		t.Errorf("bytes: err = %v", err)
	}
	if err := write(w, "c", "1234"); err != nil {
		t.Errorf("exactly at the limit: %v", err)
	}
	if err := w.Reserve(1); spec.CodeOf(err) != spec.CodeLimitExceeded {
		t.Errorf("a copy outside the workspace: err = %v", err)
	}
	if err := write(w, "d", ""); spec.CodeOf(err) != spec.CodeLimitExceeded {
		t.Errorf("files: err = %v", err)
	}
	if _, err := w.CreateArtifact("x"); spec.CodeOf(err) != spec.CodeLimitExceeded {
		t.Errorf("artifact: err = %v", err)
	}
}

func TestNoOverwriteAndNoCaseCollision(t *testing.T) {
	_, _, w := setup(t, 100, 100)
	if err := write(w, "Dir/File", "1"); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"Dir/File", "Dir/file", "dir/other", "Dir", "Dir/File/x", "../x", "/x", "nul"} {
		if err := write(w, p, "2"); spec.CodeOf(err) != spec.CodeUnsafePath {
			t.Errorf("%s: err = %v", p, err)
		}
	}
	if err := w.Mkdir("Dir"); err != nil {
		t.Errorf("the same folder twice: %v", err)
	}
}

func TestLinksAreNeverFollowed(t *testing.T) {
	dir, _, w := setup(t, 100, 100)
	if err := write(w, "real/file", "1"); err != nil {
		t.Fatal(err)
	}
	files := filepath.Join(dir, "ws", "files")
	if err := os.Symlink("real", filepath.Join(files, "link")); err != nil {
		t.Skip("links cannot be created here:", err)
	}
	if err := os.Symlink("file", filepath.Join(files, "real", "alias")); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"link/file", "real/alias"} {
		if _, err := w.Open(p); spec.CodeOf(err) != spec.CodeUnsafePath {
			t.Errorf("open %s: err = %v", p, err)
		}
		if _, err := w.Stat(p); spec.CodeOf(err) != spec.CodeUnsafePath {
			t.Errorf("stat %s: err = %v", p, err)
		}
	}
	if err := write(w, "link/new", "x"); err == nil {
		t.Error("a file was created through a link")
	}
}

func TestDestroyNeedsProof(t *testing.T) {
	ctx := context.Background()
	dir, parent, w := setup(t, 100, 100)
	if err := write(w, "a/b", "1"); err != nil {
		t.Fatal(err)
	}
	w.Close()
	canary := filepath.Join(dir, "canary")
	if err := os.WriteFile(canary, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink("../../../canary", filepath.Join(dir, "ws/files/a/link")); err != nil {
			t.Fatal(err)
		}
	}
	if err := Destroy(ctx, parent, "ws", "wrong"); spec.CodeOf(err) != spec.CodeCleanupIncomplete {
		t.Errorf("wrong token: err = %v", err)
	}
	if o, _ := Inspect(parent, "ws", "token"); o != sdk.OwnershipProven {
		t.Fatalf("ownership = %s", o)
	}
	if err := Destroy(ctx, parent, "ws", "token"); err != nil {
		t.Fatal(err)
	}
	if o, _ := Inspect(parent, "ws", "token"); o != sdk.OwnershipAbsent {
		t.Errorf("ownership after destroy = %s", o)
	}
	if err := Destroy(ctx, parent, "ws", "token"); err != nil {
		t.Errorf("second destroy: %v", err)
	}
	if _, err := os.Stat(canary); err != nil {
		t.Error("a file outside the workspace is gone")
	}
}

func TestUnmarkedFolders(t *testing.T) {
	dir := t.TempDir()
	parent, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	os.Mkdir(filepath.Join(dir, "empty"), 0o700)
	os.MkdirAll(filepath.Join(dir, "full", "data"), 0o700)
	os.WriteFile(filepath.Join(dir, "file"), nil, 0o600)
	for name, want := range map[string]sdk.Ownership{"empty": sdk.OwnershipProven, "full": sdk.OwnershipUnproven, "file": sdk.OwnershipUnproven, "none": sdk.OwnershipAbsent} {
		if got, err := Inspect(parent, name, "token"); got != want || err != nil {
			t.Errorf("%s: %s, %v; want %s", name, got, err, want)
		}
	}
	if err := Destroy(context.Background(), parent, "full", "token"); err == nil {
		t.Error("an unmarked folder with content was deleted")
	}
}

func TestArtifactNames(t *testing.T) {
	_, _, w := setup(t, 100, 100)
	for _, id := range []string{"nul", "files"} {
		f, err := w.CreateArtifact(id)
		if err != nil {
			t.Fatal(err)
		}
		f.Close()
		r, err := w.OpenArtifact(id)
		if err != nil {
			t.Fatal(err)
		}
		r.Close()
	}
	if _, err := w.CreateArtifact("../x"); spec.CodeOf(err) != spec.CodeUnsafePath {
		t.Errorf("err = %v", err)
	}
	if strings.Contains(artifact("a"), "/") {
		t.Error("artifact names must be flat")
	}
}
