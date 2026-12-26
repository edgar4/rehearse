// SPDX-License-Identifier: Apache-2.0

package sdk

import (
	"os/exec"
	"strings"
	"testing"
)

func TestCheckPath(t *testing.T) {
	for _, p := range []string{"a", "a/b.txt", "data/items.json", "ünïcode/x", "console", "com10", ".hidden", "a..b"} {
		if err := CheckPath(p); err != nil {
			t.Errorf("%q: %v", p, err)
		}
	}
	for _, p := range []string{"", "/a", ".", "..", "./a", "a/../b", "a//b", "a/", `a\b`, "c:x", "a\x00b", "a\nb", "a.", "a ",
		"nul", "NUL.txt", "dir/Con", "com1", "LPT9.log", "COM¹", "aux .txt", "a*", "\xff", strings.Repeat("a", 256), strings.Repeat("a/", 600) + "a"} {
		if err := CheckPath(p); err == nil {
			t.Errorf("%q was accepted", p)
		}
	}
}

func TestPublicPackagesDoNotImportInternals(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", "github.com/edgar4/rehearse/pkg/...").Output()
	if err != nil {
		t.Fatal(err)
	}
	for dep := range strings.FieldsSeq(string(out)) {
		if strings.HasPrefix(dep, "github.com/edgar4/rehearse/") && !strings.HasPrefix(dep, "github.com/edgar4/rehearse/pkg/") {
			t.Errorf("pkg depends on %s", dep)
		}
	}
}
