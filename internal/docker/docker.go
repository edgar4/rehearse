// SPDX-License-Identifier: Apache-2.0

// Package docker is an environment for trusted application images. All
// containers of a run share one network that has no way out.
//
// Containers share the kernel of the host, so this is not a boundary against
// hostile images. It is only admitted on a machine set aside for recovery.
package docker

import (
	"archive/tar"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/edgar4/thawtest/internal/adapters"
	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

const (
	labelRun   = "io.thawtest.run"
	labelToken = "io.thawtest.token"
	probeName  = "thawtest-probe"

	// minEngine is the first version that can keep the host's own address out
	// of a network.
	minEngine = 28
	// unroutable is reserved for documentation, so nothing answers there.
	unroutable = "192.0.2.1"

	exchangeTimeout = 30 * time.Second
	exchangeSeconds = "30"
)

// Environment implements sdk.Environment.
type Environment struct{ adapters.DataLocal }

var _ sdk.Environment = Environment{}

func (Environment) Describe() sdk.Descriptor {
	return sdk.Descriptor{
		Name: "docker.isolated", Kind: sdk.KindEnvironment, Version: "0.1.0",
		Provides: []string{sdk.CapWorkspaceContainment, sdk.CapCleanupOwnership, sdk.CapLimitsBytes, sdk.CapLimitsFiles,
			sdk.CapExecutionScoped, sdk.CapNetworkEgressDeny, sdk.CapLimitsCPU, sdk.CapLimitsMemory},
		ImageRefs: []string{"probeImage"}, DedicatedHost: true,
		ConfigSchema: json.RawMessage(`{
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"probeImage": {"type": "string", "maxLength": 400, "description": "small image with tail, tar, nc and ip, such as busybox"},
				"cpus": {"type": "integer", "minimum": 1, "maximum": 64, "default": 1, "description": "limit for each container"},
				"memoryBytes": {"type": "integer", "minimum": 16777216, "maximum": 1099511627776, "default": 536870912, "description": "limit for each container"},
				"pids": {"type": "integer", "minimum": 16, "maximum": 4096, "default": 256, "description": "limit for each container"}
			},
			"required": ["probeImage"]
		}`),
	}
}

type settings struct {
	ProbeImage  string `json:"probeImage"`
	CPUs        int    `json:"cpus"`
	MemoryBytes int64  `json:"memoryBytes"`
	Pids        int    `json:"pids"`
}

type space struct {
	localWorkspace
	id  sdk.Identity
	cfg settings

	mu       sync.Mutex
	services map[string]bool  // also holds aliases
	stopped  map[string]error // services that this side had to stop
	volumes  int

	watching sync.WaitGroup
	unwatch  context.CancelFunc
	watched  context.Context
}

// localWorkspace is what data.local creates.
type localWorkspace interface {
	sdk.Workspace
	sdk.LocalWorkspace
	Reserve(bytes int64) error
	Walk(path string, visit func(rel string, info fs.FileInfo) error) error
}

var _ sdk.Runtime = (*space)(nil)

func (e Environment) engineFile(runID string) string {
	return filepath.Join(e.Dir, runID, "artifacts", "docker-engine")
}

// Probe describes the engine without changing anything.
func Probe(ctx context.Context) (id, version string, err error) {
	out, _, err := docker(ctx, nil, controlOutput, "context", "inspect", "--format", "{{.Endpoints.docker.Host}}")
	if err != nil {
		return "", "", err
	}
	if host := string(out); !strings.HasPrefix(host, "unix://") && !strings.HasPrefix(host, "npipe://") {
		return "", "", spec.NewError(spec.CodeCapabilityUnavailable, "the Docker engine must run on this machine and be reached through a local socket")
	}
	out, _, err = docker(ctx, nil, controlOutput, "info", "--format", "{{.ID}}|{{.ServerVersion}}|{{.OSType}}")
	if err != nil {
		return "", "", err
	}
	parts := strings.Split(strings.TrimSpace(string(out)), "|")
	if len(parts) != 3 || parts[0] == "" {
		return "", "", spec.NewError(spec.CodeCapabilityUnavailable, "the Docker engine is not running or cannot be reached")
	}
	major, _, _ := strings.Cut(parts[1], ".")
	if n, err := strconv.Atoi(major); err != nil || n < minEngine || parts[2] != "linux" {
		return "", "", spec.NewError(spec.CodeCapabilityUnavailable, fmt.Sprintf("isolation needs a Docker engine of version %d or later with Linux containers", minEngine))
	}
	return parts[0], parts[1], nil
}

func (e Environment) Prepare(ctx context.Context, req sdk.PrepareRequest) (sdk.Workspace, error) {
	var cfg settings
	if err := json.Unmarshal(req.Config, &cfg); err != nil {
		return nil, err
	}
	engine, _, err := Probe(ctx)
	if err != nil {
		return nil, err
	}
	w, err := e.DataLocal.Prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	s := &space{localWorkspace: w.(localWorkspace), id: req.Identity, cfg: cfg, services: map[string]bool{}, stopped: map[string]error{}}
	s.watched, s.unwatch = context.WithCancel(context.WithoutCancel(ctx))
	// Remember the engine before creating anything on it: cleanup must not
	// mistake another engine, which has no such containers, for a clean one.
	if err := writeSynced(e.engineFile(req.RunID), engine); err != nil {
		return s, err
	}
	if _, err := create(ctx, slices.Concat([]string{"network", "create", "--internal", "--driver", "bridge",
		"--opt", "com.docker.network.bridge.gateway_mode_ipv4=isolated"}, s.labels(), []string{s.name("net")})...); err != nil {
		return s, err
	}
	if err := s.StartService(ctx, sdk.Service{Name: probeName, Image: cfg.ProbeImage, Command: []string{"tail", "-f", "/dev/null"}}); err != nil {
		return s, err
	}
	return s, s.proveIsolation(ctx)
}

func writeSynced(path, content string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = f.WriteString(content)
	return errors.Join(err, f.Sync(), f.Close())
}

func (s *space) name(part string) string { return s.id.RunID + "-" + part }

func (s *space) labels() []string {
	return []string{"--label", labelRun + "=" + s.id.RunID, "--label", labelToken + "=" + s.id.Token}
}

var errNotIsolated = spec.NewError(spec.CodeCapabilityUnavailable, "the Docker engine cannot prove that containers are cut off from the host and other networks, so nothing was started")

// proveIsolation looks at the network from the inside. It fails unless there
// is no route out and a listener on this machine stays untouched.
func (s *space) proveIsolation(ctx context.Context) error {
	out, _, err := docker(ctx, nil, controlOutput, "network", "inspect", "--format",
		`{{.Internal}} {{.EnableIPv6}} {{index .Options "com.docker.network.bridge.gateway_mode_ipv4"}}`, s.name("net"))
	if err != nil || strings.TrimSpace(string(out)) != "true false isolated" {
		return errNotIsolated
	}
	for _, args := range [][]string{{"ip", "route"}, {"ip", "-6", "route"}} {
		r, err := s.Exec(ctx, sdk.ExecRequest{Service: probeName, Command: args, MaxOutput: 64 << 10})
		if err != nil || r.ExitCode != 0 && args[1] == "route" || strings.Contains(string(r.Stdout), "default") || strings.Contains(string(r.Stdout), " via ") {
			return errNotIsolated
		}
	}

	canary, err := net.Listen("tcp4", ":0")
	if err != nil {
		return errNotIsolated
	}
	defer canary.Close()
	var unproven atomic.Bool
	go func() {
		for {
			c, err := canary.Accept()
			if err != nil {
				return
			}
			unproven.Store(true)
			c.Close()
		}
	}()
	port := strconv.Itoa(canary.Addr().(*net.TCPAddr).Port)
	targets, err := hostAddresses()
	if err != nil {
		return errNotIsolated
	}
	var wg sync.WaitGroup
	for _, t := range targets {
		wg.Go(func() {
			r, err := s.Exec(ctx, sdk.ExecRequest{Service: probeName, Command: []string{"nc", "-w", "2", t, port}, MaxOutput: 1024})
			if err != nil || r.ExitCode != 1 {
				unproven.Store(true)
			}
		})
	}
	wg.Wait()
	if unproven.Load() {
		return errNotIsolated
	}
	return nil
}

// hostAddresses lists the ways a container might reach this machine.
func hostAddresses() ([]string, error) {
	out := []string{"host.docker.internal", "172.17.0.1"}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && !n.IP.IsLoopback() && len(out) < 16 {
			out = append(out, n.IP.String())
		}
	}
	return out, nil
}

