// SPDX-License-Identifier: Apache-2.0

// Command makefixture creates the synthetic backup for filesystem.yaml.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/edgar4/rehearse/internal/fixture"
)

func main() {
	dir := filepath.Join("examples", "fixtures")
	b, err := fixture.Archive(fixture.Default)
	if err == nil {
		err = fixture.Write(dir, b, time.Now())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("Created a synthetic backup in", dir)
}
