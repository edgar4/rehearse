// SPDX-License-Identifier: Apache-2.0

package scaffold_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/edgar4/thawtest/internal/config"
	"github.com/edgar4/thawtest/internal/plugin"
	"github.com/edgar4/thawtest/internal/scaffold"
	"github.com/edgar4/thawtest/pkg/spec"
)

func TestNewPluginsConform(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, language := range scaffold.Languages {
		for _, kind := range scaffold.Kinds {
			t.Run(language+"/"+kind, func(t *testing.T) {
				t.Parallel()
				if _, err := os.Stat("/usr/bin/python3"); language == "python" && (err != nil || runtime.GOOS == "windows") {
					t.Skip("the template needs /usr/bin/python3")
				}
				dir := filepath.Join(t.TempDir(), "x")
				next, err := scaffold.New(dir, "example.my-"+kind, kind, language, "dev")
				if err != nil {
					t.Fatal(err)
				}
				if language == "go" {
					sums, err := os.ReadFile(filepath.Join(repo, "go.sum"))
					if err != nil {
						t.Fatal(err)
					}
					mod, err := os.ReadFile(filepath.Join(repo, "go.mod"))
					if err != nil {
						t.Fatal(err)
					}
					text := strings.Replace(string(mod), "module github.com/edgar4/thawtest", "module example\n\nrequire github.com/edgar4/thawtest v0.0.0\n\nreplace github.com/edgar4/thawtest => "+filepath.ToSlash(repo), 1)
					for name, b := range map[string][]byte{"go.mod": []byte(text), "go.sum": sums} {
						if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
							t.Fatal(err)
						}
					}
					args := strings.Fields(strings.TrimPrefix(next[2], "go "))
					build := exec.Command("go", append([]string{args[0], "-mod=mod"}, args[1:]...)...)
					build.Dir = dir
					build.Env = append(os.Environ(), "GOFLAGS=", "GOPROXY=off")
					if out, err := build.CombinedOutput(); err != nil {
						t.Fatalf("%v\n%s", err, out)
					}
				}
				manifest := filepath.Join(dir, "manifest.json")
				if err := plugin.Seal(manifest); err != nil {
					t.Fatal(err)
				}
				sample, err := os.ReadFile(filepath.Join(dir, "sample.json"))
				if err != nil {
					t.Fatal(err)
				}
				backup := filepath.Join(dir, "sample", "backup.txt")
				if kind == "source" {
					if sample, err = json.Marshal(map[string]string{"path": backup}); err != nil {
						t.Fatal(err)
					}
				}
				m, _, err := plugin.ReadManifest(manifest)
				if err != nil {
					t.Fatal(err)
				}
				if sample, err = config.NormalizeConfig(m.ConfigSchema, sample); err != nil {
					t.Fatal(err)
				}
				s := &plugin.Store{Dir: t.TempDir(), EngineVersion: "test", Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
				cases, words, err := s.Conform(context.Background(), plugin.Trial{Manifest: manifest, Config: sample, Workspace: filepath.Join(dir, "sample"), Artifact: backup})
				if err != nil || len(cases) < 7 {
					t.Fatalf("%d cases, %v", len(cases), err)
				}
				for _, c := range cases {
					if !c.Passed {
						t.Errorf("%s: %s\n%s", c.Case, c.Detail, words)
					}
				}
			})
		}
	}
}

func TestNewRefusals(t *testing.T) {
	existing := t.TempDir()
	for name, args := range map[string][4]string{
		"kind":            {filepath.Join(existing, "a"), "example.x", "report", "go"},
		"language":        {filepath.Join(existing, "a"), "example.x", "step", "cobol"},
		"name":            {filepath.Join(existing, "a"), "x", "step", "go"},
		"path as name":    {filepath.Join(existing, "a"), "example.../x", "step", "go"},
		"existing folder": {existing, "example.x", "step", "go"},
	} {
		if _, err := scaffold.New(args[0], args[1], args[2], args[3], "dev"); spec.CodeOf(err) != spec.CodeConfigInvalid {
			t.Errorf("%s: %v", name, err)
		}
	}
	if left, _ := os.ReadDir(existing); len(left) != 0 {
		t.Errorf("left %v", left)
	}
}
