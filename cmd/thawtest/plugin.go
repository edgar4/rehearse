// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/edgar4/thawtest/internal/builtin"
	"github.com/edgar4/thawtest/internal/config"
	"github.com/edgar4/thawtest/internal/journal"
	"github.com/edgar4/thawtest/internal/plugin"
	"github.com/edgar4/thawtest/internal/registry"
	"github.com/edgar4/thawtest/internal/scaffold"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

func (c *cli) log() *slog.Logger { return slog.New(slog.NewTextHandler(c.stderr, nil)) }

func (c *cli) plugins(stateDir string) *plugin.Store {
	return &plugin.Store{Dir: filepath.Join(stateDir, "plugins"), EngineVersion: version, Log: c.log()}
}

// registry lists the adapters without creating or starting anything.
func (c *cli) registry(stateDir, workspaceDir string) (*registry.Registry, error) {
	r, problems, err := c.plugins(stateDir).Registry(builtin.All(workspaceDir))
	for _, p := range problems {
		fmt.Fprintln(c.stderr, "warning:", p)
	}
	return r, err
}

func (c *cli) plugin(args []string) error {
	if len(args) == 0 {
		return usageError("choose an action")
	}
	switch args[0] {
	case "new":
		return c.pluginNew(args[1:])
	case "seal":
		return c.pluginSeal(args[1:])
	case "install":
		return c.pluginInstall(args[1:])
	case "remove":
		return c.pluginRemove(args[1:])
	case "test":
		return c.pluginTest(args[1:])
	}
	return usageError("the actions are new, seal, test, install and remove")
}

func (c *cli) pluginNew(args []string) error {
	var kind, language, dir string
	pos, err := c.parse("plugin new", args, 1, func(fs *flag.FlagSet) {
		fs.StringVar(&kind, "kind", "", "what to write: "+strings.Join(scaffold.Kinds, ", "))
		fs.StringVar(&language, "language", "", strings.Join(scaffold.Languages, " or "))
		fs.StringVar(&dir, "dir", "", "new `folder` (default: the last part of the name)")
	})
	if err != nil {
		return err
	}
	if kind == "" || language == "" {
		return usageError("--kind and --language are needed")
	}
	if dir == "" {
		dir = pos[0][strings.LastIndex(pos[0], ".")+1:]
	}
	next, err := scaffold.New(dir, pos[0], kind, language, version)
	if err != nil {
		return err
	}
	fmt.Fprintf(c.stdout, "Created %s. Next:\n\n  cd %s\n  %s\n", dir, dir, strings.Join(next, "\n  "))
	return nil
}

func (c *cli) pluginSeal(args []string) error {
	pos, err := c.parse("plugin seal", args, 1, nil)
	if err != nil {
		return err
	}
	if err := plugin.Seal(pos[0]); err != nil {
		return err
	}
	fmt.Fprintln(c.stdout, "The manifest now names this exact program. Repeat this after every build.")
	return nil
}

func describeManifest(m *spec.Manifest) string {
	var may []string
	for _, p := range []struct {
		on   bool
		what string
	}{
		{m.Permissions.SourceRead, "read the backups that a plan names"},
		{m.Permissions.ReadWorkspace, "read restored files"},
		{m.Permissions.WriteWorkspace, "add files to the workspace"},
		{m.Permissions.Network, "use the network"},
		{m.Permissions.ExecutionScoped, "start approved images in the recovery environment"},
	} {
		if p.on {
			may = append(may, p.what)
		}
	}
	return fmt.Sprintf("Plugin    %s %s (%s)\nProgram   sha256 %s\nDeclares  %s\n\nA plugin is not confined: it runs with all rights of your user, whatever it declares.\n",
		m.Name, m.Version, m.Kind, m.ExecutableSHA256, strings.Join(append(may, "nothing else"), "; "))
}

