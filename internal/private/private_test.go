// SPDX-License-Identifier: Apache-2.0

package private

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func share(t *testing.T, path string) {
	t.Helper()
	if runtime.GOOS != "windows" {
		if err := os.Chmod(path, 0o755); err != nil {
			t.Fatal(err)
		}
		return
	}
	if out, err := exec.Command("icacls", path, "/grant", "*S-1-5-32-545:(OI)(CI)R").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

func TestPrivateFoldersAreRecognized(t *testing.T) {
	parent := t.TempDir()
	share(t, parent)
	if Path(parent) {
		t.Error("a folder that others can read counts as private")
	}
	dir := filepath.Join(parent, "state")
	if err := Mkdir(dir); err != nil || !Path(dir) {
		t.Errorf("a new folder is not private: %v", err)
	}
	if err := Mkdir(dir); !errors.Is(err, fs.ErrExist) {
		t.Errorf("created twice: %v", err)
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil || !Path(file) {
		t.Errorf("a file inside is not private: %v", err)
	}
	share(t, dir)
	if Path(dir) {
		t.Error("a folder that was opened to others counts as private")
	}
	if Path(filepath.Join(dir, "none")) {
		t.Error("a missing folder counts as private")
	}
}
