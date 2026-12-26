// SPDX-License-Identifier: Apache-2.0

package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/edgar4/rehearse/internal/engine"
	"github.com/edgar4/rehearse/internal/history"
	"github.com/edgar4/rehearse/internal/journal"
	"github.com/edgar4/rehearse/internal/planner"
	"github.com/edgar4/rehearse/internal/policy"
	"github.com/edgar4/rehearse/internal/report"
	"github.com/edgar4/rehearse/pkg/sdk"
	"github.com/edgar4/rehearse/pkg/spec"
)

//go:embed template.yaml
var template []byte

type list []string

func (l *list) String() string     { return strings.Join(*l, ", ") }
func (l *list) Set(s string) error { *l = append(*l, s); return nil }

// approvals are the decisions that an operator makes with flags.
type approvals struct {
	roots, images, endpoints, credentials list
	dedicated                             bool
}

func (a *approvals) flags(fs *flag.FlagSet) {
	fs.Var(&a.roots, "allow-source-root", "approve reading backups below this `folder` (repeatable)")
	fs.Var(&a.images, "trust-image", "approve starting this container `image`, exactly as the plan names it (repeatable)")
	fs.Var(&a.endpoints, "allow-endpoint", "approve reading backups from this server `URL`, exactly as the plan names it (repeatable)")
	fs.Var(&a.credentials, "credential", "supply a credential to sources, as `NAME=FILE` (repeatable)")
	fs.BoolVar(&a.dedicated, "dedicated-host", false, "confirm that this machine is set aside for recovery tests; containers share its kernel")
}

func (a *approvals) host(planFile string) (*policy.Host, error) {
	p := policy.Approvals{DedicatedHost: a.dedicated, TrustedImages: a.images, Endpoints: a.endpoints, Credentials: map[string]string{}}
	for _, root := range a.roots {
		abs, err := filepath.Abs(root)
		if err != nil {
			return nil, usageError("the approved folder cannot be resolved")
		}
		p.SourceRoots = append(p.SourceRoots, abs)
	}
	for _, c := range a.credentials {
		name, path, ok := strings.Cut(c, "=")
		if !ok || name == "" || path == "" {
			return nil, usageError("--credential must look like NAME=FILE")
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return nil, usageError("the credential file cannot be resolved")
		}
		p.Credentials[name] = abs
	}
	return policy.New(planFile, p)
}

// interruptible ends at the first interrupt, so that cleanup can follow. A
// second one ends the program at once and leaves the rest to the cleanup
// command.
func interruptible() (context.Context, context.CancelFunc) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)
	return ctx, stop
}

func stateFlag(fs *flag.FlagSet, dir *string) {
	fs.StringVar(dir, "state-dir", "", "`folder` for run records (default: rehearse in the user data folder)")
}

func defaultStateDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", usageError("the user data folder is unknown; use --state-dir")
	}
	switch runtime.GOOS {
	case "windows":
		return filepath.Join(cmp.Or(os.Getenv("LocalAppData"), filepath.Join(home, "AppData", "Local")), "rehearse"), nil
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "rehearse"), nil
	}
	return filepath.Join(cmp.Or(os.Getenv("XDG_DATA_HOME"), filepath.Join(home, ".local", "share")), "rehearse"), nil
}

func stateDirOr(dir string) (string, error) {
	if dir == "" {
		return defaultStateDir()
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", usageError("the state folder cannot be resolved")
	}
	return abs, nil
}

func openStore(dir string) (*journal.Store, string, error) {
	dir, err := stateDirOr(dir)
	if err != nil {
		return nil, "", err
	}
	s, err := journal.Open(dir)
	return s, dir, err
}

// openEngine also explains runs that were interrupted earlier.
func (c *cli) openEngine(stateDir string) (*engine.Engine, error) {
	store, dir, err := openStore(stateDir)
	if err != nil {
		return nil, err
	}
	reg, err := c.registry(dir, store.WorkspaceDir())
	if err != nil {
		store.Close()
		return nil, err
	}
	digest, err := binaryDigest()
	if err != nil {
		store.Close()
		return nil, spec.NewError(spec.CodeJournalError, "the running program cannot be identified")
	}
	e := &engine.Engine{Store: store, Registry: reg, Version: version, BinarySHA256: digest, Now: time.Now,
		Log: c.log()}
	if err := e.Reconcile(context.Background()); err != nil {
		store.Close()
		return nil, err
	}
	return e, nil
}