var (
	serviceName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,62}$`)
	hostName    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)
)

func (s *space) StartService(ctx context.Context, svc sdk.Service) error {
	if !serviceName.MatchString(svc.Name) || slices.ContainsFunc(svc.Aliases, func(a string) bool { return !hostName.MatchString(a) }) {
		return spec.NewError(spec.CodeConfigInvalid, "a service name is not valid")
	}
	s.mu.Lock()
	names, taken := map[string]bool{}, false
	for _, name := range append([]string{svc.Name}, svc.Aliases...) {
		_, used := s.services[name]
		_, twice := names[name]
		taken = taken || used || twice
		names[name] = name == svc.Name
	}
	if !taken {
		maps.Copy(s.services, names)
	}
	s.mu.Unlock()
	if taken {
		return spec.NewError(spec.CodeConfigInvalid, "two services have the same name")
	}
	declared, err := declaredVolumes(ctx, svc.Image)
	if err != nil {
		return err
	}

	args := slices.Concat([]string{"create", "--pull", "never", "--name", s.name(svc.Name),
		"--network", s.name("net"), "--network-alias", svc.Name, "--hostname", svc.Name, "--dns", unroutable}, s.labels(),
		s.limits(), []string{"--log-driver", "none", "--init", "--restart", "no"}, noProxy)
	if svc.User != "" {
		args = append(args, "--user", svc.User)
	}
	for _, k := range slices.Sorted(maps.Keys(svc.Env)) {
		args = append(args, "--env", k+"="+svc.Env[k])
	}
	for _, a := range svc.Aliases {
		args = append(args, "--network-alias", a)
	}
	covered := map[string]bool{}
	for _, t := range svc.Disk {
		if err := s.Reserve(t.Bytes); err != nil {
			return err
		}
		volume, err := s.volume(ctx, nil, "chmod", "1777", "/in")
		if err != nil {
			return err
		}
		args = append(args, "--mount", "type=volume,volume-nocopy,src="+volume+",dst="+t.Target)
		covered[t.Target] = true
	}
	for _, t := range svc.Scratch {
		args = append(args, "--tmpfs", scratch(t.Target, t.Bytes))
		covered[t.Target] = true
	}
	for _, f := range svc.Files {
		volume, err := s.fill(ctx, f.Path)
		if err != nil {
			return err
		}
		args = append(args, "--mount", "type=volume,readonly,volume-nocopy,src="+volume+",dst="+f.Target)
		covered[f.Target] = true
	}
	// A volume that the image declares would be writable without any limit.
	for _, target := range declared {
		if !covered[target] {
			args = append(args, "--tmpfs", scratch(target, 64<<20))
		}
	}
	args = append(args, svc.Image)
	if _, err := create(ctx, append(args, svc.Command...)...); err != nil {
		return err
	}
	_, err = create(ctx, "start", s.name(svc.Name))
	if len(svc.Disk) == 0 {
		return err
	}
	if err == nil {
		if err = s.measure(ctx, svc); err != nil && ctx.Err() == nil {
			s.stop(svc.Name, err)
		}
	}
	if err != nil {
		// It may run, but nobody would watch it.
		create(s.watched, "kill", s.name(svc.Name))
		return err
	}
	s.watching.Go(func() { s.watch(svc) })
	return nil
}

var errDiskFull = spec.NewError(spec.CodeLimitExceeded, "a service filled more disk than its storageBytes allows and was stopped")

// measure looks at the disk folders of a service from the inside, because only
// its own user can read them.
func (s *space) measure(ctx context.Context, svc sdk.Service) error {
	args := []string{"exec", "--env", "LC_ALL=C", s.name(svc.Name), "du", "-sk"}
	for _, d := range svc.Disk {
		args = append(args, d.Target)
	}
	out, diag, exit, err := start(ctx, nil, &capped{left: controlOutput}, args)
	if err != nil {
		return err
	}
	used := map[string]int64{}
	for line := range strings.Lines(string(out)) {
		size, target, _ := strings.Cut(strings.TrimSpace(line), "\t")
		n, err := strconv.ParseInt(size, 10, 64)
		if err == nil {
			used[target] = n << 10
		}
	}
	for _, d := range svc.Disk {
		if used[d.Target] > d.Bytes {
			return errDiskFull
		}
	}
	if len(used) != len(svc.Disk) || exit != 0 && !onlyVanished(diag) {
		return spec.NewError(spec.CodeCapabilityUnavailable, "the size of a folder on disk cannot be measured; the image needs the program du, and the user of the service must be able to read the folder")
	}
	return nil
}

// onlyVanished tells files that were deleted while du counted from files that
// it could not read.
func onlyVanished(diag string) bool {
	lines := strings.SplitAfter(diag, "\n")
	complete := lines[:len(lines)-1]
	return len(complete) > 0 && !slices.ContainsFunc(complete, func(l string) bool { return !strings.Contains(l, "No such file or directory") })
}

// watch stops a service that fills more disk than it may, or that cannot be
// measured any more.
func (s *space) watch(svc sdk.Service) {
	for failures := 0; ; {
		select {
		case <-s.watched.Done():
			return
		case <-time.After(time.Second):
		}
		ctx, cancel := context.WithTimeout(s.watched, 30*time.Second)
		err := s.measure(ctx, svc)
		cancel()
		switch {
		case err == nil:
			failures = 0
		case errors.Is(err, errDiskFull):
			s.stop(svc.Name, err)
			return
		case s.watched.Err() != nil:
			return
		default:
			if failures++; failures == 10 {
				s.stop(svc.Name, spec.NewError(spec.CodeLimitExceeded, "a service was stopped because its folders on disk could not be measured any more"))
				return
			}
		}
	}
}

func (s *space) stop(service string, why error) {
	s.mu.Lock()
	s.stopped[service] = why
	s.mu.Unlock()
	create(s.watched, "kill", s.name(service))
}

func (s *space) overLimit(service string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped[service]
}

func (s *space) Close() error {
	s.unwatch()
	s.watching.Wait()
	return errors.Join(append(slices.Collect(maps.Values(s.stopped)), s.localWorkspace.Close())...)
}

// noProxy clears the proxy settings, possibly with credentials, that the docker
// program would copy from the user's configuration into every container.
var noProxy = func() (args []string) {
	for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "FTP_PROXY", "NO_PROXY", "ALL_PROXY"} {
		args = append(args, "--env", name+"=", "--env", strings.ToLower(name)+"=")
	}
	return args
}()

func (s *space) limits() []string {
	memory := strconv.FormatInt(s.cfg.MemoryBytes, 10)
	return []string{"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--read-only",
		"--ipc", "private", "--cgroupns", "private", "--pids-limit", strconv.Itoa(s.cfg.Pids),
		"--memory", memory, "--memory-swap", memory, "--cpus", strconv.Itoa(s.cfg.CPUs)}
}

func scratch(target string, bytes int64) string {
	return fmt.Sprintf("%s:rw,noexec,nosuid,nodev,mode=1777,size=%d", target, bytes)
}

func declaredVolumes(ctx context.Context, image string) ([]string, error) {
	out, _, err := docker(ctx, nil, controlOutput, "image", "inspect", "--format", "{{json .Config.Volumes}}", image)
	if err != nil {
		return nil, err
	}
	var volumes map[string]struct{}
	if err := json.Unmarshal(out, &volumes); err != nil {
		return nil, spec.NewError(spec.CodeAdapterError, "the Docker engine gave an unexpected answer")
	}
	return slices.Sorted(maps.Keys(volumes)), nil
}

// fill copies a workspace path into a new volume. Containers never see a
// folder of this machine.
func (s *space) fill(ctx context.Context, from string) (string, error) {
	r, w := io.Pipe()
	go func() { w.CloseWithError(s.pack(ctx, w, from)) }()
	defer r.Close()
	return s.volume(ctx, r, "tar", "-x", "-o", "-C", "/in", "-f", "-")
}

// volume creates a volume and runs one program of the probe image that sees it
// as /in.
func (s *space) volume(ctx context.Context, stdin io.Reader, program string, args ...string) (string, error) {
	s.mu.Lock()
	s.volumes++
	// No service can have a name with an underscore.
	volume := s.name(fmt.Sprintf("files_%d", s.volumes))
	s.mu.Unlock()
	if _, err := create(ctx, slices.Concat([]string{"volume", "create"}, s.labels(), []string{volume})...); err != nil {
		return "", err
	}
	if _, err := create(ctx, slices.Concat([]string{"create", "--interactive", "--pull", "never", "--name", volume, "--network", "none"}, s.labels(), s.limits(), noProxy,
		[]string{"--log-driver", "none", "--mount", "type=volume,src=" + volume + ",dst=/in", "--entrypoint", program, s.cfg.ProbeImage}, args)...); err != nil {
		return "", err
	}
	if _, _, err := docker(ctx, stdin, controlOutput, "start", "--attach", "--interactive", volume); err != nil {
		return "", err
	}
	_, err := create(ctx, "rm", "--force", volume)
	return volume, err
}

func (s *space) pack(ctx context.Context, w io.Writer, from string) error {
	tw := tar.NewWriter(w)
	err := s.Walk(from, func(rel string, info fs.FileInfo) error {
		if info.IsDir() {
			if rel == "." {
				return nil
			}
			return tw.WriteHeader(&tar.Header{Typeflag: tar.TypeDir, Name: rel + "/", Mode: 0o755})
		}
		name := rel
		if name == "." {
			name = path.Base(from)
		}
		if err := s.Reserve(info.Size()); err != nil {
			return err
		}
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Size: info.Size(), Mode: 0o644}); err != nil {
			return err
		}
		f, err := s.Open(strings.TrimSuffix(path.Join(from, rel), "/"))
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, sdk.ContextReader(ctx, f))
		return err
	})
	return errors.Join(err, tw.Close())
}

func (s *space) running(service string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.services[service] {
		return "", spec.NewError(spec.CodeReferenceInvalid, "a service that was never started is used")
	}
	return s.name(service), nil
}

func (s *space) Exec(ctx context.Context, req sdk.ExecRequest) (sdk.ExecResult, error) {
	container, err := s.running(req.Service)
	if err != nil {
		return sdk.ExecResult{}, err
	}
	args := []string{"exec"}
	if req.Stdin != nil {
		args = append(args, "--interactive")
	}
	for _, k := range slices.Sorted(maps.Keys(req.Env)) {
		args = append(args, "--env", k+"="+req.Env[k])
	}
	out, exit, err := docker(ctx, req.Stdin, req.MaxOutput, slices.Concat(args, []string{container}, req.Command)...)
	if over := s.overLimit(req.Service); over != nil {
		return sdk.ExecResult{}, over
	}
	if err == nil && exit >= 125 && exit <= 127 {
		err = spec.NewError(spec.CodeAdapterError, "a program in the recovery environment could not be started, or its service has stopped")
	}
	return sdk.ExecResult{ExitCode: exit, Stdout: out}, err
}

func (s *space) WaitPort(ctx context.Context, service string, port int) error {
	container, err := s.running(service)
	if err != nil {
		return err
	}
	for {
		r, err := s.Exec(ctx, sdk.ExecRequest{Service: probeName, Command: []string{"nc", "-w", "1", service, strconv.Itoa(port)}, MaxOutput: 1024})
		if err != nil {
			return err
		}
		if r.ExitCode == 0 {
			return nil
		}
		out, _, err := docker(ctx, nil, controlOutput, "inspect", "--type", "container", "--format", "{{.State.Running}}", container)
		if err != nil {
			return err
		}
		if strings.TrimSpace(string(out)) != "true" {
			if err := s.overLimit(service); err != nil {
				return err
			}
			return spec.NewError(spec.CodeAdapterError, "the service stopped before it was ready")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

func (s *space) Exchange(ctx context.Context, service string, port int, request []byte, maxResponse int64) ([]byte, error) {
	if _, err := s.running(service); err != nil {
		return nil, err
	}
	in, out, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer in.Close()
	// Some servers give up on a request when the client stops sending, and nc
	// only ends when its input does. So the input stays open until the answer
	// begins.
	closeInput := sync.OnceFunc(func() { out.Close() })
	defer closeInput()
	defer time.AfterFunc(exchangeTimeout, closeInput).Stop()
	// A request can be larger than what fits into a pipe that nobody reads yet,
	// and the answer can begin before all of it is written.
	written := make(chan error, 1)
	answered := make(chan struct{})
	go func() {
		_, err := out.Write(request)
		written <- err
		<-answered
		closeInput()
	}()
	begin := sync.OnceFunc(func() { close(answered) })
	defer begin()
	answer := &capped{left: maxResponse, first: begin}
	stdout, _, exit, err := start(ctx, in, answer, []string{"exec", "--interactive", s.name(probeName), "nc", "-w", exchangeSeconds, service, strconv.Itoa(port)})
	if err != nil {
		return nil, err
	}
	if exit != 0 {
		return nil, spec.NewError(spec.CodeAdapterError, "the service does not accept connections")
	}
	closeInput()
	if <-written != nil {
		return nil, spec.NewError(spec.CodeAdapterError, "the service ended the connection before it had the whole request")
	}
	return stdout, nil
}

func (e Environment) sameEngine(ctx context.Context, runID string) (used bool, err error) {
	want, err := os.ReadFile(e.engineFile(runID))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	got, _, err := Probe(ctx)
	if err != nil {
		return true, err
	}
	if got != string(want) {
		return true, spec.NewError(spec.CodeCleanupIncomplete, "the containers of this run are on another Docker engine; select that engine and try again")
	}
	return true, nil
}

func (e Environment) Inspect(ctx context.Context, id sdk.Identity) (sdk.Ownership, error) {
	owned, err := e.DataLocal.Inspect(ctx, id)
	if err != nil || owned != sdk.OwnershipProven {
		return owned, err
	}
	_, err = e.sameEngine(ctx, id.RunID)
	return owned, err
}

// Destroy removes the containers, volumes and network that carry both labels
// of this run, and the workspace last.
func (e Environment) Destroy(ctx context.Context, id sdk.Identity) error {
	owned, err := e.DataLocal.Inspect(ctx, id)
	if err != nil {
		return err
	}
	if owned == sdk.OwnershipProven {
		used, err := e.sameEngine(ctx, id.RunID)
		if err != nil {
			return err
		}
		if used {
			if err := removeAll(ctx, id); err != nil {
				return err
			}
		}
	}
	return e.DataLocal.Destroy(ctx, id)
}

func removeAll(ctx context.Context, id sdk.Identity) error {
	if !regexp.MustCompile(`^[A-Za-z0-9-]+$`).MatchString(cmp.Or(id.Token, "!")) {
		return spec.NewError(spec.CodeCleanupIncomplete, "the owner mark of this run is not usable")
	}
	filter := []string{"--filter", "label=" + labelRun + "=" + id.RunID, "--filter", "label=" + labelToken + "=" + id.Token}
	kinds := []struct{ list, remove []string }{
		{[]string{"ps", "--all", "--quiet", "--no-trunc"}, []string{"rm", "--force", "--volumes"}},
		{[]string{"volume", "ls", "--quiet"}, []string{"volume", "rm"}},
		{[]string{"network", "ls", "--quiet", "--no-trunc"}, []string{"network", "rm"}},
	}
	for attempt := 0; ; attempt++ {
		left := 0
		var last error
		for _, k := range kinds {
			out, _, err := docker(ctx, nil, controlOutput, slices.Concat(k.list, filter)...)
			if err != nil {
				return err
			}
			if ids := strings.Fields(string(out)); len(ids) > 0 {
				left += len(ids)
				_, _, last = docker(ctx, nil, controlOutput, slices.Concat(k.remove, ids)...)
			}
		}
		if left == 0 {
			return nil
		}
		if attempt == 4 {
			return cmp.Or(last, error(spec.NewError(spec.CodeCleanupIncomplete, "some containers, volumes or networks of this run could not be removed")))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt) * 200 * time.Millisecond):
		}
	}
}

// Installed tells whether the docker program exists at all.
func Installed() bool {
	_, err := exec.LookPath("docker")
	return err == nil
}
