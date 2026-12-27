// SPDX-License-Identifier: Apache-2.0

package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/edgar4/thawtest/internal/config"
	"github.com/edgar4/thawtest/internal/rehearsal"
	"github.com/edgar4/thawtest/pkg/spec"
)

func (c *cli) rehearse(args []string) error {
	var file, format, stateDir, program string
	var addresses list
	var target *time.Time
	dryRun := false
	if _, err := c.parse("rehearse", args, 0, func(fs *flag.FlagSet) {
		fs.StringVar(&file, "f", "rehearsal.yaml", "rehearsal `file`")
		fs.Var(&addresses, "machine", "say where a machine is, as `NAME=ssh://user@host` or NAME=local (repeatable)")
		fs.StringVar(&program, "remote-program", "thawtest", "`path` of Thawtest on the other machines")
		fs.BoolVar(&dryRun, "dry-run", false, "only check the file and show the order")
		targetFlag(fs, &target)
		formatFlag(fs, &format)
		stateFlag(fs, &stateDir)
	}); err != nil {
		return err
	}
	if err := checkFormat(format); err != nil {
		return err
	}
	data, err := readPlanFile(file, file)
	if err != nil {
		return err
	}
	def, err := config.DecodeRehearsal(file, data)
	if err != nil {
		return err
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	dir, err := stateDirOr(stateDir)
	if err != nil {
		return err
	}
	machines := map[string]rehearsal.Machine{}
	for _, a := range addresses {
		name, m, err := rehearsal.ParseMachine(a, self, dir, program)
		if err != nil {
			return err
		}
		if _, twice := machines[name]; twice {
			return usageError("the machine " + name + " is given twice")
		}
		machines[name] = m
	}
	if dryRun {
		order, err := rehearsal.Check(def, machines)
		if err != nil {
			return err
		}
		if _, err := rehearsal.Target(def, target, time.Now()); err != nil {
			return err
		}
		for _, m := range order {
			after := ""
			if len(m.DependsOn) > 0 {
				after = ", after " + strings.Join(m.DependsOn, ", ")
			}
			fmt.Fprintf(c.stdout, "%s: plan %s on %s%s\n", m.ID, m.Plan, m.Machine, after)
		}
		fmt.Fprintln(c.stdout, "\nNo machine was contacted.")
		return nil
	}
	store, _, err := openStore(stateDir)
	if err != nil {
		return err
	}
	defer store.Close()
	ctx, stop := interruptible()
	defer stop()
	runner := &rehearsal.Runner{Store: store, Machines: machines, Version: version, Now: time.Now, Log: c.stderr}
	r, err := runner.Run(ctx, def, target, func(id string) { fmt.Fprintln(c.stderr, "rehearsal", id) })
	if err != nil {
		return err
	}
	if format == "json" {
		if err := writeJSON(c.stdout, r); err != nil {
			return err
		}
	} else {
		summarizeRehearsal(c.stdout, r)
	}
	if r.ExitCode != 0 {
		return exitError(r.ExitCode)
	}
	return nil
}

func summarizeRehearsal(w io.Writer, r *spec.RehearsalReport) {
	fmt.Fprintf(w, "%s: %s (exit %d)\n\n", r.Name, strings.ToUpper(string(r.Outcome)), r.ExitCode)
	t := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, m := range r.Members {
		detail := m.RunID
		if m.Code != spec.CodeOK {
			detail = strings.TrimSpace(detail + " " + string(m.Code) + ": " + m.Message)
		}
		fmt.Fprintf(t, "member\t%s\t%s\t%s on %s\t%s\n", m.ID, m.Status, m.Plan, m.Machine, detail)
	}
	writeObjectives(t, r.Objectives)
	t.Flush()
	writeCauses(w, r.Causes)
	fmt.Fprintf(w, "\nReport: thawtest report %s\n", r.RehearsalID)
}

func (c *cli) rehearsals(stateDir, format string, limit int) error {
	store, _, err := openStore(stateDir)
	if err != nil {
		return err
	}
	defer store.Close()
	all, err := rehearsal.List(store)
	if err != nil {
		return err
	}
	all = all[:min(limit, len(all))]
	if format == "json" {
		return writeJSON(c.stdout, all)
	}
	if len(all) == 0 {
		fmt.Fprintln(c.stdout, "There are no rehearsals yet.")
		return nil
	}
	t := tabwriter.NewWriter(c.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(t, "REHEARSAL\tNAME\tSTARTED\tRESULT")
	for _, r := range all {
		fmt.Fprintf(t, "%s\t%s\t%s\t%s\n", r.RehearsalID, r.Name, r.StartedAt.Local().Format(time.DateTime), r.Outcome)
	}
	return t.Flush()
}
