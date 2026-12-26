// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"runtime"
	"text/tabwriter"
	"time"

	"github.com/edgar4/rehearse/internal/docker"
	"github.com/edgar4/rehearse/internal/private"
	"github.com/edgar4/rehearse/pkg/spec"
)

type diagnosis struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok, unavailable or problem
	Detail string `json:"detail"`
}

// doctor only looks: it creates nothing and contacts nothing but the local
// container engine.
func (c *cli) doctor(args []string) error {
	var stateDir, format string
	if _, err := c.parse("doctor", args, 0, func(fs *flag.FlagSet) { stateFlag(fs, &stateDir); formatFlag(fs, &format) }); err != nil {
		return err
	}
	if err := checkFormat(format); err != nil {
		return err
	}
	out := []diagnosis{{"platform", "ok", runtime.GOOS + "/" + runtime.GOARCH}, diagnoseState(stateDir)}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	d := diagnosis{"docker.isolated", "ok", ""}
	if _, engine, err := docker.Probe(ctx); err != nil {
		d.Status, d.Detail = "unavailable", "application recovery cannot run: "+reason(err)
	} else {
		d.Detail = "engine " + engine + "; isolation is proven again before every run, which also needs --dedicated-host"
	}
	out = append(out, d)

	problem := out[1].Status == "problem"
	if format == "json" {
		if err := writeJSON(c.stdout, out); err != nil {
			return err
		}
	} else {
		t := tabwriter.NewWriter(c.stdout, 0, 0, 2, ' ', 0)
		for _, d := range out {
			fmt.Fprintf(t, "%s\t%s\t%s\n", d.Name, d.Status, d.Detail)
		}
		if err := t.Flush(); err != nil {
			return err
		}
	}
	if problem {
		return exitError(3)
	}
	return nil
}

func reason(err error) string {
	if e, ok := errors.AsType[*spec.Error](err); ok {
		return e.Message
	}
	return "it did not answer in time"
}

func diagnoseState(dir string) diagnosis {
	d := diagnosis{"state folder", "problem", ""}
	if dir == "" {
		var err error
		if dir, err = defaultStateDir(); err != nil {
			d.Detail = err.Error()
			return d
		}
	}
	info, err := os.Lstat(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		d.Status, d.Detail = "ok", "it is created by the first run"
	case err != nil:
		d.Detail = "it cannot be read"
	case !info.IsDir():
		d.Detail = "it is not a folder"
	case !private.Path(dir):
		d.Detail = "other users can read it; allow only yourself (chmod 700, or its security settings on Windows)"
	default:
		d.Status, d.Detail = "ok", "it exists and is private"
	}
	return d
}
