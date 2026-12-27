// SPDX-License-Identifier: Apache-2.0

// Command makefixture creates the synthetic backups for the example plans.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/edgar4/thawtest/internal/fixture"
)

func main() {
	dir := filepath.Join("examples", "fixtures")
	for name, files := range map[string][]fixture.File{"backup": fixture.Default, "application": fixture.Application} {
		b, err := fixture.Archive(files)
		if err == nil {
			err = fixture.Write(dir, name, b, time.Now())
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	if err := fixture.WriteShop(dir, time.Now()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("Created synthetic backups in", dir)
}
