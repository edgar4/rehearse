// SPDX-License-Identifier: Apache-2.0

// Command thawtest tests version-controlled recovery plans.
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"runtime"
	"runtime/debug"
	"strings"

	"github.com/edgar4/thawtest/internal/planner"
	"github.com/edgar4/thawtest/pkg/plugin"
	"github.com/edgar4/thawtest/pkg/spec"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

const (
	exitOK    = 0
	exitUsage = 2
)

type command struct {
	name, args, help string
	run              func(c *cli, args []string) error
}

var commands = []command{
	{"demo", "[--state-dir DIR]", "try it with a small made-up backup", (*cli).demo},
	{"init", "[--backup FILE [--image IMAGE]] [-f FILE] [--force]", "write a plan for your backup", (*cli).init},
	{"validate", "[-f FILE] [--state-dir DIR]", "check a plan without reading any backup", (*cli).validate},
	{"migrate", "[-f FILE] [--write]", "change a plan to the newest plan version", (*cli).migrate},
	{"plan", "[-f FILE] [--state-dir DIR] [--format text|json]", "show what a run would do", (*cli).plan},
	{"run", "[-f FILE] [--allow-source-root FOLDER] [--dedicated-host --trust-image IMAGE] [--state-dir DIR] [--format text|json]", "test the recovery and clean up", (*cli).run},
	{"rehearse", "[-f FILE] --machine NAME=ssh://USER@HOST|local [--target-time TIME] [--dry-run] [--state-dir DIR] [--format text|json]", "run registered plans on several machines as one test", (*cli).rehearse},
	{"report", "RUN_ID|REHEARSAL_ID [--format json|junit] [--state-dir DIR]", "print the report of a run or rehearsal", (*cli).report},
	{"history", "[--limit N] [--rehearsals] [--state-dir DIR] [--format text|json]", "list earlier runs", (*cli).history},
	{"cleanup", "RUN_ID [--dry-run] [--state-dir DIR]", "remove what an interrupted run left behind", (*cli).cleanup},
	{"prune", "--older-than-days N [--dry-run] [--state-dir DIR]", "delete the records of old runs", (*cli).prune},
	{"status", "[--max-age 26h] [--state-dir DIR] [--format text|json]", "tell whether every registered plan passed lately", (*cli).status},
	{"plans", "add [-f FILE] [--schedule CRON --timezone ZONE | --no-schedule] [approvals as for run] | list | remove NAME | run NAME [--target-time TIME]", "register plans for the dashboard, schedules and rehearsals", (*cli).plans},
	{"serve", "[--listen 127.0.0.1:7331] [--metrics] [--notify URL] [--state-dir DIR]", "show the dashboard and API on this machine", (*cli).serve},
	{"daemon", "[--listen 127.0.0.1:7331] [--metrics] [--notify URL] [--state-dir DIR]", "run registered plans on their schedules", (*cli).daemon},
	{"cancel", "RUN_ID [--state-dir DIR]", "stop a run of serve or daemon", (*cli).cancel},
	{"adapters", "list [--state-dir DIR] [--format text|json]", "list the installed adapters", (*cli).adapters},
	{"plugin", "new NAME --kind KIND --language go|python | seal MANIFEST | test MANIFEST --approve | install MANIFEST --approve | remove NAME", "write and manage adapters that are separate programs", (*cli).plugin},
	{"doctor", "[--state-dir DIR] [--format text|json]", "check what this machine can do", (*cli).doctor},
	{"version", "", "print the binary and specification versions", (*cli).version},
}

type cli struct {
	stdout, stderr io.Writer
	ask            *bufio.Reader // answers of a person, or nil
}

// exitError carries an exit code for a result that was already printed.
type exitError int

func (e exitError) Error() string { return fmt.Sprintf("exit %d", int(e)) }

type usageError string

func (e usageError) Error() string { return string(e) }

func main() {
	if info, ok := debug.ReadBuildInfo(); ok && version == "dev" && strings.HasPrefix(info.Main.Version, "v") {
		version = info.Main.Version
	}
	var ask *bufio.Reader
	if terminal(os.Stdin) && terminal(os.Stderr) {
		ask = bufio.NewReader(os.Stdin)
	}
	os.Exit(run(os.Args[1:], ask, os.Stdout, os.Stderr))
}

func terminal(f *os.File) bool {
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err == nil && !os.SameFile(info, null)
}

func run(args []string, ask *bufio.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		usage(stderr)
		return exitUsage
	}
	switch args[0] {
	case "help", "-h", "--help":
		usage(stdout)
		return exitOK
	}
	for _, cmd := range commands {
		if cmd.name == args[0] {
			return finish(stderr, cmd, cmd.run(&cli{stdout, stderr, ask}, args[1:]))
		}
	}
	fmt.Fprintf(stderr, "unknown command %q\n\n", args[0])
	usage(stderr)
	return exitUsage
}

func finish(stderr io.Writer, cmd command, err error) int {
	if err == nil || errors.Is(err, flag.ErrHelp) {
		return exitOK
	}
	if e, ok := errors.AsType[exitError](err); ok {
		return int(e)
	}
	if e, ok := errors.AsType[usageError](err); ok {
		fmt.Fprintf(stderr, "%s\nusage: thawtest %s %s\n", e, cmd.name, cmd.args)
		return exitUsage
	}
	if e, ok := errors.AsType[*spec.Error](err); ok {
		fmt.Fprintf(stderr, "error %s: %s\n", e.Code, e.Message)
	} else {
		fmt.Fprintf(stderr, "error: %s\n", err)
	}
	return planner.RefusalExit(err)
}

func usage(w io.Writer) {
	fmt.Fprint(w, "Usage: thawtest <command>\n\nCommands:\n")
	for _, c := range commands {
		fmt.Fprintf(w, "  %-9s %s\n", c.name, c.help)
	}
	fmt.Fprintln(w, "\nNew here? Run: thawtest demo")
}

// parse reads flags and exactly want positional arguments, in any order.
func (c *cli) parse(name string, args []string, want int, define func(*flag.FlagSet)) ([]string, error) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	if define != nil {
		define(fs)
	}
	var positional []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				fmt.Fprintf(c.stdout, "Flags of thawtest %s:\n", name)
				fs.SetOutput(c.stdout)
				fs.PrintDefaults()
				return nil, err
			}
			return nil, usageError(err.Error())
		}
		if fs.NArg() == 0 {
			break
		}
		positional = append(positional, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(positional) != want {
		if want == 0 {
			return nil, usageError("thawtest " + name + " takes no arguments")
		}
		return nil, usageError(fmt.Sprintf("thawtest %s takes %d argument(s)", name, want))
	}
	return positional, nil
}

func (c *cli) version(args []string) error {
	if _, err := c.parse("version", args, 0, nil); err != nil {
		return err
	}
	fmt.Fprintf(c.stdout, "thawtest %s (%s/%s)\nplans %s, also reads %s and %s\nreports %s\nplugin protocols %s\n", version, runtime.GOOS, runtime.GOARCH,
		spec.APIVersion, spec.APIVersionV1Alpha2, spec.APIVersionV1Alpha1, spec.ReportVersion, strings.Join(plugin.ProtocolVersions, ", "))
	return nil
}
