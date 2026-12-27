// SPDX-License-Identifier: Apache-2.0

package adapters

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/edgar4/thawtest/internal/config"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

var workload = []string{sdk.CapExecutionScoped, sdk.CapNetworkEgressDeny, sdk.CapLimitsCPU, sdk.CapLimitsMemory}

const (
	servicePattern = `"type": "string", "pattern": "^[a-z][a-z0-9-]{0,62}$"`
	portPattern    = `"type": "integer", "minimum": 1, "maximum": 65535`
	pathPattern    = `"type": "string", "pattern": "^/[!-~]*$", "maxLength": 2048`

	maxHTTPResponse = 1 << 20
	maxSQLResult    = 64 << 10

	// reader is a database role that may look at everything and change nothing.
	reader = "thawtest_reader"
)

func runtimeOf(w sdk.Workspace) (sdk.Runtime, error) {
	r, ok := w.(sdk.Runtime)
	if !ok {
		return nil, spec.NewError(spec.CodeCapabilityUnavailable, "this environment cannot run programs")
	}
	return r, nil
}

// PostgresRestore starts an empty PostgreSQL server and loads a dump into it.
type PostgresRestore struct{}

var _ sdk.Step = PostgresRestore{}

func (PostgresRestore) Describe() sdk.Descriptor {
	return sdk.Descriptor{
		Name: "postgres.restore", Kind: sdk.KindStep, Version: version, Category: sdk.CategoryData,
		Requires: workload, SourceRefs: []string{"source"}, WorkspacePaths: []string{"file"}, ImageRefs: []string{"image"},
		ConfigSchema: json.RawMessage(`{
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"image": {"type": "string", "maxLength": 400},
				"service": {` + servicePattern + `},
				"database": {"type": "string", "pattern": "^[a-z][a-z0-9_]{0,62}$"},
				"source": {"type": "string", "pattern": "^[a-z][a-z0-9-]{0,62}$", "description": "the backup is the dump itself"},
				"file": {"type": "string", "minLength": 1, "maxLength": 1024, "description": "the dump is a file in the workspace"},
				"format": {"enum": ["custom", "sql", "sql.gz"]},
				"storageBytes": {"type": "integer", "minimum": 67108864, "maximum": 1099511627776, "default": 268435456, "description": "in-memory space for the database"}
			},
			"required": ["image", "service", "database", "format"],
			"oneOf": [{"required": ["source"]}, {"required": ["file"]}]
		}`),
	}
}

