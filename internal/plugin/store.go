// SPDX-License-Identifier: Apache-2.0

// Package plugin installs adapters that are separate programs and runs them.
//
// Such a program is trusted: it runs with the rights of the user. What is
// checked here is that it is exactly the approved file, that it follows the
// protocol, and that its results respect the rules of the workspace.
package plugin

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	plans "github.com/edgar4/thawtest/internal/config"
	"github.com/edgar4/thawtest/internal/registry"
	"github.com/edgar4/thawtest/internal/rooted"
	"github.com/edgar4/thawtest/pkg/plugin"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
	"github.com/edgar4/thawtest/schemas"
)

const (
	manifestFile = "manifest.json"
	trustFile    = "trust.json"

	manifest1 = "1"
	manifest2 = "2"

	maxManifestBytes = 1 << 20
	maxProgramBytes  = 1 << 30
)

// provided is everything that an environment outside this program may claim,
// because this program enforces it on its folder. Isolation of running
// programs could not be verified, so no plugin may claim it.
var provided = []string{sdk.CapWorkspaceContainment, sdk.CapCleanupOwnership, sdk.CapLimitsBytes, sdk.CapLimitsFiles}

// Store is the folder of installed plugins. It has no effect until the first
// installation and may be missing.
type Store struct {
	Dir           string
	EngineVersion string
	Log           *slog.Logger
}

type trust struct {
	ManifestSHA256   string    `json:"manifestSha256"`
	ExecutableSHA256 string    `json:"executableSha256"`
	ApprovedAt       time.Time `json:"approvedAt"`
}

func refuse(message string) error  { return spec.NewError(spec.CodePolicyDenied, message) }
func invalid(message string) error { return spec.NewError(spec.CodeConfigInvalid, message) }

// ReadManifest reads and checks a manifest without looking at the program.
func ReadManifest(path string) (*spec.Manifest, []byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, invalid("the manifest cannot be opened")
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxManifestBytes+1))
	if err != nil || len(b) > maxManifestBytes {
		return nil, nil, invalid("the manifest cannot be read or is too large")
	}
	m, err := parseManifest(b)
	return m, b, err
}

// Seal writes the digest of the program into its manifest.
func Seal(path string) error {
	if info, err := os.Lstat(path); err == nil && !info.Mode().IsRegular() {
		return invalid("the manifest must be a regular file, not a link")
	}
	m, raw, err := ReadManifest(path)
	if err != nil {
		return err
	}
	if sdk.CheckPath(m.Executable) != nil {
		return spec.NewError(spec.CodeUnsafePath, "the executable must be a relative path below the folder of the manifest")
	}
	f, err := openProgram(filepath.Dir(path), m)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if n, err := io.Copy(h, io.LimitReader(f, maxProgramBytes+1)); err != nil || n > maxProgramBytes {
		return invalid("the executable of the plugin cannot be read or is too large")
	}
	start, end := plans.JSONField(raw, "executableSha256")
	if start < 0 {
		return invalid("the manifest has no executableSha256")
	}
	if err := replaceFile(path, slices.Concat(raw[:start], []byte(`"`+hex.EncodeToString(h.Sum(nil))+`"`), raw[end:])); err != nil {
		return invalid("the manifest cannot be written")
	}
	return nil
}

// replaceFile leaves the old content if anything goes wrong.
func replaceFile(path string, b []byte) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".thawtest-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err := errors.Join(err, f.Sync(), f.Close(), os.Chmod(f.Name(), info.Mode().Perm())); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

func parseManifest(b []byte) (*spec.Manifest, error) {
	if !jsontext.Value(b).IsValid() {
		return nil, invalid("the manifest is not valid JSON, or repeats a key")
	}
	var version struct {
		ManifestVersion string `json:"manifestVersion"`
	}
	json.Unmarshal(b, &version)
	schema := schemas.Manifest
	switch version.ManifestVersion {
	case manifest1:
		schema = schemas.Manifest1
	case "", manifest2:
	default:
		return nil, spec.NewError(spec.CodeVersionUnsupported, "this version of plugin manifests is not supported")
	}
	if err := schemas.Validate(schema, b); err != nil {
		return nil, invalid("the manifest is not valid: " + err.Error())
	}
	var m spec.Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, invalid("the manifest is not valid")
	}
	if !slices.Contains(m.Platforms, runtime.GOOS+"/"+runtime.GOARCH) {
		return nil, spec.NewError(spec.CodeCapabilityUnavailable, "the plugin does not support this platform")
	}
	d, err := describe(&m)
	if err != nil {
		return nil, err
	}
	if d.Kind == sdk.KindEnvironment {
		for _, c := range m.Capabilities {
			if !slices.Contains(provided, c) {
				return nil, spec.NewError(spec.CodeCapabilityUnavailable, "a plugin environment cannot provide the capability "+c)
			}
		}
	}
	if err := schemas.CheckSchema(m.ConfigSchema); err != nil {
		return nil, invalid("the configSchema of the plugin is not a usable JSON Schema")
	}
	return &m, nil
}

