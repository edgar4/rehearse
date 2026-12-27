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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/edgar4/thawtest/internal/config"
	"github.com/edgar4/thawtest/internal/dump"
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
	maxSchema       = 64 << 20

	// reader is a database role that may look at everything and change nothing.
	reader = "thawtest_reader"
)

const storageSchema = `"enum": ["memory", "disk"], "description": "where the data is kept while the plan runs; memory by default. On disk, storageBytes counts against maxBytes."`

// stored gives a service one writable folder for its data.
func stored(s sdk.Service, storage string, folder sdk.Scratch) sdk.Service {
	if storage == "disk" {
		s.Disk = append(s.Disk, folder)
	} else {
		s.Scratch = append(s.Scratch, folder)
	}
	return s
}

// input is a dump that a program in a container reads. Whether this side could
// read all of it says more than the program's exit code.
type input struct {
	io.Reader
	f        io.Closer
	raw, out *sourceReader
}

func (i *input) Close() error { return i.f.Close() }

// failure also reads what the program left over, because only the end of a
// compressed file proves that it is intact.
func (i *input) failure() error {
	io.Copy(io.Discard, i.Reader)
	if i.raw.err != nil || i.out.err != nil {
		return spec.NewError(spec.CodeIntegrityMismatch, "the dump cannot be read completely")
	}
	return nil
}

// openInput opens a fetched backup, or a file in the workspace.
func openInput(ctx context.Context, w sdk.Workspace, source, file string, compressed bool) (*input, error) {
	var f io.ReadCloser
	var err error
	if file != "" {
		f, err = w.Open(file)
	} else {
		f, err = w.OpenArtifact(source)
	}
	if err != nil {
		if spec.CodeOf(err) != "" {
			return nil, err
		}
		return nil, spec.NewError(spec.CodeAssertionFailed, "the dump does not exist")
	}
	in := &input{f: f, raw: &sourceReader{r: sdk.ContextReader(ctx, f)}}
	in.out = in.raw
	if compressed {
		gz, err := gzip.NewReader(in.raw)
		if err != nil {
			f.Close()
			return nil, spec.NewError(spec.CodeIntegrityMismatch, "the dump is not a gzip file")
		}
		in.out = &sourceReader{r: gz}
	}
	in.Reader = in.out
	return in, nil
}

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
				"storageBytes": {"type": "integer", "minimum": 67108864, "maximum": 1099511627776, "default": 268435456, "description": "space for the database"},
				"storage": {` + storageSchema + `}
			},
			"required": ["image", "service", "database", "format"],
			"oneOf": [{"required": ["source"]}, {"required": ["file"]}]
		}`),
	}
}

func (PostgresRestore) Run(ctx context.Context, req sdk.StepRequest) error {
	var cfg struct {
		Image, Service, Database, Source, File, Format, Storage string
		StorageBytes                                            int64
	}
	if err := json.Unmarshal(req.Config, &cfg); err != nil {
		return err
	}
	rt, err := runtimeOf(req.Workspace)
	if err != nil {
		return err
	}
	in, err := openInput(ctx, req.Workspace, cfg.Source, cfg.File, cfg.Format == "sql.gz")
	if err != nil {
		return err
	}
	defer in.Close()

	const socket = "/var/run/postgresql"
	if err := rt.StartService(ctx, stored(sdk.Service{
		Name: cfg.Service, Image: cfg.Image, User: "postgres",
		Env: map[string]string{
			"POSTGRES_DB": cfg.Database, "PGDATA": "/var/lib/postgresql/thawtest",
			// Only services of this run can connect, and nothing in the copy
			// is worth a password that would have to be stored in the plan.
			"POSTGRES_HOST_AUTH_METHOD": "trust",
		},
		Scratch: []sdk.Scratch{{Target: socket, Bytes: 1 << 20}, {Target: "/tmp", Bytes: 16 << 20}},
	}, cfg.Storage, sdk.Scratch{Target: "/var/lib/postgresql", Bytes: cfg.StorageBytes})); err != nil {
		return err
	}
	if err := rt.WaitPort(ctx, cfg.Service, 5432); err != nil {
		return err
	}

	psql := []string{"psql", "--username", "postgres", "--dbname", cfg.Database, "--no-psqlrc", "--quiet", "--set", "ON_ERROR_STOP=1"}
	named, err := openInput(ctx, req.Workspace, cfg.Source, cfg.File, cfg.Format == "sql.gz")
	if err != nil {
		return err
	}
	defer named.Close()
	extensions, err := createRoles(ctx, rt, psql, cfg.Service, named, cfg.Format == "custom")
	if err != nil {
		return err
	}
	if extensions {
		// Some images fill the new database with their extensions, which a dump
		// that brings its own does not expect.
		res, err := rt.Exec(ctx, sdk.ExecRequest{Service: cfg.Service, MaxOutput: maxSQLResult,
			Command: []string{"sh", "-c", `dropdb --username postgres "$1" && createdb --username postgres --template template0 "$1"`, "-", cfg.Database}})
		if err != nil {
			return err
		}
		if res.ExitCode != 0 {
			return spec.NewError(spec.CodeAdapterError, "PostgreSQL could not create an empty database")
		}
	}
	load := append(psql, "--single-transaction", "--output", "/dev/null")
	if cfg.Format == "custom" {
		load = []string{"pg_restore", "--username", "postgres", "--dbname", cfg.Database, "--exit-on-error", "--single-transaction", "--no-owner", "--no-privileges"}
	}
	res, err := rt.Exec(ctx, sdk.ExecRequest{Service: cfg.Service, Command: load, Stdin: in, MaxOutput: maxSQLResult})
	if err = errors.Join(err, in.failure()); err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return spec.NewError(spec.CodeIntegrityMismatch, "PostgreSQL could not restore the dump")
	}
	res, err = rt.Exec(ctx, sdk.ExecRequest{Service: cfg.Service, MaxOutput: maxSQLResult,
		Command: append(psql, "--command", "CREATE ROLE "+reader+" LOGIN BYPASSRLS; GRANT pg_read_all_data TO "+reader)})
	if err == nil && res.ExitCode != 0 {
		err = spec.NewError(spec.CodeAdapterError, "the read-only role for checks could not be created")
	}
	return err
}

// createRoles adds what an empty server lacks: the owners and grantees that the
// dump names. None of them can log in. It also tells whether the dump creates
// extensions.
func createRoles(ctx context.Context, rt sdk.Runtime, psql []string, service string, in io.Reader, custom bool) (extensions bool, err error) {
	if custom {
		// Only access policies still name roles. If this fails, so does the restore.
		res, err := rt.Exec(ctx, sdk.ExecRequest{Service: service, Stdin: in, MaxOutput: maxSchema,
			Command: []string{"pg_restore", "--schema-only", "--no-owner", "--no-privileges", "--file", "-"}})
		if err != nil {
			return false, err
		}
		in = bytes.NewReader(res.Stdout)
	}
	roles, extensions := dump.Expects(in)
	if err := ctx.Err(); err != nil || len(roles) == 0 {
		return extensions, err
	}
	res, err := rt.Exec(ctx, sdk.ExecRequest{Service: service, MaxOutput: maxSQLResult,
		Command: slices.Concat(psql, []string{"--command", "CREATE ROLE " + strings.Join(roles, "; CREATE ROLE ")})})
	if err == nil && res.ExitCode != 0 {
		err = spec.NewError(spec.CodeAdapterError, "the roles that the dump names could not be created")
	}
	return extensions, err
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
				"scratchBytes": {"type": "integer", "minimum": 1048576, "maximum": 1099511627776, "default": 67108864, "description": "in-memory space for /tmp"},
				"user": {"type": "string", "pattern": "^[A-Za-z0-9_][A-Za-z0-9_:-]{0,63}$", "description": "user, and optionally group, that runs the program; the default is that of the image"},
				"aliases": {"type": "array", "items": {"type": "string", "pattern": "^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$", "maxLength": 253}, "minItems": 1, "maxItems": 16, "uniqueItems": true, "description": "further host names of the service, such as that of an external system that it stands in for"},
				"readyPath": {` + pathPattern + `, "description": "the step also waits until a GET of this path answers with a status from 200 to 299"}
			},
			"required": ["image", "service", "port"],
			"dependentRequired": {"files": ["filesTarget"], "filesTarget": ["files"]}
		}`),
	}
}

