// SPDX-License-Identifier: Apache-2.0

// Command rehearse validates and rehearses version-controlled recovery plans.
package main

import (
	"fmt"
	"io"
	"os"
	"runtime"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const (
	exitOK    = 0
	exitUsage = 2

	specVersion = "rehearse/v1alpha1"
)

const usage = `Usage: rehearse <command>

Commands:
  version   print the binary and specification versions
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return exitUsage
	}
	switch args[0] {
	case "version":
		if len(args) > 1 {
			fmt.Fprintln(stderr, "rehearse version takes no arguments")
			return exitUsage
		}
		fmt.Fprintf(stdout, "rehearse %s (%s/%s)\nspec %s\n", version, runtime.GOOS, runtime.GOARCH, specVersion)
		return exitOK
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return exitOK
	default:
		fmt.Fprintf(stderr, "unknown command %q\n\n%s", args[0], usage)
		return exitUsage
	}
}
