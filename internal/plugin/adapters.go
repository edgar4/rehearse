// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/edgar4/thawtest/internal/private"
	"github.com/edgar4/thawtest/internal/rooted"
	"github.com/edgar4/thawtest/internal/workspace"
	"github.com/edgar4/thawtest/pkg/plugin"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

type (
	source   struct{ *installed }
	location struct{ *installed }
	step     struct{ *installed }
	check    struct{ *installed }
)

var (
	_ sdk.Source      = source{}
	_ sdk.Environment = location{}
	_ sdk.Step        = step{}
	_ sdk.Check       = check{}
)

func (p *installed) Describe() sdk.Descriptor { return p.desc }

func (p *installed) adapter() sdk.Adapter {
	switch p.desc.Kind {
	case sdk.KindSource:
		return source{p}
	case sdk.KindEnvironment:
		return location{p}
	case sdk.KindStep:
		return step{p}
	}
	return check{p}
}

// operation runs one operation in a new process.
func (p *installed) operation(ctx context.Context, method string, params plugin.Params, result any) error {
	return p.operationWith(ctx, method, params, result, nil)
}

func (p *installed) operationWith(ctx context.Context, method string, params plugin.Params, result any, host *host) error {
	s, params, err := p.begin(ctx, method, params)
	if err != nil {
		return err
	}
	defer s.close()
	if err := s.converseWith(ctx, method, method, params, result, host); err != nil {
		return err
	}
	c, cancel := context.WithTimeout(ctx, grace)
	defer cancel()
	s.request(c, plugin.MethodShutdown, "", struct{}{}, &struct{}{})
	return nil
}

// begin starts the plugin and does everything that comes before an operation.
func (p *installed) begin(ctx context.Context, method string, params plugin.Params) (_ *session, _ plugin.Params, err error) {
	s, err := p.start(ctx, params.RunID)
	if err != nil {
		return nil, params, err
	}
	defer func() {
		if err != nil {
			s.close()
		}
	}()
	params.OperationID = method
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(time.Hour)
	}
	params.Deadline = deadline.UTC()
	base := plugin.Params{OperationID: method, RunID: params.RunID, Deadline: params.Deadline, Config: params.Config}
	if err := s.request(ctx, plugin.MethodValidate, method, base, &struct{}{}); err != nil {
		return nil, params, err
	}
	// Cleanup must work even if the plugin could not start anything new.
	if method != plugin.MethodInspect && method != plugin.MethodDestroy {
		var have plugin.PreflightResult
		if err := s.request(ctx, plugin.MethodPreflight, method, base, &have); err != nil {
			return nil, params, err
		}
		if !same(have.Capabilities, p.manifest.Capabilities) {
			return nil, params, spec.NewError(spec.CodeCapabilityUnavailable, "the plugin does not provide all capabilities of its manifest here")
		}
	}
	return s, params, nil
}

func config(raw json.RawMessage) jsontext.Value {
	if raw == nil {
		return jsontext.Value("{}")
	}
	return jsontext.Value(raw)
}

func (p *installed) property(cfg json.RawMessage, key string) string {
	var m map[string]json.RawMessage
	var s string
	if json.Unmarshal(cfg, &m) != nil || json.Unmarshal(m[key], &s) != nil {
		return ""
	}
	return s
}

// hostPaths opens each file once, so that the rules for links and approved
// folders apply before the plugin learns the path.
func (p *installed) hostPaths(cfg json.RawMessage, open sdk.OpenHostFunc) (map[string]string, error) {
	out := map[string]string{}
	for _, key := range p.desc.HostPaths {
		path := p.property(cfg, key)
		if path == "" {
			continue
		}
		f, err := open(path)
		if err != nil {
			return nil, err
		}
		out[key] = filepath.Clean(f.Name())
		f.Close()
	}
	return out, nil
}

