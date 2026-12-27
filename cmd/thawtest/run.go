// SPDX-License-Identifier: Apache-2.0

package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/edgar4/thawtest/internal/engine"
	"github.com/edgar4/thawtest/internal/history"
	"github.com/edgar4/thawtest/internal/journal"
	"github.com/edgar4/thawtest/internal/planner"
	"github.com/edgar4/thawtest/internal/policy"
	"github.com/edgar4/thawtest/internal/rehearsal"
	"github.com/edgar4/thawtest/internal/report"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

type list []string

func (l *list) String() string     { return strings.Join(*l, ", ") }
func (l *list) Set(s string) error { *l = append(*l, s); return nil }

// approvals are the decisions that an operator makes with flags.
type approvals struct {
	roots, images, endpoints, credentials list
	dedicated                             bool
	maxBytes                              int64
}

func (a *approvals) flags(fs *flag.FlagSet) {
	fs.Var(&a.roots, "allow-source-root", "approve reading backups below this `folder` (repeatable)")
	fs.Var(&a.images, "trust-image", "approve starting this container `image`, exactly as the plan names it (repeatable)")
	fs.Var(&a.endpoints, "allow-endpoint", "approve reading backups from this server `URL`, exactly as the plan names it (repeatable)")
	fs.Var(&a.credentials, "credential", "supply a credential to sources and plugin steps, as `NAME=FILE` (repeatable)")
	fs.BoolVar(&a.dedicated, "dedicated-host", false, "confirm that this machine is set aside for recovery tests; containers share its kernel")
	fs.Int64Var(&a.maxBytes, "max-bytes", 0, "refuse plans whose maxBytes is above this `number`; 0 allows any")
}

func (a *approvals) host(planFile string) (*policy.Host, error) {
	p := policy.Approvals{DedicatedHost: a.dedicated, TrustedImages: a.images, Endpoints: a.endpoints, Credentials: map[string]string{}, MaxBytes: a.maxBytes}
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
	// Otherwise the program would end without cleanup if it writes a message
	// and nobody reads its output any more.
	signal.Notify(make(chan os.Signal, 1), syscall.SIGPIPE)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	context.AfterFunc(ctx, stop)
	return ctx, stop
}

func targetFlag(fs *flag.FlagSet, target **time.Time) {
	fs.Func("target-time", "restore to this RFC 3339 `time` instead of the recoveryPoint of the plan", func(s string) (err error) {
		if s == "" {
			return usageError("--target-time is empty")
		}
		*target, err = (&spec.TargetPoint{Time: s}).At(time.Time{})
		return err
	})
}

func stateFlag(fs *flag.FlagSet, dir *string) {
	fs.StringVar(dir, "state-dir", "", "`folder` for run records (default: thawtest in the user data folder)")
}

func defaultStateDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", usageError("the user data folder is unknown; use --state-dir")
	}
	switch runtime.GOOS {
	case "windows":
		return filepath.Join(cmp.Or(os.Getenv("LocalAppData"), filepath.Join(home, "AppData", "Local")), "thawtest"), nil
	case "darwin":
		return filepath.Join(home, "Library", "Application Support", "thawtest"), nil
	}
	return filepath.Join(cmp.Or(os.Getenv("XDG_DATA_HOME"), filepath.Join(home, ".local", "share")), "thawtest"), nil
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

func (c *cli) run(args []string) error {
	var file, format, stateDir string
	var a approvals
	var target *time.Time
	if _, err := c.parse("run", args, 0, func(fs *flag.FlagSet) {
		targetFlag(fs, &target)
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
	if err := p.Aim(target); err != nil {
		return err
	}
	if err := c.plugins(dir).Verify(p.Adapters); err != nil {
		return err
	}
	c.warn(p)
	given := len(a.args())
	if err := c.approve(p, file, &a); err != nil {
		return err
	}
	if args := a.args(); len(args) > given {
		command := "thawtest run"
		if file != defaultPlanFile {
			command += " -f " + shellWord(file)
		}
		fmt.Fprintf(c.stderr, "\nThe same without questions, for scripts:\n\n  %s %s\n\n", command, strings.Join(args, " "))
	}
	host, err := a.host(file)
	if err != nil {
		return err
	}
	ctx, stop := interruptible()
	defer stop()
	return c.execute(ctx, e, p, host, format)
}

func (c *cli) execute(ctx context.Context, e *engine.Engine, p *planner.Plan, host *policy.Host, format string) error {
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
	if slices.Contains(p.Recovery.Spec.Outputs, "junit") {
		fmt.Fprintln(c.stderr, "JUnit report:", e.Store.JUnitPath(r.RunID))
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
	writeObjectives(t, r.Objectives)
	for _, x := range r.RecoveryPoints {
		at := "time unknown"
		if x.RecoveredAt != nil {
			at = "from " + x.RecoveredAt.UTC().Format(time.RFC3339)
		}
		if n := len(x.Parts); n > 1 {
			at += fmt.Sprintf(", %d backups and logs", n)
		}
		fmt.Fprintf(t, "backup\t%s\t%s\t\n", x.SourceID, at)
	}
	fmt.Fprintf(t, "cleanup\t\t%s\t\n", r.Cleanup.Status)
	t.Flush()
	writeCauses(w, r.Causes)
	if r.Cleanup.Status == spec.CleanupIncomplete {
		fmt.Fprintf(w, "\nRestored data is still on this machine. Try: thawtest cleanup %s", r.RunID)
	}
	fmt.Fprintf(w, "\nReport: thawtest report %s\n", r.RunID)
}

func writeObjectives(t io.Writer, objectives spec.ObjectiveResults) {
	for _, o := range objectives.Set() {
		observed := "unknown"
		if o.ObservedMs != nil {
			observed = (time.Duration(*o.ObservedMs) * time.Millisecond).String()
		}
		fmt.Fprintf(t, "objective\t%s\t%s\t%s, at most %s allowed\n", o.Name, o.Status, observed, time.Duration(*o.TargetMs)*time.Millisecond)
	}
}

// writeCauses leaves out what the table of tasks already shows.
func writeCauses(w io.Writer, causes []spec.Error) {
	for _, x := range causes {
		if x.TaskID == "" || x.Stage == "discover" || x.Stage == "fetch" {
			fmt.Fprintf(w, "\n%s during %s: %s", x.Code, x.Stage, x.Message)
		}
	}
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
	if rehearsal.IsID(pos[0]) {
		b, r, err := rehearsal.Read(e.Store, pos[0])
		if err == nil && format == "junit" {
			b, err = report.JUnitRehearsal(r)
		}
		if err == nil {
			_, err = c.stdout.Write(b)
		}
		return err
	}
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
	limit, rehearsals := 20, false
	if _, err := c.parse("history", args, 0, func(fs *flag.FlagSet) {
		stateFlag(fs, &stateDir)
		formatFlag(fs, &format)
		fs.IntVar(&limit, "limit", 20, "show at most this many")
		fs.BoolVar(&rehearsals, "rehearsals", false, "list rehearsals on several machines instead of runs")
	}); err != nil {
		return err
	}
	if err := checkFormat(format); err != nil {
		return err
	}
	if limit < 1 {
		return usageError("--limit must be at least 1")
	}
	if rehearsals {
		return c.rehearsals(stateDir, format, limit)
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
		return usageError("the only action is: thawtest adapters list")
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
