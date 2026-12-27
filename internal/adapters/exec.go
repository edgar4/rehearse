// SPDX-License-Identifier: Apache-2.0

package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

const execProperties = `
	"service": {` + servicePattern + `},
	"command": {"type": "array", "items": {"type": "string", "maxLength": 16384}, "minItems": 1, "maxItems": 64, "description": "program and arguments; no shell is involved"},
	"env": {"type": "object", "additionalProperties": {"type": "string", "maxLength": 4096}, "maxProperties": 64, "propertyNames": {"pattern": "^[A-Za-z_][A-Za-z0-9_]*$"}, "default": {}}`

// ContainerExec runs a program in a service, for example to load a dump into a
// database that has no adapter of its own.
type ContainerExec struct{}

var _ sdk.Step = ContainerExec{}

func (ContainerExec) Describe() sdk.Descriptor {
	return sdk.Descriptor{
		Name: "container.exec", Kind: sdk.KindStep, Version: version, Category: sdk.CategoryData,
		Requires: workload, SourceRefs: []string{"source"}, WorkspacePaths: []string{"file", "output"},
		ConfigSchema: json.RawMessage(`{"type": "object", "additionalProperties": false, "properties": {` + execProperties + `,
			"source": {"type": "string", "pattern": "^[a-z][a-z0-9-]{0,62}$", "description": "this backup is the standard input"},
			"file": {"type": "string", "minLength": 1, "maxLength": 1024, "description": "this file in the workspace is the standard input"},
			"gzip": {"type": "boolean", "default": false, "description": "decompress the standard input first"},
			"output": {"type": "string", "minLength": 1, "maxLength": 1024, "description": "new file in the workspace for what the program prints, at most 1 MiB"}
		}, "required": ["service", "command"], "not": {"required": ["source", "file"]}}`),
	}
}

func (ContainerExec) Run(ctx context.Context, req sdk.StepRequest) error {
	var cfg struct {
		Service, Source, File, Output string
		Command                       []string
		Env                           map[string]string
		Gzip                          bool
	}
	if err := json.Unmarshal(req.Config, &cfg); err != nil {
		return err
	}
	rt, err := runtimeOf(req.Workspace)
	if err != nil {
		return err
	}
	r := sdk.ExecRequest{Service: cfg.Service, Command: cfg.Command, Env: cfg.Env, MaxOutput: 1 << 20}
	unread := func() error { return nil }
	if cfg.Source != "" || cfg.File != "" {
		in, err := openInput(ctx, req.Workspace, cfg.Source, cfg.File, cfg.Gzip)
		if err != nil {
			return err
		}
		defer in.Close()
		r.Stdin, unread = in, in.failure
	}
	res, err := rt.Exec(ctx, r)
	if err = errors.Join(err, unread()); err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return spec.NewError(spec.CodeAdapterError, fmt.Sprintf("the program ended with the exit code %d", res.ExitCode))
	}
	if cfg.Output == "" {
		return nil
	}
	out, err := req.Workspace.Create(cfg.Output)
	if err != nil {
		return err
	}
	_, err = out.Write(res.Stdout)
	return errors.Join(err, out.Close())
}

// ContainerCheck runs a program in a service and compares what it prints.
type ContainerCheck struct{}

var _ sdk.Check = ContainerCheck{}

func (ContainerCheck) Describe() sdk.Descriptor {
	return sdk.Descriptor{
		Name: "container.check", Kind: sdk.KindCheck, Version: version, Category: sdk.CategoryApplication, Requires: workload,
		ConfigSchema: json.RawMessage(`{"type": "object", "additionalProperties": false, "properties": {` + execProperties + `,
			"expected": {"type": "string", "maxLength": 4096, "description": "what the program must print, without the last newline"}
		}, "required": ["service", "command", "expected"]}`),
	}
}

func (ContainerCheck) Verify(ctx context.Context, req sdk.CheckRequest) error {
	var cfg struct {
		Service, Expected string
		Command           []string
		Env               map[string]string
	}
	if err := json.Unmarshal(req.Config, &cfg); err != nil {
		return err
	}
	rt, err := runtimeOf(req.Workspace)
	if err != nil {
		return err
	}
	res, err := rt.Exec(ctx, sdk.ExecRequest{Service: cfg.Service, Command: cfg.Command, Env: cfg.Env, MaxOutput: maxSQLResult})
	return compare(res, err, cfg.Expected, "the program did not succeed")
}