func (PostgresRestore) Run(ctx context.Context, req sdk.StepRequest) error {
	var cfg struct {
		Image, Service, Database, Source, File, Format string
		StorageBytes                                   int64
	}
	if err := json.Unmarshal(req.Config, &cfg); err != nil {
		return err
	}
	rt, err := runtimeOf(req.Workspace)
	if err != nil {
		return err
	}
	open := func() (io.ReadCloser, error) { return req.Workspace.OpenArtifact(cfg.Source) }
	if cfg.File != "" {
		open = func() (io.ReadCloser, error) { return req.Workspace.Open(cfg.File) }
	}
	dump, err := open()
	if err != nil {
		return spec.NewError(spec.CodeAssertionFailed, "the dump does not exist")
	}
	defer dump.Close()

	const socket = "/var/run/postgresql"
	if err := rt.StartService(ctx, sdk.Service{
		Name: cfg.Service, Image: cfg.Image, User: "postgres",
		Env: map[string]string{
			"POSTGRES_DB": cfg.Database, "PGDATA": "/var/lib/postgresql/thawtest",
			// Only services of this run can connect, and nothing in the copy
			// is worth a password that would have to be stored in the plan.
			"POSTGRES_HOST_AUTH_METHOD": "trust",
		},
		Scratch: []sdk.Scratch{{Target: "/var/lib/postgresql", Bytes: cfg.StorageBytes}, {Target: socket, Bytes: 1 << 20}, {Target: "/tmp", Bytes: 16 << 20}},
	}); err != nil {
		return err
	}
	if err := rt.WaitPort(ctx, cfg.Service, 5432); err != nil {
		return err
	}

	var input io.Reader = sdk.ContextReader(ctx, dump)
	if cfg.Format == "sql.gz" {
		if input, err = gzip.NewReader(input); err != nil {
			return spec.NewError(spec.CodeIntegrityMismatch, "the dump is not a gzip file")
		}
	}
	source := &sourceReader{r: input}
	psql := []string{"psql", "--username", "postgres", "--dbname", cfg.Database, "--no-psqlrc", "--quiet", "--set", "ON_ERROR_STOP=1"}
	load := append(psql, "--single-transaction", "--output", "/dev/null")
	if cfg.Format == "custom" {
		load = []string{"pg_restore", "--username", "postgres", "--dbname", cfg.Database, "--exit-on-error", "--single-transaction", "--no-owner", "--no-privileges"}
	}
	res, err := rt.Exec(ctx, sdk.ExecRequest{Service: cfg.Service, Command: load, Stdin: source, MaxOutput: maxSQLResult})
	if err != nil {
		return err
	}
	if source.err != nil {
		return spec.NewError(spec.CodeIntegrityMismatch, "the dump cannot be read completely")
	}
	if res.ExitCode != 0 {
		return spec.NewError(spec.CodeIntegrityMismatch, "PostgreSQL could not restore the dump")
	}
	res, err = rt.Exec(ctx, sdk.ExecRequest{Service: cfg.Service, MaxOutput: maxSQLResult,
		Command: append(psql, "--command", "CREATE ROLE "+reader+" LOGIN; GRANT pg_read_all_data TO "+reader)})
	if err == nil && res.ExitCode != 0 {
		err = spec.NewError(spec.CodeAdapterError, "the read-only role for checks could not be created")
	}
	return err
}

// ContainerStart starts one application image.
type ContainerStart struct{}

var _ sdk.Step = ContainerStart{}

func (ContainerStart) Describe() sdk.Descriptor {
	return sdk.Descriptor{
		Name: "container.start", Kind: sdk.KindStep, Version: version, Category: sdk.CategoryInfrastructure,
		Requires: workload, WorkspacePaths: []string{"files"}, ImageRefs: []string{"image"},
		ConfigSchema: json.RawMessage(`{
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"image": {"type": "string", "maxLength": 400},
				"service": {` + servicePattern + `},
				"port": {` + portPattern + `, "description": "the step waits until this port accepts connections"},
				"command": {"type": "array", "items": {"type": "string", "maxLength": 4096}, "maxItems": 64, "default": []},
				"env": {"type": "object", "additionalProperties": {"type": "string", "maxLength": 4096}, "maxProperties": 64, "propertyNames": {"pattern": "^[A-Za-z_][A-Za-z0-9_]*$"}, "default": {}},
				"files": {"type": "string", "minLength": 1, "maxLength": 1024, "description": "restored files that the application may read"},
				"filesTarget": {"type": "string", "pattern": "^(/[A-Za-z0-9._-]+)+$", "maxLength": 256},
				"scratchBytes": {"type": "integer", "minimum": 1048576, "maximum": 1099511627776, "default": 67108864, "description": "in-memory space for /tmp"}
			},
			"required": ["image", "service", "port"],
			"dependentRequired": {"files": ["filesTarget"], "filesTarget": ["files"]}
		}`),
	}
}

func (ContainerStart) Run(ctx context.Context, req sdk.StepRequest) error {
	var cfg struct {
		Image, Service, Files, FilesTarget string
		Port                               int
		Command                            []string
		Env                                map[string]string
		ScratchBytes                       int64
	}
	if err := json.Unmarshal(req.Config, &cfg); err != nil {
		return err
	}
	rt, err := runtimeOf(req.Workspace)
	if err != nil {
		return err
	}
	s := sdk.Service{Name: cfg.Service, Image: cfg.Image, Command: cfg.Command, Env: cfg.Env,
		Scratch: []sdk.Scratch{{Target: "/tmp", Bytes: cfg.ScratchBytes}}}
	if cfg.Files != "" {
		if path.Clean(cfg.FilesTarget) != cfg.FilesTarget {
			return spec.NewError(spec.CodeUnsafePath, "filesTarget is not a plain path")
		}
		if _, err := req.Workspace.Stat(cfg.Files); err != nil {
			if spec.CodeOf(err) != "" {
				return err
			}
			return spec.NewError(spec.CodeAssertionFailed, "the files for the service were not restored")
		}
		s.Files = []sdk.ServiceFiles{{Path: cfg.Files, Target: cfg.FilesTarget}}
	}
	if err := rt.StartService(ctx, s); err != nil {
		return err
	}
	return rt.WaitPort(ctx, cfg.Service, cfg.Port)
}

