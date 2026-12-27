// SPDX-License-Identifier: Apache-2.0

package policy

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/edgar4/thawtest/pkg/spec"
)

func TestOnlyApprovedFilesCanBeOpened(t *testing.T) {
	base := t.TempDir()
	for _, d := range []string{"plans", "backups/deep", "backups-other"} {
		if err := os.MkdirAll(filepath.Join(base, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{"backups/a", "backups/deep/b", "backups-other/c", "plans/p.yaml"} {
		if err := os.WriteFile(filepath.Join(base, f), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h, err := New(filepath.Join(base, "plans", "p.yaml"), Approvals{SourceRoots: []string{filepath.Join(base, "backups")}})
	if err != nil {
		t.Fatal(err)
	}
	links := os.Symlink("a", filepath.Join(base, "backups", "link")) == nil &&
		os.Symlink("deep", filepath.Join(base, "backups", "deeplink")) == nil &&
		os.Symlink("../backups-other/c", filepath.Join(base, "backups", "escape")) == nil
	for path, want := range map[string]spec.Code{
		"../backups/a":                            "",
		"../backups/deep/b":                       "",
		filepath.Join(base, "backups", "a"):       "",
		"../backups/missing":                      spec.CodeSourceUnavailable,
		"../backups-other/c":                      spec.CodePolicyDenied,
		"../backups/../backups-other/c":           spec.CodePolicyDenied,
		"p.yaml":                                  spec.CodePolicyDenied,
		"../backups":                              spec.CodePolicyDenied,
		filepath.Join(base, "backups-other", "c"): spec.CodePolicyDenied,
		"../backups/deep":                         spec.CodeUnsafePath,
	} {
		f, err := h.Open(path)
		if spec.CodeOf(err) != want || (want == "" && err != nil) {
			t.Errorf("%s: err = %v, want %q", path, err, want)
		}
		if err == nil {
			f.Close()
		}
	}
	if !links {
		t.Log("links cannot be created here, so they were not tested")
		return
	}
	for _, path := range []string{"../backups/link", "../backups/deeplink/b", "../backups/escape"} {
		if _, err := h.Open(path); spec.CodeOf(err) != spec.CodeUnsafePath {
			t.Errorf("%s: err = %v", path, err)
		}
	}
}

func TestNothingIsApprovedByDefault(t *testing.T) {
	file := filepath.Join(t.TempDir(), "p.yaml")
	h, err := New(file, Approvals{})
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Check("backup.tar.gz"); spec.CodeOf(err) != spec.CodePolicyDenied {
		t.Errorf("err = %v", err)
	}
	if _, err := New(file, Approvals{SourceRoots: []string{filepath.Join(t.TempDir(), "missing")}}); spec.CodeOf(err) != spec.CodeConfigInvalid {
		t.Errorf("missing root: err = %v", err)
	}
}
