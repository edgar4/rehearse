// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/edgar4/thawtest/internal/config"
	"github.com/edgar4/thawtest/pkg/spec"
)

func (c *cli) migrate(args []string) error {
	file, write := "", false
	if _, err := c.parse("migrate", args, 0, func(fs *flag.FlagSet) {
		fileFlag(fs, &file)
		fs.BoolVar(&write, "write", false, "change the file; without it, only say what would change")
	}); err != nil {
		return err
	}
	// Resolved once, so that the file that is written is the one that was read.
	real, err := filepath.EvalSymlinks(file)
	if err != nil {
		real = file
	}
	data, err := readPlanFile(real, file)
	if err != nil {
		return err
	}
	out, from, err := config.Migrate(file, data)
	if err != nil {
		return err
	}
	if from == spec.APIVersion {
		fmt.Fprintf(c.stdout, "%s already has the newest version, %s.\n", file, spec.APIVersion)
		return nil
	}
	if r, err := config.Decode(file, out); err == nil && r.Spec.Policies.MaxParallel > 1 {
		fmt.Fprintf(c.stdout, "Note: maxParallel is %d. It had no effect before, but lets tasks run at the same time in the new version.\n", r.Spec.Policies.MaxParallel)
	}
	if !write {
		fmt.Fprintf(c.stdout, "%s would change from %s to %s. Nothing was written; repeat the command with --write.\n", file, from, spec.APIVersion)
		return nil
	}
	if err := replaceFile(real, out); err != nil {
		return spec.NewError(spec.CodeConfigInvalid, fmt.Sprintf("%q cannot be written", file))
	}
	fmt.Fprintf(c.stdout, "Changed %s from %s to %s. If the plan is registered, register it again with: thawtest plans add\n", file, from, spec.APIVersion)
	return nil
}

// replaceFile never leaves a half-written file and keeps permissions.
func replaceFile(name string, content []byte) error {
	info, err := os.Stat(name)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(name), ".thawtest-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(content)
	if err := errors.Join(err, f.Sync(), f.Close(), os.Chmod(f.Name(), info.Mode().Perm())); err != nil {
		return err
	}
	return os.Rename(f.Name(), name)
}
