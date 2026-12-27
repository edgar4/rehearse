// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/edgar4/thawtest/internal/planner"
	"github.com/edgar4/thawtest/pkg/spec"
)

// imageStore is an environment that can download images.
type imageStore interface {
	Missing(ctx context.Context, images []string) ([]string, error)
	Fetch(ctx context.Context, image string, progress io.Writer) error
}

// with adds everything that the plan still needs.
func (a approvals) with(p *planner.Plan, file string) (approvals, error) {
	host, err := a.host(file)
	if err != nil {
		return a, err
	}
	add := func(l *list, s string) {
		if !slices.Contains(*l, s) {
			*l = append(slices.Clip(*l), s)
		}
	}
	paths, endpoints, credentials := p.Uses()
	for _, path := range paths {
		if host.Check(path) == nil {
			continue
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(filepath.Dir(file), path)
		}
		dir, err := filepath.Abs(filepath.Dir(path))
		if err != nil {
			return a, usageError("the folder of the backup cannot be resolved")
		}
		add(&a.roots, dir)
	}
	for _, url := range endpoints {
		add(&a.endpoints, url)
	}
	for _, name := range credentials {
		if host.CheckCredential(name) != nil {
			add(&a.credentials, name+"=FILE")
		}
	}
	for _, image := range p.Images {
		add(&a.images, image)
	}
	a.dedicated = a.dedicated || p.DedicatedHost
	return a, nil
}

// args are the flags that give the same approvals.
func (a approvals) args() []string {
	var out []string
	for _, x := range []struct {
		flag   string
		values list
	}{{"--allow-source-root", a.roots}, {"--allow-endpoint", a.endpoints}, {"--credential", a.credentials}, {"--trust-image", a.images}} {
		for _, v := range x.values {
			out = append(out, x.flag+" "+shellWord(v))
		}
	}
	if a.dedicated {
		out = append(out, "--dedicated-host")
	}
	if a.maxBytes > 0 {
		out = append(out, "--max-bytes "+strconv.FormatInt(a.maxBytes, 10))
	}
	return out
}

var plainWord = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./\\-]+$`)

// shellWord makes text from a plan safe to print and to paste into a shell.
func shellWord(s string) string {
	if plainWord.MatchString(s) && (runtime.GOOS == "windows" || !strings.Contains(s, `\`)) {
		return s
	}
	s = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return '?'
		}
		return r
	}, s)
	if runtime.GOOS == "windows" {
		return `"` + strings.ReplaceAll(s, `"`, "?") + `"`
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// approve asks the person at the terminal for what the flags do not approve
// yet, and downloads the images that are not on this machine.
func (c *cli) approve(p *planner.Plan, file string, a *approvals) error {
	if c.ask == nil {
		return nil
	}
	full, err := a.with(p, file)
	if err != nil {
		return err
	}
	if len(full.credentials) > len(a.credentials) {
		return spec.NewError(spec.CodePolicyDenied, "the plan needs --credential "+shellWord(full.credentials[len(a.credentials)]))
	}
	complete := len(full.args()) == len(a.args())
	var absent []string
	store, ok := p.Adapter(p.Recovery.Spec.Environment.Adapter).(imageStore)
	if ok {
		if absent, err = store.Missing(context.Background(), p.Images); err != nil && !complete {
			return err
		}
	}
	if complete && len(absent) == 0 {
		return nil
	}

	fmt.Fprintf(c.stderr, "%s needs your approval to\n\n", p.Recovery.Metadata.Name)
	for _, root := range full.roots[len(a.roots):] {
		fmt.Fprintf(c.stderr, "  read backups in  %s\n", shellWord(root))
		if target, err := filepath.EvalSymlinks(root); err == nil && target != root {
			fmt.Fprintf(c.stderr, "    a link to      %s\n", shellWord(target))
		}
	}
	for _, url := range full.endpoints[len(a.endpoints):] {
		fmt.Fprintf(c.stderr, "  read backups at  %s\n", shellWord(url))
	}
	for _, image := range p.Images {
		if slices.Contains(absent, image) {
			fmt.Fprintf(c.stderr, "  download, start  %s\n", image)
		} else if !slices.Contains(a.images, image) {
			fmt.Fprintf(c.stderr, "  start            %s\n", image)
		}
	}
	if full.dedicated && !a.dedicated {
		fmt.Fprint(c.stderr, "\nContainers share the kernel of this machine. Approve only images that you trust,\nand only on a machine that is set aside for such tests.\n")
	}
	fmt.Fprint(c.stderr, "\nApprove? [y/N] ")
	answer, _ := c.ask.ReadString('\n')
	if answer = strings.ToLower(strings.TrimSpace(answer)); answer != "y" && answer != "yes" {
		return spec.NewError(spec.CodePolicyDenied, "the plan was not approved")
	}
	ctx, stop := interruptible()
	defer stop()
	for _, image := range absent {
		if err := store.Fetch(ctx, image, c.stderr); err != nil {
			return err
		}
	}
	*a = full
	return nil
}