func (c *cli) pluginInstall(args []string) error {
	var stateDir string
	approve := false
	pos, err := c.parse("plugin install", args, 1, func(fs *flag.FlagSet) {
		stateFlag(fs, &stateDir)
		fs.BoolVar(&approve, "approve", false, "trust this program and install it")
	})
	if err != nil {
		return err
	}
	m, _, err := plugin.ReadManifest(pos[0])
	if err != nil {
		return err
	}
	fmt.Fprint(c.stdout, describeManifest(m))
	if !approve {
		fmt.Fprintln(c.stdout, "Nothing was installed. If you trust it, repeat the command with --approve.")
		return exitError(5)
	}
	store, dir, err := openStore(stateDir)
	if err != nil {
		return err
	}
	defer store.Close()
	reserved := func(name string) bool {
		return slices.ContainsFunc(builtin.All(""), func(a sdk.Adapter) bool { return a.Describe().Name == name })
	}
	if _, err := c.plugins(dir).Install(pos[0], reserved, time.Now()); err != nil {
		return err
	}
	fmt.Fprintln(c.stdout, "Installed.")
	return nil
}

func (c *cli) pluginRemove(args []string) error {
	var stateDir string
	pos, err := c.parse("plugin remove", args, 1, func(fs *flag.FlagSet) { stateFlag(fs, &stateDir) })
	if err != nil {
		return err
	}
	store, dir, err := openStore(stateDir)
	if err != nil {
		return err
	}
	defer store.Close()
	id, err := needs(store, pos[0])
	if err != nil {
		return err
	}
	if id != "" {
		return spec.NewError(spec.CodePolicyDenied, "the plugin is still needed by "+id+", which is active or left something behind")
	}
	if err := c.plugins(dir).Remove(pos[0]); err != nil {
		return err
	}
	fmt.Fprintln(c.stdout, "Removed.")
	return nil
}

// needs finds a run that is not finished with an adapter.
func needs(store *journal.Store, adapter string) (string, error) {
	ids, err := store.List()
	if err != nil {
		return "", err
	}
	for _, id := range ids {
		st, err := store.Load(id)
		if err != nil {
			return "", spec.NewError(spec.CodeJournalError, "the record of "+id+" is damaged, so it is unknown what it still needs")
		}
		if r := st.Resource(); r != nil && r.Adapter == adapter {
			return id, nil
		}
		if st.Report == nil && slices.ContainsFunc(st.Lock.Adapters, func(a spec.LockedAdapter) bool { return a.Name == adapter }) {
			return id, nil
		}
	}
	return "", nil
}

func (c *cli) pluginTest(args []string) error {
	var configFile, format string
	var t plugin.Trial
	var a approvals
	approve := false
	pos, err := c.parse("plugin test", args, 1, func(fs *flag.FlagSet) {
		formatFlag(fs, &format)
		fs.StringVar(&configFile, "config", "", "JSON `file` with a sample config; without it only the protocol is tested")
		fs.StringVar(&t.Workspace, "workspace", "", "`folder` with sample restored files, for steps and checks")
		fs.Var(&a.credentials, "credential", "supply a credential that the sample config names, as `NAME=FILE` (repeatable)")
		fs.StringVar(&t.Artifact, "backup", "", "sample backup `file`, for steps")
		fs.BoolVar(&approve, "approve", false, "trust this program and start it")
	})
	if err != nil {
		return err
	}
	if err := checkFormat(format); err != nil {
		return err
	}
	if !approve {
		return spec.NewError(spec.CodePolicyDenied, "the test starts the program with all rights of your user; confirm that with --approve")
	}
	t.Manifest = pos[0]
	host, err := a.host(t.Manifest)
	if err != nil {
		return err
	}
	t.Credential = host.Credential
	if configFile != "" {
		m, _, err := plugin.ReadManifest(t.Manifest)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(configFile)
		if err != nil {
			return spec.NewError(spec.CodeConfigInvalid, "the sample config cannot be read")
		}
		if t.Config, err = config.NormalizeConfig(m.ConfigSchema, json.RawMessage(b)); err != nil {
			return err
		}
	}
	cases, diagnostics, err := c.plugins("").Conform(context.Background(), t)
	if err != nil {
		return err
	}
	if diagnostics != "" {
		fmt.Fprintf(c.stderr, "The plugin wrote:\n%s\n", diagnostics)
	}
	failed := 0
	for _, o := range cases {
		if !o.Passed {
			failed++
		}
	}
	if format == "json" {
		err = writeJSON(c.stdout, cases)
	} else {
		for _, o := range cases {
			mark := "ok    "
			if !o.Passed {
				mark = "FAILED"
			}
			fmt.Fprintln(c.stdout, strings.TrimSpace(mark+" "+o.Case+"  "+o.Detail))
		}
	}
	if err == nil && failed > 0 {
		return exitError(1)
	}
	return err
}
