// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/edgar4/thawtest/internal/engine"
	"github.com/edgar4/thawtest/internal/history"
	"github.com/edgar4/thawtest/internal/journal"
	"github.com/edgar4/thawtest/internal/planner"
	"github.com/edgar4/thawtest/internal/rehearsal"
	"github.com/edgar4/thawtest/internal/service"
	"github.com/edgar4/thawtest/pkg/spec"
)

func (c *cli) plans(args []string) error {
	if len(args) == 0 {
		return usageError("choose an action")
	}
	switch args[0] {
	case "add":
		return c.plansAdd(args[1:])
	case "list":
		return c.plansList(args[1:])
	case "remove":
		return c.plansRemove(args[1:])
	case "run":
		return c.plansRun(args[1:])
	}
	return usageError("the actions are add, list, remove and run")
}

// plansRun runs a registered plan now, with the approvals it was registered
// with.
func (c *cli) plansRun(args []string) error {
	var stateDir, format, digest string
	var target *time.Time
	attached := false
	pos, err := c.parse("plans run", args, 1, func(fs *flag.FlagSet) {
		stateFlag(fs, &stateDir)
		formatFlag(fs, &format)
		targetFlag(fs, &target)
		fs.StringVar(&digest, "expect-sha256", "", "refuse the plan if its `digest` is another one")
		fs.BoolVar(&attached, "attached", false, "stop the run and clean up when standard input ends")
	})
	if err != nil {
		return err
	}
	if err := checkFormat(format); err != nil {
		return err
	}
	e, err := c.openEngine(stateDir)
	if err != nil {
		return err
	}
	defer e.Store.Close()
	dir, err := stateDirOr(stateDir)
	if err != nil {
		return err
	}
	p, host, err := (service.Plans{Store: e.Store}).Ready(pos[0], c.loader(e, dir))
	if err != nil {
		return err
	}
	if digest != "" && digest != p.Digest {
		return spec.NewError(spec.CodePolicyDenied, "the registered plan is not the expected one")
	}
	if err := p.Aim(target); err != nil {
		return err
	}
	c.warn(p)
	ctx, stop := interruptible()
	defer stop()
	if attached {
		go func() { io.Copy(io.Discard, os.Stdin); stop() }()
	}
	return c.execute(ctx, e, p, host, format)
}

// loader reads the file of a registered plan again.
func (c *cli) loader(e *engine.Engine, dir string) func(file string) (*planner.Plan, error) {
	return func(file string) (*planner.Plan, error) {
		r, err := readPlan(file, filepath.Base(file))
		if err != nil {
			return nil, err
		}
		// A plugin may have been installed again since the service started.
		reg, err := c.registry(dir, e.Store.WorkspaceDir())
		if err != nil {
			return nil, err
		}
		p, err := planner.Build(r, reg)
		if err != nil {
			return nil, err
		}
		return p, c.plugins(dir).Verify(p.Adapters)
	}
}

func (c *cli) plansAdd(args []string) error {
	var file, stateDir string
	var s service.Schedule
	var a approvals
	if _, err := c.parse("plans add", args, 0, func(fs *flag.FlagSet) {
		fileFlag(fs, &file)
		stateFlag(fs, &stateDir)
		a.flags(fs)
		fs.StringVar(&s.Cron, "schedule", "", "run at these times while the daemon runs: `\"MINUTE HOUR DAY MONTH WEEKDAY\"`")
		fs.StringVar(&s.Timezone, "timezone", "UTC", "`zone` of the schedule, for example Europe/Berlin")
	}); err != nil {
		return err
	}
	file, err := filepath.Abs(file)
	if err != nil {
		return usageError("the plan file cannot be resolved")
	}
	p, err := c.loadPlan(file, stateDir)
	if err != nil {
		return err
	}
	host, err := a.host(file)
	if err != nil {
		return err
	}
	store, _, err := openStore(stateDir)
	if err != nil {
		return err
	}
	defer store.Close()
	var schedule *service.Schedule
	if s.Cron != "" {
		s.Enabled = true
		schedule = &s
	}
	if err := (service.Plans{Store: store}).Register(p, file, host.Approvals, schedule, time.Now()); err != nil {
		return err
	}
	c.warn(p)
	fmt.Fprintf(c.stdout, "Registered %s with these approvals. If the plan or a plugin it uses changes, register it again.\n", p.Recovery.Metadata.Name)
	return nil
}

