// SPDX-License-Identifier: Apache-2.0

// Package builtin lists the adapters that ship with Thawtest.
package builtin

import (
	"github.com/edgar4/thawtest/internal/adapters"
	"github.com/edgar4/thawtest/internal/docker"
	"github.com/edgar4/thawtest/pkg/sdk"
)

// All returns every built-in adapter. Workspaces are created in workspaceDir,
// which may be empty if nothing will be run.
func All(workspaceDir string) []sdk.Adapter {
	local := adapters.DataLocal{Dir: workspaceDir}
	return []sdk.Adapter{
		adapters.Filesystem{}, adapters.FilesystemChain{}, adapters.S3{}, adapters.S3Chain{}, local, docker.Environment{DataLocal: local},
		adapters.ArchiveExtract{}, adapters.PostgresRestore{}, adapters.PostgresRecover{}, adapters.MySQLRestore{}, adapters.ContainerExec{}, adapters.ContainerStart{},
		adapters.FileExists{}, adapters.FileSHA256{}, adapters.HTTPStatus{}, adapters.HTTPJSON{}, adapters.SQLQuery{}, adapters.MySQLQuery{}, adapters.ContainerCheck{},
	}
}
