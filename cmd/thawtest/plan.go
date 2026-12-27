// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/edgar4/thawtest/internal/config"
	"github.com/edgar4/thawtest/internal/planner"
	"github.com/edgar4/thawtest/pkg/spec"
)

const defaultPlanFile = "thawtest.yaml"

func fileFlag(fs *flag.FlagSet, file *string) {
	fs.StringVar(file, "f", defaultPlanFile, "plan `file`")
	fs.StringVar(file, "file", defaultPlanFile, "plan `file`")
}

func formatFlag(fs *flag.FlagSet, format *string) {
	fs.StringVar(format, "format", "text", "output format: text or json")
}

func checkFormat(format string) error {
	if format != "text" && format != "json" {
		return usageError("--format must be text or json")
	}
	return nil
}

func writeJSON(w io.Writer, v any) error {
	e := json.NewEncoder(w)
	e.SetIndent("", "  ")
	return e.Encode(v)
}

// readPlanFile mentions the file only by the given name.
func readPlanFile(file, name string) ([]byte, error) {
	f, err := os.Open(file)
	if err != nil {
		reason := "it cannot be opened"
		if errors.Is(err, fs.ErrNotExist) {
			reason = "it does not exist"
		}
		return nil, spec.NewError(spec.CodeConfigInvalid, fmt.Sprintf("cannot read the plan file %q: %s", name, reason))
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, config.MaxPlanBytes+1))
	if err != nil {
		return nil, spec.NewError(spec.CodeConfigInvalid, fmt.Sprintf("cannot read the plan file %q", name))
	}
	return data, nil
}

func readPlan(file, name string) (*spec.RecoveryPlan, error) {
	data, err := readPlanFile(file, name)
	if err != nil {
		return nil, err
	}
	return config.Decode(name, data)
}

func (c *cli) loadPlan(file, stateDir string) (*planner.Plan, error) {
	r, err := readPlan(file, file)
	if err != nil {
		return nil, err
	}
	if stateDir, err = stateDirOr(stateDir); err != nil {
		return nil, err
	}
	reg, err := c.registry(stateDir, "")
	if err != nil {
		return nil, err
	}
	return planner.Build(r, reg)
}

func (c *cli) warn(p *planner.Plan) {
	for _, w := range p.Warnings {
		fmt.Fprintln(c.stderr, "warning:", w)
	}
}

func (c *cli) validate(args []string) error {
	var file, stateDir string
	if _, err := c.parse("validate", args, 0, func(fs *flag.FlagSet) { fileFlag(fs, &file); stateFlag(fs, &stateDir) }); err != nil {
		return err
	}
	p, err := c.loadPlan(file, stateDir)
	if err != nil {
		return err
	}
	c.warn(p)
	fmt.Fprintf(c.stdout, "%s is a valid plan. Nothing was restored or checked.\n", p.Recovery.Metadata.Name)
	return nil
}

type preview struct {
	Plan          string            `json:"plan"`
	SHA256        string            `json:"sha256"`
	Scope         string            `json:"scope"`
	Sources       []previewTask     `json:"sources"`
	Environment   string            `json:"environment"`
	Steps         []previewTask     `json:"steps"`
	Checks        []previewTask     `json:"checks"`
	Order         []string          `json:"order"`
	Capabilities  []string          `json:"requiredCapabilities"`
	Limits        spec.Policies     `json:"policies"`
	Objectives    *spec.Objectives  `json:"objectives,omitempty"`
	RecoveryPoint *spec.TargetPoint `json:"recoveryPoint,omitempty"`
	Images        []string          `json:"images"`
	Pending       []string          `json:"pending"`
	Warnings      []string          `json:"warnings"`
}

type previewTask struct {
	ID        string   `json:"id"`
	Adapter   string   `json:"adapter"`
	DependsOn []string `json:"dependsOn,omitempty"`
	Required  *bool    `json:"required,omitempty"`
}

func (c *cli) plan(args []string) error {
	var file, format, stateDir string
	if _, err := c.parse("plan", args, 0, func(fs *flag.FlagSet) { fileFlag(fs, &file); formatFlag(fs, &format); stateFlag(fs, &stateDir) }); err != nil {
		return err
	}
	if err := checkFormat(format); err != nil {
		return err
	}
	p, err := c.loadPlan(file, stateDir)
	if err != nil {
		return err
	}
	s := p.Recovery.Spec
	v := preview{
		Plan: p.Recovery.Metadata.Name, SHA256: p.Digest, Scope: s.Scope, Environment: s.Environment.Adapter,
		Capabilities: p.Capabilities, Limits: s.Policies, Objectives: s.Objectives, RecoveryPoint: s.RecoveryPoint,
		Pending:  []string{"approval to read each source folder", "backup availability and checksum", "workspace creation"},
		Warnings: append([]string{}, p.Warnings...),
		Images:   append([]string{}, p.Images...),
	}
	if p.DedicatedHost {
		v.Pending = append(v.Pending, "confirmation that this machine is set aside for recovery tests", "trust in each image", "proof that containers are isolated")
	}
	for _, x := range s.Sources {
		v.Sources = append(v.Sources, previewTask{ID: x.ID, Adapter: x.Adapter})
	}
	for _, x := range p.Tasks {
		v.Order = append(v.Order, x.ID)
		if !x.Check {
			v.Steps = append(v.Steps, previewTask{ID: x.ID, Adapter: x.Adapter, DependsOn: x.DependsOn})
		}
	}
	for _, x := range s.Checks {
		v.Checks = append(v.Checks, previewTask{ID: x.ID, Adapter: x.Adapter, DependsOn: x.DependsOn, Required: x.Required})
	}
	if format == "json" {
		return writeJSON(c.stdout, v)
	}
	c.warn(p)
	fmt.Fprintf(c.stdout, "Plan %s (%s scope)\nsha256 %s\n\n", v.Plan, v.Scope, v.SHA256)
	if x := s.RecoveryPoint; x != nil && x.Time != "" {
		fmt.Fprintf(c.stdout, "point    %s\n", x.Time)
	} else if x != nil {
		fmt.Fprintf(c.stdout, "point    %s before the start\n", x.Age.Std())
	}
	for _, x := range v.Sources {
		fmt.Fprintf(c.stdout, "fetch    %s (%s)\n", x.ID, x.Adapter)
	}
	fmt.Fprintf(c.stdout, "prepare  %s\n", v.Environment)
	for _, x := range p.Tasks {
		what, optional := "restore", ""
		if x.Check {
			what = "check  "
		}
		if !x.Required {
			optional = ", optional"
		}
		fmt.Fprintf(c.stdout, "%s  %s (%s%s)\n", what, x.ID, x.Adapter, optional)
	}
	fmt.Fprintf(c.stdout, "limits   %s, %d bytes, %d files\n", s.Policies.MaxDuration.Std(), s.Policies.MaxBytes, s.Policies.MaxFiles)
	needs, err := approvals{}.with(p, file)
	if err != nil {
		return err
	}
	for _, flag := range needs.args() {
		fmt.Fprintf(c.stdout, "needs    %s\n", flag)
	}
	fmt.Fprint(c.stdout, "clean up always\n\nNothing was read, restored or checked.\n")
	return nil
}