func (c *cli) plansList(args []string) error {
	var stateDir, format string
	if _, err := c.parse("plans list", args, 0, func(fs *flag.FlagSet) { stateFlag(fs, &stateDir); formatFlag(fs, &format) }); err != nil {
		return err
	}
	if err := checkFormat(format); err != nil {
		return err
	}
	store, _, err := openStore(stateDir)
	if err != nil {
		return err
	}
	defer store.Close()
	plans, err := (service.Plans{Store: store}).List()
	if err != nil {
		return err
	}
	if format == "json" {
		return writeJSON(c.stdout, plans)
	}
	t := tabwriter.NewWriter(c.stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(t, "PLAN\tSCHEDULE\tFILE")
	for _, p := range plans {
		when := "none"
		if p.Schedule != nil {
			when = p.Schedule.Cron + " " + p.Schedule.Timezone
			if !p.Schedule.Enabled {
				when += " (off)"
			}
		}
		fmt.Fprintf(t, "%s\t%s\t%s\n", p.ID, when, p.File)
	}
	return t.Flush()
}

func (c *cli) plansRemove(args []string) error {
	var stateDir string
	pos, err := c.parse("plans remove", args, 1, func(fs *flag.FlagSet) { stateFlag(fs, &stateDir) })
	if err != nil {
		return err
	}
	store, _, err := openStore(stateDir)
	if err != nil {
		return err
	}
	defer store.Close()
	if err := (service.Plans{Store: store}).Remove(pos[0]); err != nil {
		return err
	}
	fmt.Fprintf(c.stdout, "Removed %s. Its plan file and earlier reports are kept.\n", pos[0])
	return nil
}

func (c *cli) serve(args []string) error  { return c.service("serve", "127.0.0.1:7331", args) }
func (c *cli) daemon(args []string) error { return c.service("daemon", "", args) }

func (c *cli) service(name, listen string, args []string) error {
	var stateDir, notify, secretFile string
	metrics, always := false, false
	if _, err := c.parse(name, args, 0, func(fs *flag.FlagSet) {
		stateFlag(fs, &stateDir)
		fs.StringVar(&listen, "listen", listen, "`address` of this machine for the dashboard and API (daemon: off unless given)")
		fs.BoolVar(&metrics, "metrics", false, "also serve /metrics; it needs the access token as well")
		fs.StringVar(&notify, "notify", "", "post the result of runs that did not pass to this `URL`")
		fs.StringVar(&secretFile, "notify-secret", "", "sign notifications with the content of this `file`")
		fs.BoolVar(&always, "notify-always", false, "also notify about runs that passed")
	}); err != nil {
		return err
	}
	if metrics && listen == "" {
		return usageError("--metrics needs --listen")
	}
	if notify == "" && (secretFile != "" || always) {
		return usageError("--notify-secret and --notify-always need --notify")
	}
	log := c.log()
	var notifier *service.Notifier
	if notify != "" {
		var secret []byte
		if secretFile != "" {
			b, err := os.ReadFile(secretFile)
			if err != nil || len(strings.TrimSpace(string(b))) == 0 {
				return usageError("the file of --notify-secret cannot be read or is empty")
			}
			secret = []byte(strings.TrimSpace(string(b)))
		}
		var err error
		if notifier, err = service.NewNotifier(notify, always, secret, log); err != nil {
			return err
		}
	}
	e, err := c.openEngine(stateDir)
	if err != nil {
		return err
	}
	defer e.Store.Close()
	dir, err := stateDirOr(stateDir)
	if err != nil {
		return err
	}
	only, err := e.Store.Exclusive("service")
	if errors.Is(err, journal.ErrActive) {
		return spec.NewError(spec.CodePolicyDenied, "serve or daemon is already running for this state folder")
	}
	if err != nil {
		return err
	}
	defer only.Close()
	if err := service.Forget(e.Store); err != nil {
		return err
	}

	s := &service.Service{Engine: e, Plans: service.Plans{Store: e.Store}, Notify: notifier, Now: time.Now, Log: log,
		Load: c.loader(e, dir)}
	ctx, stop := interruptible()
	defer stop()
	defer s.Close()
	done := make(chan error, 2)
	running := 0
	if listen != "" {
		if _, err := service.Token(e.Store); err != nil {
			return err
		}
		l, err := service.Listen(listen)
		if err != nil {
			return err
		}
		server := &service.Server{Service: s, Version: version, Metrics: metrics}
		running++
		go func() { defer stop(); done <- server.Serve(ctx, l) }()
		fmt.Fprintf(c.stderr, "Dashboard: http://%s\nAccess token: in %s\n", l.Addr(), filepath.Join(dir, "service-token"))
	}
	if name == "daemon" {
		running++
		go func() { s.Schedule(ctx); done <- nil }()
		fmt.Fprintln(c.stderr, "Schedules are running. Stop with Ctrl-C.")
	}
	for range running {
		err = errors.Join(err, <-done)
	}
	return err
}

func (c *cli) cancel(args []string) error {
	var stateDir string
	pos, err := c.parse("cancel", args, 1, func(fs *flag.FlagSet) { stateFlag(fs, &stateDir) })
	if err != nil {
		return err
	}
	store, _, err := openStore(stateDir)
	if err != nil {
		return err
	}
	defer store.Close()
	if _, err := store.Load(pos[0]); err != nil {
		return err
	}
	// The stored address outlives a crash, and the token must not go to
	// whatever listens there now.
	if only, err := store.Exclusive("service"); err == nil {
		only.Close()
		return spec.NewError(spec.CodeReferenceInvalid, "no service is running for this state folder")
	}
	address, err := service.Address(store)
	if err != nil {
		return err
	}
	token, err := service.Token(store)
	if err != nil {
		return err
	}
	req, err := http.NewRequest(http.MethodPost, "http://"+address+"/api/v1alpha1/runs/"+pos[0]+"/cancel", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{}}
	res, err := client.Do(req)
	if err != nil {
		return spec.NewError(spec.CodeCapabilityUnavailable, "the service does not answer")
	}
	defer res.Body.Close()
	io.Copy(io.Discard, io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusAccepted {
		return spec.NewError(spec.CodePolicyDenied, "the service does not control this run; stop it where it was started")
	}
	fmt.Fprintln(c.stdout, "The run was asked to stop. It cleans up first.")
	return nil
}

func (c *cli) prune(args []string) error {
	var stateDir string
	days, dryRun := 0, false
	if _, err := c.parse("prune", args, 0, func(fs *flag.FlagSet) {
		stateFlag(fs, &stateDir)
		fs.IntVar(&days, "older-than-days", 0, "delete records of runs that started more than this many `days` ago")
		fs.BoolVar(&dryRun, "dry-run", false, "only show what would be deleted")
	}); err != nil {
		return err
	}
	if days < 1 {
		return usageError("--older-than-days must be at least 1")
	}
	e, err := c.openEngine(stateDir)
	if err != nil {
		return err
	}
	defer e.Store.Close()
	before := time.Now().AddDate(0, 0, -days)
	ids, err := history.Prune(e.Store, before, dryRun)
	more, rerr := rehearsal.Prune(e.Store, before, dryRun)
	err = errors.Join(err, rerr)
	for _, id := range append(ids, more...) {
		fmt.Fprintln(c.stdout, id)
	}
	if err != nil {
		return err
	}
	verb := "Deleted"
	if dryRun {
		verb = "Would delete"
	}
	fmt.Fprintf(c.stdout, "%s the records of %d run(s) and %d rehearsal(s). Runs with leftovers are always kept.\n", verb, len(ids), len(more))
	return nil
}
