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
	if err := overwrite(real, out); err != nil {
		return spec.NewError(spec.CodeConfigInvalid, fmt.Sprintf("%q cannot be written", file))
	}
	fmt.Fprintf(c.stdout, "Changed %s from %s to %s. If the plan is registered, register it again with: thawtest plans add\n", file, from, spec.APIVersion)
	return nil
}

// overwrite keeps the owner, the permissions and links of a file. The versions
// have the same length, so only a few bytes in the middle change.
func overwrite(name string, content []byte) error {
	f, err := os.OpenFile(name, os.O_WRONLY, 0)
	if err != nil {
		return err
	}
	_, err = f.WriteAt(content, 0)
	return errors.Join(err, f.Truncate(int64(len(content))), f.Sync(), f.Close())
}