func binaryDigest() (string, error) {
	path, err := os.Executable()
	if err != nil {
		return "", err
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func (c *cli) init(args []string) error {
	file, force := "", false
	if _, err := c.parse("init", args, 0, func(fs *flag.FlagSet) {
		fileFlag(fs, &file)
		fs.BoolVar(&force, "force", false, "replace an existing file")
	}); err != nil {
		return err
	}
	mode := os.O_CREATE | os.O_WRONLY | os.O_EXCL
	if force {
		mode = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	}
	f, err := os.OpenFile(file, mode, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return usageError(fmt.Sprintf("%q already exists; use --force to replace it", file))
	}
	if err == nil {
		_, err = f.Write(template)
		err = errors.Join(err, f.Close())
	}
	if err != nil {
		return spec.NewError(spec.CodeConfigInvalid, fmt.Sprintf("%q cannot be written", file))
	}
	fmt.Fprintf(c.stdout, "Created %s. Edit it, then try: rehearse validate -f %s\n", file, file)
	fmt.Fprintln(c.stdout, "A run may only read backups below folders that you approve with --allow-source-root.")
	return nil
}

func (c *cli) run(args []string) error {
	var file, format, stateDir string
	var a approvals
	if _, err := c.parse("run", args, 0, func(fs *flag.FlagSet) {
		fileFlag(fs, &file)
		formatFlag(fs, &format)
		stateFlag(fs, &stateDir)
		a.flags(fs)
	}); err != nil {
		return err
	}
	if err := checkFormat(format); err != nil {
		return err
	}
	recovery, err := readPlan(file, file)
	if err != nil {
		return err
	}
	host, err := a.host(file)
	if err != nil {
		return err
	}
	e, err := c.openEngine(stateDir)
	if err != nil {
		return err
	}
	defer e.Store.Close()
	p, err := planner.Build(recovery, e.Registry)
	if err != nil {
		return err
	}
	dir, err := stateDirOr(stateDir)
	if err != nil {
		return err
	}
	if err := c.plugins(dir).Verify(p.Adapters); err != nil {
		return err
	}
	c.warn(p)

	ctx, stop := interruptible()
	defer stop()

	r, err := e.Run(ctx, p, host, func(id string) { fmt.Fprintln(c.stderr, "run", id) })
	if err != nil {
		return err
	}
	if format == "json" {
		if err := writeJSON(c.stdout, r); err != nil {
			return err
		}
	} else {
		summarize(c.stdout, r)
	}
	if r.ExitCode != 0 {
		return exitError(r.ExitCode)
	}
	return nil
}

func summarize(w io.Writer, r *spec.Report) {
	fmt.Fprintf(w, "%s: %s (exit %d)\n\n", r.PlanName, strings.ToUpper(string(r.Outcome)), r.ExitCode)
	t := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, group := range []struct {
		name  string
		tasks []spec.TaskResult
	}{{"step", r.Steps}, {"check", r.Checks}} {
		for _, x := range group.tasks {
			detail := ""
			if x.Code != spec.CodeOK {
				detail = string(x.Code) + ": " + x.Message
			}
			if !x.Required {
				detail = strings.TrimSpace("(optional) " + detail)
			}
			fmt.Fprintf(t, "%s\t%s\t%s\t%s\n", group.name, x.ID, x.Status, detail)
		}
	}
	for i, o := range []spec.ObjectiveResult{r.Objectives.RTO, r.Objectives.RPO} {
		if o.Status == spec.StatusNotApplicable {
			continue
		}
		observed := "unknown"
		if o.ObservedMs != nil {
			observed = (time.Duration(*o.ObservedMs) * time.Millisecond).String()
		}
		fmt.Fprintf(t, "objective\t%s\t%s\t%s, at most %s allowed\n", []string{"recovery time", "backup age"}[i], o.Status, observed, time.Duration(*o.TargetMs)*time.Millisecond)
	}
	fmt.Fprintf(t, "cleanup\t\t%s\t\n", r.Cleanup.Status)
	t.Flush()
	for _, x := range r.Causes {
		if x.TaskID == "" || x.Stage == "discover" || x.Stage == "fetch" {
			fmt.Fprintf(w, "\n%s during %s: %s", x.Code, x.Stage, x.Message)
		}
	}
	if r.Cleanup.Status == spec.CleanupIncomplete {
		fmt.Fprintf(w, "\nRestored data is still on this machine. Try: rehearse cleanup %s", r.RunID)
	}
	fmt.Fprintf(w, "\nReport: rehearse report %s\n", r.RunID)
}

func (c *cli) report(args []string) error {
	var stateDir, format string
	pos, err := c.parse("report", args, 1, func(fs *flag.FlagSet) {
		stateFlag(fs, &stateDir)
		fs.StringVar(&format, "format", "json", "output format: json or junit")
	})
	if err != nil {
		return err
	}
	if format != "json" && format != "junit" {
		return usageError("--format must be json or junit")
	}
	e, err := c.openEngine(stateDir)
	if err != nil {
		return err
	}
	defer e.Store.Close()
	b, err := e.Store.ReadReport(pos[0])
	if err != nil {
		return err
	}
	if format == "junit" {
		var r spec.Report
		if err := json.Unmarshal(b, &r); err != nil {
			return spec.NewError(spec.CodeJournalError, "the stored report cannot be read")
		}
		if b, err = report.JUnit(&r); err != nil {
			return err
		}
	}
	_, err = c.stdout.Write(b)
	return err
}

func (c *cli) history(args []string) error {
	var stateDir, format string
	limit := 20
	if _, err := c.parse("history", args, 0, func(fs *flag.FlagSet) {
		stateFlag(fs, &stateDir)
		formatFlag(fs, &format)
		fs.IntVar(&limit, "limit", 20, "show at most this many runs")
	}); err != nil {
		return err
	}
	if err := checkFormat(format); err != nil {
		return err
	}
	if limit < 1 {
		return usageError("--limit must be at least 1")
	}
	e, err := c.openEngine(stateDir)
	if err != nil {
		return err
	}
	defer e.Store.Close()
	entries, err := history.List(e.Store)
	if err != nil {
		return err
	}
	entries = entries[:min(limit, len(entries))]
	if format == "json" {
		return writeJSON(c.stdout, entries)
	}
	if len(entries) == 0 {
		fmt.Fprintln(c.stdout, "There are no runs yet.")
		return nil
	}
	t := tabwriter.NewWriter(c.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(t, "RUN\tPLAN\tSTARTED\tRESULT\tLEFTOVERS")
	for _, h := range entries {
		started, left := "", "none"
		if !h.StartedAt.IsZero() {
			started = h.StartedAt.Local().Format(time.DateTime)
		}
		if h.Leftovers {
			left = "yes, run cleanup"
		}
		if h.State == history.StateActive || h.State == history.StateDamaged {
			left = "unknown"
		}
		fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%s\n", h.RunID, h.Plan, started, h.State, left)
	}
	return t.Flush()
}

func (c *cli) cleanup(args []string) error {
	var stateDir string
	dryRun := false
	pos, err := c.parse("cleanup", args, 1, func(fs *flag.FlagSet) {
		stateFlag(fs, &stateDir)
		fs.BoolVar(&dryRun, "dry-run", false, "only show what would be removed")
	})
	if err != nil {
		return err
	}
	e, err := c.openEngine(stateDir)
	if err != nil {
		return err
	}
	defer e.Store.Close()
	left, err := e.Cleanup(context.Background(), pos[0], dryRun)
	if err != nil {
		return err
	}
	switch {
	case left.Resource == "":
		fmt.Fprintln(c.stdout, "There is nothing to clean up.")
	case left.Ownership != sdk.OwnershipProven:
		fmt.Fprintln(c.stdout, "The workspace exists, but it is not marked as belonging to this run and would not be removed.")
	case dryRun:
		fmt.Fprintln(c.stdout, "The workspace of this run would be removed.")
	default:
		fmt.Fprintln(c.stdout, "The workspace of this run was removed.")
	}
	return nil
}

type adapterEntry struct {
	Name     string   `json:"name"`
	Kind     sdk.Kind `json:"kind"`
	Version  string   `json:"version"`
	Plugin   bool     `json:"plugin"`
	Provides []string `json:"provides"`
	Requires []string `json:"requires"`
}

func (c *cli) adapters(args []string) error {
	var format, stateDir string
	pos, err := c.parse("adapters", args, 1, func(fs *flag.FlagSet) { formatFlag(fs, &format); stateFlag(fs, &stateDir) })
	if err != nil {
		return err
	}
	if pos[0] != "list" {
		return usageError("the only action is: rehearse adapters list")
	}
	if err := checkFormat(format); err != nil {
		return err
	}
	if stateDir, err = stateDirOr(stateDir); err != nil {
		return err
	}
	reg, err := c.registry(stateDir, "")
	if err != nil {
		return err
	}
	var out []adapterEntry
	for _, d := range reg.Descriptors() {
		out = append(out, adapterEntry{d.Name, d.Kind, d.Version, d.SHA256 != "", append([]string{}, d.Provides...), append([]string{}, d.Requires...)})
	}
	if format == "json" {
		return writeJSON(c.stdout, out)
	}
	t := tabwriter.NewWriter(c.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(t, "NAME\tKIND\tVERSION\tFROM")
	for _, a := range out {
		from := "built-in"
		if a.Plugin {
			from = "plugin"
		}
		fmt.Fprintf(t, "%s\t%s\t%s\t%s\n", a.Name, a.Kind, a.Version, from)
	}
	return t.Flush()
}