type httpConfig struct {
	Service, Path, Pointer string
	Port, ExpectedStatus   int
	Expected               json.RawMessage
}

// get sends one request inside the recovery network. Redirects are not
// followed: a redirect is just another status.
func get(ctx context.Context, w sdk.Workspace, raw json.RawMessage) (cfg httpConfig, body []byte, err error) {
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, nil, err
	}
	rt, err := runtimeOf(w)
	if err != nil {
		return cfg, nil, err
	}
	request := "GET " + cfg.Path + " HTTP/1.1\r\nHost: " + cfg.Service + ":" + strconv.Itoa(cfg.Port) +
		"\r\nUser-Agent: thawtest\r\nAccept: */*\r\nConnection: close\r\n\r\n"
	answer, err := rt.Exchange(ctx, cfg.Service, cfg.Port, []byte(request), maxHTTPResponse)
	if err != nil {
		return cfg, nil, err
	}
	res, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(answer)), nil)
	if err == nil {
		defer res.Body.Close()
		body, err = io.ReadAll(io.LimitReader(res.Body, maxHTTPResponse))
	}
	if err != nil {
		return cfg, nil, spec.NewError(spec.CodeAssertionFailed, "the service did not answer with valid HTTP")
	}
	if res.StatusCode != cfg.ExpectedStatus {
		return cfg, nil, spec.NewError(spec.CodeAssertionFailed, fmt.Sprintf("the service answered with status %d instead of %d", res.StatusCode, cfg.ExpectedStatus))
	}
	return cfg, body, nil
}

const httpProperties = `
	"service": {` + servicePattern + `},
	"port": {` + portPattern + `},
	"path": {` + pathPattern + `, "default": "/"},
	"expectedStatus": {"type": "integer", "minimum": 100, "maximum": 599, "default": 200}`

// HTTPStatus only shows that something answers.
type HTTPStatus struct{}

var _ sdk.Check = HTTPStatus{}

func (HTTPStatus) Describe() sdk.Descriptor {
	return sdk.Descriptor{
		Name: "http.status", Kind: sdk.KindCheck, Version: version, Category: sdk.CategoryInfrastructure, Requires: workload,
		ConfigSchema: json.RawMessage(`{"type": "object", "additionalProperties": false, "properties": {` + httpProperties + `}, "required": ["service", "port"]}`),
	}
}

func (HTTPStatus) Verify(ctx context.Context, req sdk.CheckRequest) error {
	_, _, err := get(ctx, req.Workspace, req.Config)
	return err
}

// HTTPJSON compares one value in a JSON answer of the application.
type HTTPJSON struct{}

var _ sdk.Check = HTTPJSON{}

func (HTTPJSON) Describe() sdk.Descriptor {
	return sdk.Descriptor{
		Name: "http.json", Kind: sdk.KindCheck, Version: version, Category: sdk.CategoryApplication, Requires: workload,
		ConfigSchema: json.RawMessage(`{"type": "object", "additionalProperties": false, "properties": {` + httpProperties + `,
			"pointer": {"type": "string", "pattern": "^(/([^~/]|~[01])*)*$", "maxLength": 1024, "description": "JSON pointer to the value; empty means the whole answer"},
			"expected": {"type": ["string", "number", "boolean", "null"]}
		}, "required": ["service", "port", "pointer", "expected"]}`),
	}
}