// roleKey marks properties in a configSchema that Thawtest must understand.
const roleKey = "x-thawtest-role"

func describe(m *spec.Manifest) (sdk.Descriptor, error) {
	old := slices.Contains(m.ProtocolVersions, plugin.ProtocolVersion1)
	if m.Permissions.ExecutionScoped {
		if m.Kind != string(sdk.KindStep) && m.Kind != string(sdk.KindCheck) || old {
			return sdk.Descriptor{}, spec.NewError(spec.CodeCapabilityUnavailable, "only steps and checks with protocol version 2 alone can use the recovery environment")
		}
	} else if slices.Contains(m.RequiresCapabilities, sdk.CapExecutionScoped) {
		return sdk.Descriptor{}, spec.NewError(spec.CodeCapabilityUnavailable, "a plugin that requires "+sdk.CapExecutionScoped+" needs the permission executionScoped")
	}
	d := sdk.Descriptor{Name: m.Name, Kind: sdk.Kind(m.Kind), Version: m.Version, Category: m.Category,
		Requires: m.RequiresCapabilities, ConfigSchema: m.ConfigSchema, SHA256: m.ExecutableSHA256}
	if m.Permissions.ExecutionScoped {
		d.Requires = append(slices.Clone(d.Requires), sdk.CapExecutionScoped, sdk.CapNetworkEgressDeny, sdk.CapLimitsCPU, sdk.CapLimitsMemory)
	}
	if !slices.Contains(m.ProtocolVersions, plugin.ProtocolVersion) {
		d.Deprecated = "it speaks only plugin protocol " + plugin.ProtocolVersion1 + "; ask its author for a version with protocol " + plugin.ProtocolVersion
	}
	switch d.Kind {
	case sdk.KindEnvironment:
		d.Provides = m.Capabilities
	case sdk.KindSource, sdk.KindStep, sdk.KindCheck:
	default:
		return d, invalid("this kind of plugin is not supported")
	}
	var decl struct {
		Properties map[string]map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(m.ConfigSchema, &decl); err != nil {
		return d, invalid("the properties of the configSchema must be objects")
	}
	for name, p := range decl.Properties {
		raw, ok := p[roleKey]
		if !ok {
			continue
		}
		var role string
		if json.Unmarshal(raw, &role) != nil {
			return d, invalid(roleKey + " must be text")
		}
		switch {
		case role == "host-path" && d.Kind == sdk.KindSource && m.Permissions.SourceRead:
			d.HostPaths = append(d.HostPaths, name)
		case role == "source-id" && d.Kind == sdk.KindStep && m.Permissions.SourceRead:
			d.SourceRefs = append(d.SourceRefs, name)
		case role == "workspace-path" && (d.Kind == sdk.KindStep || d.Kind == sdk.KindCheck):
			d.WorkspacePaths = append(d.WorkspacePaths, name)
		case role == "endpoint" && d.Kind == sdk.KindSource && m.Permissions.Network && !old:
			d.EndpointKeys = append(d.EndpointKeys, name)
		case role == "credential" && (d.Kind == sdk.KindSource || d.Kind == sdk.KindStep) && !old:
			d.CredentialKeys = append(d.CredentialKeys, name)
		case role == "image" && m.Permissions.ExecutionScoped:
			d.ImageRefs = append(d.ImageRefs, name)
		default:
			return d, invalid(roleKey + " of " + name + " is unknown, or does not fit the kind and permissions of the plugin")
		}
	}
	for _, keys := range [][]string{d.HostPaths, d.SourceRefs, d.WorkspacePaths, d.EndpointKeys, d.CredentialKeys, d.ImageRefs} {
		slices.Sort(keys)
	}
	return d, nil
}

func (s *Store) program() string {
	if runtime.GOOS == "windows" {
		return "plugin.exe"
	}
	return "plugin"
}

func sha(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Install copies the program next to its manifest into the store, if its
// digest is the one in the manifest. The caller has the approval of the user.
func (s *Store) Install(manifestPath string, reserved func(name string) bool, now time.Time) (*spec.Manifest, error) {
	m, raw, err := ReadManifest(manifestPath)
	if err != nil {
		return nil, err
	}
	if reserved(m.Name) {
		return nil, refuse("a built-in adapter already has this name")
	}
	if sdk.CheckPath(m.Executable) != nil {
		return nil, spec.NewError(spec.CodeUnsafePath, "the executable must be a relative path below the folder of the manifest")
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return nil, broken
	}
	target := filepath.Join(s.Dir, m.Name)
	if _, err := os.Lstat(target); !errors.Is(err, fs.ErrNotExist) {
		return nil, refuse("a plugin with this name is already installed; remove it first")
	}
	tmp, err := os.MkdirTemp(s.Dir, ".install-")
	if err != nil {
		return nil, broken
	}
	defer os.RemoveAll(tmp)
	if err := copyProgram(filepath.Dir(manifestPath), m, filepath.Join(tmp, s.program())); err != nil {
		return nil, err
	}
	t, err := json.MarshalIndent(trust{sha(raw), m.ExecutableSHA256, now.UTC()}, "", "  ")
	if err != nil {
		return nil, broken
	}
	if err := errors.Join(os.WriteFile(filepath.Join(tmp, manifestFile), raw, 0o600), os.WriteFile(filepath.Join(tmp, trustFile), t, 0o600), os.Rename(tmp, target)); err != nil {
		return nil, broken
	}
	return m, nil
}

var broken = spec.NewError(spec.CodeJournalError, "the plugin folder cannot be written")

func openProgram(dir string, m *spec.Manifest) (*os.File, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, invalid("the folder of the manifest cannot be opened")
	}
	defer root.Close()
	f, err := rooted.Open(root, strings.Split(m.Executable, "/"))
	if err != nil && spec.CodeOf(err) == "" {
		return nil, invalid("the executable of the plugin cannot be opened; build it first")
	}
	return f, err
}

func copyProgram(dir string, m *spec.Manifest, to string) error {
	in, err := openProgram(dir, m)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(to, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o500)
	if err != nil {
		return broken
	}
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(out, h), io.LimitReader(in, maxProgramBytes+1))
	if err := errors.Join(err, out.Sync(), out.Close()); err != nil {
		return broken
	}
	if n > maxProgramBytes || hex.EncodeToString(h.Sum(nil)) != m.ExecutableSHA256 {
		return refuse("the executable does not match the digest in the manifest")
	}
	return nil
}

