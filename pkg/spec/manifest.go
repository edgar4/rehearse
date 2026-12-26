// SPDX-License-Identifier: Apache-2.0

package spec

import "encoding/json"

// Manifest describes an adapter that is installed as a separate executable.
type Manifest struct {
	ManifestVersion      string              `json:"manifestVersion"`
	Name                 string              `json:"name"`
	Kind                 string              `json:"kind"`
	Version              string              `json:"version"`
	ProtocolVersions     []string            `json:"protocolVersions"`
	Executable           string              `json:"executable"`
	ExecutableSHA256     string              `json:"executableSha256"`
	Platforms            []string            `json:"platforms"`
	Capabilities         []string            `json:"capabilities"`
	RequiresCapabilities []string            `json:"requiresCapabilities"`
	Idempotent           bool                `json:"idempotent"`
	Category             string              `json:"category,omitempty"`
	ConfigSchema         json.RawMessage     `json:"configSchema"`
	Permissions          ManifestPermissions `json:"permissions"`
}

type ManifestPermissions struct {
	ReadWorkspace   bool `json:"readWorkspace"`
	WriteWorkspace  bool `json:"writeWorkspace"`
	SourceRead      bool `json:"sourceRead"`
	Network         bool `json:"network"`
	ExecutionScoped bool `json:"executionScoped"`
}