// credentials reads the secrets that the config names.
func (p *installed) credentials(cfg json.RawMessage, read func(string) ([]byte, error)) (map[string]string, error) {
	out := map[string]string{}
	for _, key := range p.desc.CredentialKeys {
		name := p.property(cfg, key)
		if name == "" {
			continue
		}
		b, err := read(name)
		if err != nil {
			return nil, err
		}
		if !utf8.Valid(b) {
			return nil, spec.NewError(spec.CodeConfigInvalid, "the credential "+name+" is not UTF-8 text, which plugins need")
		}
		out[key] = string(b)
	}
	return out, nil
}

var digest = regexp.MustCompile(`^[a-f0-9]{64}$`)

func (p source) Discover(ctx context.Context, req sdk.DiscoverRequest) (sdk.Point, error) {
	paths, err := p.hostPaths(req.Config, req.Open)
	if err != nil {
		return sdk.Point{}, err
	}
	secrets, err := p.credentials(req.Config, req.Credential)
	if err != nil {
		return sdk.Point{}, err
	}
	params := plugin.Params{RunID: req.RunID, Config: config(req.Config), HostPaths: paths, MaxBytes: req.MaxBytes, Credentials: secrets}
	current := slices.Contains(p.protocols(), plugin.ProtocolVersion)
	if current {
		params.Target = req.Target
	}
	var got plugin.Point
	if err := p.operation(ctx, plugin.MethodDiscover, params, &got); err != nil {
		return sdk.Point{}, err
	}
	if !identifier.MatchString(got.ID) || got.SizeBytes < 0 || got.SHA256 != "" && !digest.MatchString(got.SHA256) || len(got.Locator) > 4096 ||
		got.ConsistencyGroup != "" && !identifier.MatchString(got.ConsistencyGroup) {
		return sdk.Point{}, errProtocol
	}
	parts, ok := partsOf(got.Parts)
	if !ok || !current && len(parts) > 0 {
		return sdk.Point{}, errProtocol
	}
	if got.SizeBytes > req.MaxBytes {
		return sdk.Point{}, spec.NewError(spec.CodeLimitExceeded, "the backup is larger than maxBytes allows")
	}
	return sdk.Point{ID: got.ID, RecoveredAt: got.RecoveredAt, SHA256: got.SHA256, SizeBytes: got.SizeBytes, Locator: got.Locator,
		ConsistencyGroup: got.ConsistencyGroup, Provenance: "reported by the plugin " + p.desc.Name, Parts: parts}, nil
}

func partsOf(in []plugin.Part) (out []spec.PointPart, ok bool) {
	for _, x := range in {
		if !identifier.MatchString(x.ID) || !slices.Contains([]string{spec.BackupFull, spec.BackupIncremental, spec.BackupLog}, x.Type) || !digest.MatchString(x.SHA256) || x.SizeBytes < 0 || x.SizeBytes > 1<<53-1 || x.RecoveredAt.IsZero() {
			return nil, false
		}
		out = append(out, spec.PointPart(x))
	}
	return out, len(out) <= 4096
}

var identifier = regexp.MustCompile(`^[!-~]([ -~]{0,254}[!-~])?$`)