// Remove deletes an installed plugin. The caller has checked that no run still
// needs it.
func (s *Store) Remove(name string) error {
	if !s.installed(name) {
		return spec.NewError(spec.CodeReferenceInvalid, "no plugin with this name is installed")
	}
	if err := os.RemoveAll(filepath.Join(s.Dir, name)); err != nil {
		return broken
	}
	return nil
}

func (s *Store) installed(name string) bool {
	names, _ := s.names()
	return slices.Contains(names, name)
}

func (s *Store) names() ([]string, error) {
	entries, err := os.ReadDir(s.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() && e.Name()[0] != '.' {
			names = append(names, e.Name())
		}
	}
	return names, err
}

// Adapters returns every installed plugin that is unchanged, and says why
// others are left out. It starts none of them.
func (s *Store) Adapters() ([]sdk.Adapter, []error) {
	names, err := s.names()
	if err != nil {
		return nil, []error{spec.NewError(spec.CodeJournalError, "the plugin folder cannot be read")}
	}
	var out []sdk.Adapter
	var problems []error
	for _, name := range names {
		p, err := s.load(name)
		if err != nil {
			problems = append(problems, errors.New("plugin "+name+" is not used: "+err.Error()))
			continue
		}
		out = append(out, p.adapter())
	}
	return out, problems
}

func (s *Store) load(name string) (*installed, error) {
	dir := filepath.Join(s.Dir, name)
	m, raw, err := ReadManifest(filepath.Join(dir, manifestFile))
	if err != nil {
		return nil, err
	}
	var t trust
	b, err := os.ReadFile(filepath.Join(dir, trustFile))
	if err != nil || json.Unmarshal(b, &t) != nil || m.Name != name || t.ManifestSHA256 != sha(raw) || t.ExecutableSHA256 != m.ExecutableSHA256 {
		return nil, refuse("its manifest is not the approved one")
	}
	d, err := describe(m)
	if err != nil {
		return nil, err
	}
	d.ManifestSHA256 = t.ManifestSHA256
	return &installed{store: s, manifest: m, desc: d, program: filepath.Join(dir, s.program()), digest: t.ExecutableSHA256}, nil
}

// Verify checks the programs of the given adapters again before a run.
func (s *Store) Verify(adapters []sdk.Descriptor) error {
	for _, d := range adapters {
		if d.SHA256 == "" {
			continue
		}
		p, err := s.load(d.Name)
		if err != nil {
			return err
		}
		if p.desc.ManifestSHA256 != d.ManifestSHA256 {
			return refuse("a plugin was installed again after this program read its permissions")
		}
		if err := p.check(); err != nil {
			return err
		}
	}
	return nil
}

// Registry combines the built-in adapters with the installed plugins.
func (s *Store) Registry(builtin []sdk.Adapter) (*registry.Registry, []error, error) {
	taken := map[string]bool{}
	for _, a := range builtin {
		taken[a.Describe().Name] = true
	}
	plugins, problems := s.Adapters()
	for _, p := range plugins {
		if name := p.Describe().Name; taken[name] {
			problems = append(problems, errors.New("plugin "+name+" is not used: a built-in adapter has the same name"))
			continue
		}
		builtin = append(builtin, p)
	}
	r, err := registry.New(builtin...)
	return r, problems, err
}
