// SPDX-License-Identifier: Apache-2.0

package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

// mysqlClient runs the client of MySQL or of MariaDB, which have different
// names, with the arguments that follow. In binary mode, it does not take a
// part of a dump for a command to itself, such as \q.
var mysqlClient = []string{"sh", "-c", `c=$(command -v mariadb || command -v mysql) && exec "$c" "$@"`, "sh", "--no-defaults", "--protocol=socket", "--binary-mode"}

// MySQLRestore starts an empty MySQL or MariaDB server and loads a dump.
type MySQLRestore struct{}

var _ sdk.Step = MySQLRestore{}

func (MySQLRestore) Describe() sdk.Descriptor {
	return sdk.Descriptor{
		Name: "mysql.restore", Kind: sdk.KindStep, Version: version, Category: sdk.CategoryData,
		Requires: workload, SourceRefs: []string{"source"}, WorkspacePaths: []string{"file"}, ImageRefs: []string{"image"},
		ConfigSchema: json.RawMessage(`{
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"image": {"type": "string", "maxLength": 400, "description": "an official MySQL or MariaDB image, or one that behaves like it"},
				"service": {` + servicePattern + `},
				"database": {"type": "string", "pattern": "^[a-z][a-z0-9_]{0,62}$"},
				"source": {"type": "string", "pattern": "^[a-z][a-z0-9-]{0,62}$", "description": "the backup is the dump itself"},
				"file": {"type": "string", "minLength": 1, "maxLength": 1024, "description": "the dump is a file in the workspace"},
				"format": {"enum": ["sql", "sql.gz"]},
				"storageBytes": {"type": "integer", "minimum": 268435456, "maximum": 1099511627776, "default": 536870912, "description": "space for the database"},
				"storage": {` + storageSchema + `}
			},
			"required": ["image", "service", "database", "format"],
			"oneOf": [{"required": ["source"]}, {"required": ["file"]}]
		}`),
	}
}

func (MySQLRestore) Run(ctx context.Context, req sdk.StepRequest) error {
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
	dump, err := openInput(ctx, req.Workspace, cfg.Source, cfg.File, cfg.Format == "sql.gz")
	if err != nil {
		return err
	}
	defer dump.Close()
	if err := rt.StartService(ctx, stored(sdk.Service{
		Name: cfg.Service, Image: cfg.Image, User: "mysql",
		// Only services of this run can connect, and nothing in the copy is
		// worth a password that would have to be stored in the plan.
		Env:     map[string]string{"MYSQL_ALLOW_EMPTY_PASSWORD": "yes", "MYSQL_DATABASE": cfg.Database},
		Scratch: []sdk.Scratch{{Target: "/run/mysqld", Bytes: 1 << 20}, {Target: "/tmp", Bytes: 64 << 20}},
	}, cfg.Storage, sdk.Scratch{Target: "/var/lib/mysql", Bytes: cfg.StorageBytes})); err != nil {
		return err
	}
	if err := rt.WaitPort(ctx, cfg.Service, 3306); err != nil {
		return err
	}
	root := append(mysqlClient, "--user=root")
	res, err := rt.Exec(ctx, sdk.ExecRequest{Service: cfg.Service, Command: append(root, "--database="+cfg.Database), Stdin: dump, MaxOutput: maxSQLResult})
	if err = errors.Join(err, dump.failure()); err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return spec.NewError(spec.CodeIntegrityMismatch, "the database could not restore the dump")
	}
	res, err = rt.Exec(ctx, sdk.ExecRequest{Service: cfg.Service, MaxOutput: maxSQLResult,
		Command: append(root, "--execute=CREATE USER '"+reader+"'@'localhost'; GRANT SELECT, SHOW VIEW ON *.* TO '"+reader+"'@'localhost'")})
	if err == nil && res.ExitCode != 0 {
		err = spec.NewError(spec.CodeAdapterError, "the read-only user for checks could not be created")
	}
	return err
}

// MySQLQuery compares the single value that a query returns.
type MySQLQuery struct{}

var _ sdk.Check = MySQLQuery{}

func (MySQLQuery) Describe() sdk.Descriptor {
	d := SQLQuery{}.Describe()
	d.Name = "mysql.query"
	return d
}

func (MySQLQuery) Verify(ctx context.Context, req sdk.CheckRequest) error {
	var cfg struct{ Service, Database, Query, Expected string }
	if err := json.Unmarshal(req.Config, &cfg); err != nil {
		return err
	}
	rt, err := runtimeOf(req.Workspace)
	if err != nil {
		return err
	}
	res, err := rt.Exec(ctx, sdk.ExecRequest{Service: cfg.Service, MaxOutput: maxSQLResult,
		Command: append(mysqlClient, "--user="+reader, "--database="+cfg.Database, "--batch", "--skip-column-names", "--execute="+cfg.Query)})
	return compareRows(res, err, cfg.Expected)
}

// compare expects success and exactly this output, apart from a final newline.
func compare(res sdk.ExecResult, err error, expected, failure string) error {
	if err != nil {
		return err
	}
	if res.ExitCode != 0 {
		return spec.NewError(spec.CodeAssertionFailed, failure)
	}
	if strings.TrimSuffix(string(res.Stdout), "\n") != expected {
		return spec.NewError(spec.CodeAssertionFailed, "the result differs from the expected value")
	}
	return nil
}
