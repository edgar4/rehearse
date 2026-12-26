// SPDX-License-Identifier: Apache-2.0

// Package adapters contains the adapters that ship with Rehearse.
package adapters

import (
	"encoding/json"

	"github.com/edgar4/rehearse/pkg/sdk"
)

const version = "0.1.0"

// Builtin returns every built-in adapter. Workspaces are created in
// workspaceDir, which may be empty if nothing will be run.
func Builtin(workspaceDir string) []sdk.Adapter {
	return []sdk.Adapter{Filesystem{}, DataLocal{Dir: workspaceDir}, ArchiveExtract{}, FileExists{}, FileSHA256{}}
}

type Filesystem struct{}

func (Filesystem) Describe() sdk.Descriptor {
	return sdk.Descriptor{
		Name: "filesystem", Kind: sdk.KindSource, Version: version,
		HostPaths: []string{"path", "metadata"}, PointTimeKey: "metadata",
		ConfigSchema: json.RawMessage(`{
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"path": {"type": "string", "minLength": 1},
				"metadata": {"type": "string", "minLength": 1}
			},
			"required": ["path"]
		}`),
	}
}

// DataLocal is a private folder on this machine. It can hold data but has no
// way to start a program.
type DataLocal struct{ Dir string }

func (DataLocal) Describe() sdk.Descriptor {
	return sdk.Descriptor{
		Name: "data.local", Kind: sdk.KindEnvironment, Version: version,
		Provides: []string{sdk.CapWorkspaceContainment, sdk.CapCleanupOwnership, sdk.CapLimitsBytes, sdk.CapLimitsFiles},
		ConfigSchema: json.RawMessage(`{
			"type": "object",
			"additionalProperties": false,
			"properties": {},
			"required": []
		}`),
	}
}

type ArchiveExtract struct{}

func (ArchiveExtract) Describe() sdk.Descriptor {
	return sdk.Descriptor{
		Name: "archive.extract", Kind: sdk.KindStep, Version: version, Category: sdk.CategoryData,
		Requires:   []string{sdk.CapWorkspaceContainment, sdk.CapLimitsBytes, sdk.CapLimitsFiles},
		SourceRefs: []string{"source"}, WorkspacePaths: []string{"destination"},
		ConfigSchema: json.RawMessage(`{
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"source": {"type": "string", "pattern": "^[a-z][a-z0-9-]{0,62}$"},
				"destination": {"type": "string", "minLength": 1, "maxLength": 1024},
				"format": {"const": "tar.gz"}
			},
			"required": ["source", "destination", "format"]
		}`),
	}
}

type FileExists struct{}

func (FileExists) Describe() sdk.Descriptor {
	return sdk.Descriptor{
		Name: "file.exists", Kind: sdk.KindCheck, Version: version, Category: sdk.CategoryData,
		Requires: []string{sdk.CapWorkspaceContainment}, WorkspacePaths: []string{"path"},
		ConfigSchema: json.RawMessage(`{
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"path": {"type": "string", "minLength": 1, "maxLength": 1024},
				"type": {"enum": ["regular", "directory"], "default": "regular"}
			},
			"required": ["path"]
		}`),
	}
}

type FileSHA256 struct{}

func (FileSHA256) Describe() sdk.Descriptor {
	return sdk.Descriptor{
		Name: "file.sha256", Kind: sdk.KindCheck, Version: version, Category: sdk.CategoryData,
		Requires: []string{sdk.CapWorkspaceContainment}, WorkspacePaths: []string{"path"},
		ConfigSchema: json.RawMessage(`{
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"path": {"type": "string", "minLength": 1, "maxLength": 1024},
				"expected": {"type": "string", "pattern": "^[a-f0-9]{64}$"}
			},
			"required": ["path", "expected"]
		}`),
	}
}
