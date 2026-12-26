// SPDX-License-Identifier: Apache-2.0

// Package builtin lists the adapters that ship with Rehearse.
package builtin

import (
	"github.com/edgar4/rehearse/internal/adapters"
	"github.com/edgar4/rehearse/internal/docker"
	"github.com/edgar4/rehearse/pkg/sdk"
)

// All returns every built-in adapter. Workspaces are created in workspaceDir,
// which may be empty if nothing will be run.
func All(workspaceDir string) []sdk.Adapter {
	local := adapters.DataLocal{Dir: workspaceDir}
	return []sdk.Adapter{
		adapters.Filesystem{}, adapters.S3{}, local, docker.Environment{DataLocal: local},
		adapters.ArchiveExtract{}, adapters.PostgresRestore{}, adapters.ContainerStart{},
		adapters.FileExists{}, adapters.FileSHA256{}, adapters.HTTPStatus{}, adapters.HTTPJSON{}, adapters.SQLQuery{},
	}
}