func (p source) Fetch(ctx context.Context, req sdk.FetchRequest) error {
	paths, err := p.hostPaths(req.Config, req.Open)
	if err != nil {
		return err
	}
	secrets, err := p.credentials(req.Config, req.Credential)
	if err != nil {
		return err
	}
	dir, err := req.Scratch()
	if err != nil {
		return err
	}
	const name = "backup"
	pt := req.Point
	var parts []plugin.Part
	for _, x := range pt.Parts {
		parts = append(parts, plugin.Part(x))
	}
	err = p.watched(ctx, dir, pt.SizeBytes, 1, func(ctx context.Context) error {
		return p.operation(ctx, plugin.MethodFetch, plugin.Params{RunID: req.RunID, Config: config(req.Config), HostPaths: paths, MaxBytes: pt.SizeBytes, Destination: filepath.Join(dir, name), Credentials: secrets,
			Point: &plugin.Point{ID: pt.ID, RecoveredAt: pt.RecoveredAt, SHA256: pt.SHA256, SizeBytes: pt.SizeBytes, Locator: pt.Locator, ConsistencyGroup: pt.ConsistencyGroup, Parts: parts}}, &struct{}{})
	})
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := rooted.Open(root, []string{name})
	if errors.Is(err, fs.ErrNotExist) {
		return spec.NewError(spec.CodePluginProtocolError, "the plugin did not create the backup file")
	}
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(req.Dest, h), io.LimitReader(sdk.ContextReader(ctx, f), pt.SizeBytes+1))
	if err != nil {
		return err
	}
	if n != pt.SizeBytes {
		return spec.NewError(spec.CodeSourceChanged, "the plugin delivered a different amount of data than it announced")
	}
	if pt.SHA256 != "" && hex.EncodeToString(h.Sum(nil)) != pt.SHA256 {
		return spec.NewError(spec.CodeIntegrityMismatch, "the backup does not match its checksum")
	}
	f.Close()
	return root.Remove(name)
}

// watched stops a plugin that writes more than it may. The rules are applied
// again, exactly, when the files are taken over.
func (p *installed) watched(ctx context.Context, dir string, maxBytes, maxFiles int64, f func(context.Context) error) error {
	c, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go func() {
		for {
			select {
			case <-c.Done():
				return
			case <-time.After(100 * time.Millisecond):
			}
			var size, count int64
			filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
				if err != nil || path == dir {
					return nil
				}
				count++
				// On Windows, d has the old size of a file that is still open.
				if info, err := os.Lstat(path); err == nil && info.Mode().IsRegular() {
					size += info.Size()
				}
				return nil
			})
			if size > maxBytes || count > maxFiles {
				cancel(spec.NewError(spec.CodeLimitExceeded, "the plugin wrote more than the plan allows"))
			}
		}
	}()
	err := f(c)
	if cause := context.Cause(c); err != nil && spec.CodeOf(cause) != "" {
		return cause
	}
	return err
}

func (p *installed) local(w sdk.Workspace) (sdk.LocalWorkspace, error) {
	l, ok := w.(sdk.LocalWorkspace)
	if !ok {
		return nil, spec.NewError(spec.CodeCapabilityUnavailable, "plugins need an environment with a folder on this machine")
	}
	return l, nil
}

func (p step) Run(ctx context.Context, req sdk.StepRequest) error {
	w, err := p.local(req.Workspace)
	if err != nil {
		return err
	}
	params := plugin.Params{RunID: req.RunID, Config: config(req.Config), Artifacts: map[string]string{}}
	if params.Credentials, err = p.credentials(req.Config, req.Credential); err != nil {
		return err
	}
	params.MaxBytes, params.MaxFiles = w.Remaining()
	for _, key := range p.desc.SourceRefs {
		id := p.property(req.Config, key)
		if id == "" {
			continue
		}
		f, err := req.Workspace.OpenArtifact(id)
		if err != nil {
			return err
		}
		params.Artifacts[id] = filepath.Clean(f.Name())
		f.Close()
	}
	if p.manifest.Permissions.ReadWorkspace {
		params.Workspace = filepath.Clean(w.Dir())
	}
	if !p.manifest.Permissions.WriteWorkspace {
		host, err := p.host(req.Workspace, req.Config, "")
		if err != nil {
			return err
		}
		return p.operationWith(ctx, plugin.MethodRun, params, &struct{}{}, host)
	}
	if params.Output, err = w.Scratch(); err != nil {
		return err
	}
	host, err := p.host(req.Workspace, req.Config, params.Output)
	if err != nil {
		return err
	}
	if err := p.watched(ctx, params.Output, params.MaxBytes, params.MaxFiles, func(ctx context.Context) error {
		return p.operationWith(ctx, plugin.MethodRun, params, &struct{}{}, host)
	}); err != nil {
		return err
	}
	return w.Import(ctx, params.Output)
}