func (ContainerStart) Run(ctx context.Context, req sdk.StepRequest) error {
	var cfg struct {
		Image, Service, User, Files, FilesTarget, ReadyPath string
		Port                                                int
		Command, Aliases                                    []string
		Env                                                 map[string]string
		ScratchBytes                                        int64
	}
	if err := json.Unmarshal(req.Config, &cfg); err != nil {
		return err
	}
	rt, err := runtimeOf(req.Workspace)
	if err != nil {
		return err
	}
	s := sdk.Service{Name: cfg.Service, Image: cfg.Image, User: cfg.User, Command: cfg.Command, Env: cfg.Env, Aliases: cfg.Aliases,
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
	for {
		// This also notices that the service has stopped.
		if err := rt.WaitPort(ctx, cfg.Service, cfg.Port); err != nil || cfg.ReadyPath == "" {
			return err
		}
		status, _, err := request(ctx, rt, cfg.Service, cfg.Port, cfg.ReadyPath)
		if err == nil && status/100 == 2 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// request sends one GET inside the recovery network. Redirects are not
// followed: a redirect is just another status.
func request(ctx context.Context, rt sdk.Runtime, service string, port int, path string) (status int, body []byte, err error) {
	answer, err := rt.Exchange(ctx, service, port, []byte("GET "+path+" HTTP/1.1\r\nHost: "+service+":"+strconv.Itoa(port)+
		"\r\nUser-Agent: thawtest\r\nAccept: */*\r\nConnection: close\r\n\r\n"), maxHTTPResponse)
	if err != nil {
		return 0, nil, err
	}
	res, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(answer)), nil)
	if err == nil {
		defer res.Body.Close()
		body, err = io.ReadAll(io.LimitReader(res.Body, maxHTTPResponse))
	}
	if err != nil {
		return 0, nil, spec.NewError(spec.CodeAssertionFailed, "the service did not answer with valid HTTP")
	}
	return res.StatusCode, body, nil
}

type httpConfig struct {
	Service, Path, Pointer string
	Port, ExpectedStatus   int
	Expected               json.RawMessage
}

func get(ctx context.Context, w sdk.Workspace, raw json.RawMessage) (cfg httpConfig, body []byte, err error) {
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return cfg, nil, err
	}
	rt, err := runtimeOf(w)
	if err != nil {
		return cfg, nil, err
	}
	status, body, err := request(ctx, rt, cfg.Service, cfg.Port, cfg.Path)
	if err != nil {
		return cfg, nil, err
	}
	if status != cfg.ExpectedStatus {
		return cfg, nil, spec.NewError(spec.CodeAssertionFailed, fmt.Sprintf("the service answered with status %d instead of %d", status, cfg.ExpectedStatus))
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
	return compareRows(res, err, cfg.Expected)
}

// compareRows tells an empty value from a query that found nothing.
func compareRows(res sdk.ExecResult, err error, expected string) error {
	if err == nil && res.ExitCode == 0 && len(res.Stdout) == 0 {
		return spec.NewError(spec.CodeAssertionFailed, "the query found nothing")
	}
	return compare(res, err, expected, "the query failed")
}
