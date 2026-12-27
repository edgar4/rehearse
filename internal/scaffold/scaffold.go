// SPDX-License-Identifier: Apache-2.0

// Package scaffold writes the files that a new plugin starts from.
package scaffold

import (
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"

	"github.com/edgar4/thawtest/pkg/plugin"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

//go:embed templates
var templates embed.FS

const text = `{"type": "string", "minLength": 1, "maxLength": 1024`

// kinds maps the word that users write to what a manifest needs.
var kinds = map[string]struct {
	kind        sdk.Kind
	category    string
	properties  string
	required    string
	permissions spec.ManifestPermissions
	sample      string
	try         string
}{
	"source": {sdk.KindSource, "", `"path": ` + text + `, "x-thawtest-role": "host-path"}`, `["path"]`,
		spec.ManifestPermissions{SourceRead: true}, `{"path": "sample/backup.txt"}`, ""},
	"environment": {sdk.KindEnvironment, "", "", "[]", spec.ManifestPermissions{ReadWorkspace: true, WriteWorkspace: true}, `{}`, ""},
	"step": {sdk.KindStep, sdk.CategoryData, `"source": ` + text + `, "x-thawtest-role": "source-id"}, "destination": ` + text + `, "x-thawtest-role": "workspace-path"}`,
		`["source", "destination"]`, spec.ManifestPermissions{SourceRead: true, WriteWorkspace: true}, `{"source": "files", "destination": "restored/backup.txt"}`, " --backup sample/backup.txt"},
	"check": {sdk.KindCheck, sdk.CategoryData, `"path": ` + text + `, "x-thawtest-role": "workspace-path"}, "minimumBytes": {"type": "integer", "minimum": 0, "default": 1}`,
		`["path"]`, spec.ManifestPermissions{ReadWorkspace: true}, `{"path": "backup.txt"}`, " --workspace sample"},
}

// Kinds and Languages are the possible choices.
var (
	Kinds     = []string{"source", "environment", "step", "check"}
	Languages = []string{"go", "python"}
)

var pluginName = regexp.MustCompile(`^[a-z][a-z0-9-]*(\.[a-z][a-z0-9-]*)+$`)

// New creates dir with a plugin that already passes the conformance test once
// it is built and sealed. It returns the commands for that.
func New(dir, name, kind, language, version string) ([]string, error) {
	k, ok := kinds[kind]
	if !ok || !slices.Contains(Languages, language) {
		return nil, spec.NewError(spec.CodeConfigInvalid, "the kinds are "+strings.Join(Kinds, ", ")+"; the languages are "+strings.Join(Languages, " and "))
	}
	if !pluginName.MatchString(name) || len(name) > 128 {
		return nil, spec.NewError(spec.CodeConfigInvalid, "the name needs a prefix of your own, as in example.my-backup")
	}
	program := name[strings.LastIndex(name, ".")+1:]
	m := spec.Manifest{
		ManifestVersion: "2", Name: name, Kind: string(k.kind), Version: "0.1.0", ProtocolVersions: []string{plugin.ProtocolVersion},
		Executable: program, ExecutableSHA256: strings.Repeat("0", 64), Capabilities: []string{}, RequiresCapabilities: []string{}, Idempotent: true, Category: k.category,
		Platforms:    []string{runtime.GOOS + "/" + runtime.GOARCH},
		ConfigSchema: json.RawMessage(`{"type": "object", "additionalProperties": false, "properties": {` + k.properties + `}, "required": ` + k.required + `}`),
		Permissions:  k.permissions,
	}
	if k.kind == sdk.KindEnvironment {
		m.Capabilities = []string{sdk.CapWorkspaceContainment, sdk.CapCleanupOwnership, sdk.CapLimitsBytes, sdk.CapLimitsFiles}
	}
	files := map[string]string{"sample.json": k.sample + "\n", "sample/backup.txt": "a made-up backup\n"}
	var next []string
	if language == "python" {
		m.Executable = strings.ReplaceAll(program, "-", "_") + ".py"
		m.Platforms = []string{"linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64"}
		body, err := templates.ReadFile("templates/python/" + kind + ".py")
		if err != nil {
			return nil, err
		}
		base, err := templates.ReadFile("templates/python/base.py")
		if err != nil {
			return nil, err
		}
		imports, handlers, _ := strings.Cut(string(body), "\n\n\n")
		if strings.HasPrefix(imports, "def ") {
			imports, handlers = "", string(body)
		}
		modules := append(strings.Fields(strings.ReplaceAll(imports, "import ", "")), "base64", "json", "os", "sys", "threading")
		slices.Sort(modules)
		files[m.Executable] = strings.NewReplacer("#IMPORTS#", "import "+strings.Join(modules, "\nimport "), "#HANDLERS#\n", handlers+"\n\n", "NAME", name, "KIND", string(k.kind)).Replace(string(base))
	} else {
		if runtime.GOOS == "windows" {
			m.Executable += ".exe"
		}
		body, err := templates.ReadFile("templates/go/" + kind + ".go.txt")
		if err != nil {
			return nil, err
		}
		files["main.go"] = strings.ReplaceAll(string(body), "NAME", name)
		if !strings.HasPrefix(version, "v") {
			version = "latest"
		}
		next = []string{"go mod init " + name, "go get github.com/edgar4/thawtest@" + version, "go build -trimpath -o " + m.Executable + " ."}
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	files["manifest.json"] = string(b) + "\n"
	next = append(next, "thawtest plugin seal manifest.json",
		"thawtest plugin test manifest.json --approve --config sample.json"+k.try,
		"thawtest plugin install manifest.json --approve")

	if err := os.Mkdir(dir, 0o755); errors.Is(err, fs.ErrExist) {
		return nil, spec.NewError(spec.CodeConfigInvalid, "the folder "+dir+" already exists")
	} else if err != nil {
		return nil, spec.NewError(spec.CodeConfigInvalid, "the folder "+dir+" cannot be created")
	}
	if err := os.Mkdir(filepath.Join(dir, "sample"), 0o755); err != nil {
		return nil, err
	}
	for file, content := range files {
		mode := fs.FileMode(0o644)
		if strings.HasSuffix(file, ".py") {
			mode = 0o755
		}
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(file)), []byte(content), mode); err != nil {
			return nil, spec.NewError(spec.CodeConfigInvalid, "the files of the plugin cannot be written")
		}
	}
	return next, nil
}