func (p check) Verify(ctx context.Context, req sdk.CheckRequest) error {
	params := plugin.Params{RunID: req.RunID, Config: config(req.Config)}
	if p.manifest.Permissions.ReadWorkspace {
		w, err := p.local(req.Workspace)
		if err != nil {
			return err
		}
		params.Workspace = filepath.Clean(w.Dir())
	}
	host, err := p.host(req.Workspace, req.Config, "")
	if err != nil {
		return err
	}
	var r plugin.VerifyResult
	if err := p.operationWith(ctx, plugin.MethodVerify, params, &r, host); err != nil {
		return err
	}
	return p.verdict(r)
}

func (p *installed) verdict(r plugin.VerifyResult) error {
	switch {
	case r.Category != "" && r.Category != p.desc.Category:
		return errProtocol
	case r.Status == "passed" && r.Code == spec.CodeOK:
		return nil
	case r.Status == "failed" && (r.Code == spec.CodeAssertionFailed || r.Code == spec.CodeIntegrityMismatch):
		if r.Message != "" {
			p.store.Log.Warn("message from a plugin", "plugin", p.desc.Name, "message", shorten(r.Message))
		}
		return spec.NewError(r.Code, reported[r.Code])
	}
	return errProtocol
}

const workspaceName = "workspace"

func (p location) params(id sdk.Identity) (plugin.Params, error) {
	dir := filepath.Join(p.store.Dir, "..", "plugin-data", p.desc.Name)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return plugin.Params{}, broken
	}
	abs, err := filepath.Abs(dir)
	return plugin.Params{RunID: id.RunID, Token: id.Token, Config: config(id.Config), DataDir: abs}, err
}

// Prepare lets the plugin create a folder and builds the usual workspace in
// it, so that its limits and rules are the same as everywhere.
func (p location) Prepare(ctx context.Context, req sdk.PrepareRequest) (sdk.Workspace, error) {
	params, err := p.params(req.Identity)
	if err != nil {
		return nil, err
	}
	params.MaxBytes, params.MaxFiles = req.MaxBytes, req.MaxFiles
	var r plugin.PrepareResult
	if err := p.operation(ctx, plugin.MethodPrepare, params, &r); err != nil {
		return nil, err
	}
	unusable := spec.NewError(spec.CodePluginProtocolError, "the plugin did not create a new, empty and private folder")
	info, err := os.Lstat(r.Path)
	if err != nil || !filepath.IsAbs(r.Path) || !info.IsDir() || !private.Path(r.Path) {
		return nil, unusable
	}
	root, err := os.OpenRoot(r.Path)
	if err != nil {
		return nil, unusable
	}
	defer root.Close()
	if entries, err := fs.ReadDir(root.FS(), "."); err != nil || len(entries) != 0 {
		return nil, unusable
	}
	w, err := workspace.Create(root, workspaceName, req.Token, req.MaxBytes, req.MaxFiles)
	if err != nil {
		return nil, err
	}
	return w, nil
}

func (p location) Inspect(ctx context.Context, id sdk.Identity) (sdk.Ownership, error) {
	params, err := p.params(id)
	if err != nil {
		return "", err
	}
	var r plugin.InspectResult
	if err := p.operation(ctx, plugin.MethodInspect, params, &r); err != nil {
		return "", err
	}
	switch o := sdk.Ownership(r.Ownership); o {
	case sdk.OwnershipAbsent, sdk.OwnershipProven, sdk.OwnershipUnproven:
		return o, nil
	}
	return "", errProtocol
}

func (p location) Destroy(ctx context.Context, id sdk.Identity) error {
	owned, err := p.Inspect(ctx, id)
	if err != nil || owned == sdk.OwnershipAbsent {
		return err
	}
	if owned != sdk.OwnershipProven {
		return spec.NewError(spec.CodeCleanupIncomplete, "the plugin cannot prove that the environment belongs to this run, so it was not deleted")
	}
	params, err := p.params(id)
	if err != nil {
		return err
	}
	return p.operation(ctx, plugin.MethodDestroy, params, &struct{}{})
}
