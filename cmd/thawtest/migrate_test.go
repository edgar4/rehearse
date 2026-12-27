// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/edgar4/thawtest/internal/fixture"
)

func TestPlansOfEarlierVersionsRunAndMigrate(t *testing.T) {
	s := setup(t, fixture.Default, time.Now(), "thawtest/v1alpha3", "thawtest/v1alpha1")
	plan := filepath.Join(s.dir, defaultPlanFile)
	r, rep := s.run()
	if r.exit != 0 || !strings.Contains(r.stderr, "thawtest migrate") || rep.SchemaVersion != "1alpha2" {
		t.Errorf("run: %+v", r)
	}
	before, err := os.ReadFile(plan)
	if err != nil {
		t.Fatal(err)
	}
	if r := s.exec("migrate"); r.exit != 0 || !strings.Contains(r.stdout, "Nothing was written") {
		t.Errorf("preview: %+v", r)
	}
	if now, _ := os.ReadFile(plan); string(now) != string(before) {
		t.Error("the preview changed the plan")
	}
	if err := os.Chmod(plan, 0o640); err != nil {
		t.Fatal(err)
	}
	if r := s.exec("migrate", "--write"); r.exit != 0 || !strings.Contains(r.stdout, "from thawtest/v1alpha1 to thawtest/v1alpha3") {
		t.Errorf("migrate: %+v", r)
	}
	if info, err := os.Stat(plan); err != nil || runtime.GOOS != "windows" && info.Mode().Perm() != 0o640 {
		t.Errorf("permissions: %v, %v", info.Mode(), err)
	}
	if r := s.exec("migrate", "--write"); r.exit != 0 || !strings.Contains(r.stdout, "already") {
		t.Errorf("second migration: %+v", r)
	}
	if r, _ := s.run(); r.exit != 0 || strings.Contains(r.stderr, "migrate") {
		t.Errorf("run after the migration: %+v", r)
	}
	if left, _ := filepath.Glob(filepath.Join(s.dir, ".thawtest-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

func TestPlansOfTheFormerName(t *testing.T) {
	s := setup(t, fixture.Default, time.Now(), "thawtest/v1alpha3", "rehearse/v1alpha1")
	if r := s.exec("validate"); r.exit != 2 || !strings.Contains(r.stderr, "thawtest migrate --write") {
		t.Errorf("validate: %+v", r)
	}
	if r := s.exec("migrate", "--write"); r.exit != 0 {
		t.Errorf("migrate: %+v", r)
	}
	if r, _ := s.run(); r.exit != 0 {
		t.Errorf("run: %+v", r)
	}
}