func (HTTPJSON) Verify(ctx context.Context, req sdk.CheckRequest) error {
	cfg, body, err := get(ctx, req.Workspace, req.Config)
	if err != nil {
		return err
	}
	if !jsontext.Value(body).IsValid() {
		return spec.NewError(spec.CodeAssertionFailed, "the answer is not JSON")
	}
	got, ok := lookup(body, cfg.Pointer)
	if !ok {
		return spec.NewError(spec.CodeAssertionFailed, "the answer has no value at this pointer")
	}
	a, errA := config.Canonical(got)
	b, errB := config.Canonical(cfg.Expected)
	if err := errors.Join(errA, errB); err != nil {
		return spec.NewError(spec.CodeAssertionFailed, "the value cannot be compared")
	}
	if !bytes.Equal(a, b) {
		return spec.NewError(spec.CodeAssertionFailed, "the value differs from the expected one")
	}
	return nil
}

func lookup(v json.RawMessage, pointer string) (json.RawMessage, bool) {
	if pointer == "" {
		return v, true
	}
	for token := range strings.SplitSeq(pointer[1:], "/") {
		token = strings.NewReplacer("~1", "/", "~0", "~").Replace(token)
		var object map[string]json.RawMessage
		var array []json.RawMessage
		if json.Unmarshal(v, &object) == nil && object != nil {
			next, ok := object[token]
			if !ok {
				return nil, false
			}
			v = next
			continue
		}
		i, err := strconv.Atoi(token)
		if json.Unmarshal(v, &array) != nil || err != nil || i < 0 || i >= len(array) || strconv.Itoa(i) != token {
			return nil, false
		}
		v = array[i]
	}
	return v, true
}

// SQLQuery compares the single value that a query returns.
type SQLQuery struct{}

var _ sdk.Check = SQLQuery{}

func (SQLQuery) Describe() sdk.Descriptor {
	return sdk.Descriptor{
		Name: "sql.query", Kind: sdk.KindCheck, Version: version, Category: sdk.CategoryData, Requires: workload,
		ConfigSchema: json.RawMessage(`{
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"service": {` + servicePattern + `},
				"database": {"type": "string", "pattern": "^[a-z][a-z0-9_]{0,62}$"},
				"query": {"type": "string", "minLength": 1, "maxLength": 16384, "pattern": "^[^;]+;?\\s*$", "description": "one query; a semicolon may only end it"},
				"expected": {"type": "string", "maxLength": 4096, "description": "the value as text"}
			},
			"required": ["service", "database", "query", "expected"]
		}`),
	}
}

func (SQLQuery) Verify(ctx context.Context, req sdk.CheckRequest) error {
	var cfg struct{ Service, Database, Query, Expected string }
	if err := json.Unmarshal(req.Config, &cfg); err != nil {
		return err
	}
	rt, err := runtimeOf(req.Workspace)
	if err != nil {
		return err
	}
	options := "-c default_transaction_read_only=on"
	if deadline, ok := ctx.Deadline(); ok {
		options += fmt.Sprintf(" -c statement_timeout=%d", max(1, time.Until(deadline).Milliseconds()))
	}
	res, err := rt.Exec(ctx, sdk.ExecRequest{Service: cfg.Service, MaxOutput: maxSQLResult, Env: map[string]string{"PGOPTIONS": options},
		Command: []string{"psql", "--username", reader, "--dbname", cfg.Database, "--no-psqlrc", "--quiet", "--tuples-only", "--no-align", "--set", "ON_ERROR_STOP=1",
			// COPY accepts exactly one query and nothing that changes data. The
			// config schema refuses a semicolon that could start a second one.
			"--command", "COPY (" + strings.TrimRight(strings.TrimSpace(cfg.Query), "; \n\t") + "\n) TO STDOUT"}})
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return spec.NewError(spec.CodeAssertionFailed, "the query failed")
	}
	if strings.TrimSuffix(string(res.Stdout), "\n") != cfg.Expected {
		return spec.NewError(spec.CodeAssertionFailed, "the result differs from the expected value")
	}
	return nil
}
