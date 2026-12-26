// SPDX-License-Identifier: Apache-2.0

// Package workspace is the private folder that a run restores into.
package workspace

import (
	"context"
	"crypto/subtle"
	"errors"
	"io"
	"io/fs"
	"os"
	pathpkg "path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/edgar4/rehearse/internal/rooted"
	"github.com/edgar4/rehearse/pkg/sdk"
	"github.com/edgar4/rehearse/pkg/spec"
)

const (
	markerName   = "owner"
	filesDir     = "files"
	artifactsDir = "artifacts"
)

// Workspace implements sdk.Workspace.
type Workspace struct {
	files, artifacts *os.Root
	maxBytes         int64
	maxFiles         int64

	mu    sync.Mutex
	bytes int64
	count int64
	seen  map[string]entry
}

type entry struct {
	path string
	dir  bool
}

// Create makes the folder name below parent and marks it with the token before
// anything else is stored in it.
func Create(parent *os.Root, name, token string, maxBytes, maxFiles int64) (*Workspace, error) {
	if err := parent.Mkdir(name, 0o700); err != nil {
		return nil, err
	}
	root, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	marker, err := root.OpenFile(markerName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	_, err = marker.WriteString(token)
	if err == nil {
		err = marker.Sync()
	}
	if cerr := marker.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	w := &Workspace{maxBytes: maxBytes, maxFiles: maxFiles, seen: map[string]entry{}}
	for dir, dst := range map[string]**os.Root{filesDir: &w.files, artifactsDir: &w.artifacts} {
		if err = root.Mkdir(dir, 0o700); err == nil {
			*dst, err = root.OpenRoot(dir)
		}
		if err != nil {
			w.Close()
			return nil, err
		}
	}
	return w, nil
}

func (w *Workspace) Close() error {
	var err error
	for _, r := range []*os.Root{w.files, w.artifacts} {
		if r != nil {
			err = errors.Join(err, r.Close())
		}
	}
	return err
}

func split(path string) ([]string, error) {
	if err := sdk.CheckPath(path); err != nil {
		return nil, spec.NewError(spec.CodeUnsafePath, err.Error())
	}
	return strings.Split(path, "/"), nil
}

func (w *Workspace) Open(path string) (*os.File, error) {
	segments, err := split(path)
	if err != nil {
		return nil, err
	}
	return rooted.Open(w.files, segments)
}

func (w *Workspace) Stat(path string) (fs.FileInfo, error) {
	segments, err := split(path)
	if err != nil {
		return nil, err
	}
	return rooted.Stat(w.files, segments)
}

// Walk visits a file or folder and everything below it, parents first. Paths
// are relative to the starting point, which itself is ".".
func (w *Workspace) Walk(path string, visit func(rel string, info fs.FileInfo) error) error {
	segments, err := split(path)
	if err != nil {
		return err
	}
	info, err := rooted.Stat(w.files, segments)
	if err != nil {
		return err
	}
	return w.walk(segments, ".", info, visit)
}

func (w *Workspace) walk(segments []string, rel string, info fs.FileInfo, visit func(string, fs.FileInfo) error) error {
	if err := visit(rel, info); err != nil || !info.IsDir() {
		return err
	}
	dir, err := rooted.Dir(w.files, segments)
	if err != nil {
		return err
	}
	entries, err := fs.ReadDir(dir.FS(), ".")
	dir.Close()
	if err != nil {
		return err
	}
	for _, e := range entries {
		below := append(slices.Clone(segments), e.Name())
		info, err := rooted.Stat(w.files, below)
		if err != nil {
			return err
		}
		if err := w.walk(below, pathpkg.Join(rel, e.Name()), info, visit); err != nil {
			return err
		}
	}
	return nil
}

// fold maps names that are equal on a case-insensitive disk to one key.
func fold(s string) string { return strings.ToLower(strings.ToUpper(s)) }

// claim reserves a new name. It reports false if the same folder exists.
func (w *Workspace) claim(path string, dir bool) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if old, ok := w.seen[fold(path)]; ok {
		if dir && old.dir && old.path == path {
			return false, nil
		}
		return false, spec.NewError(spec.CodeUnsafePath, "a file would be written twice, or two names differ only in upper and lower case")
	}
	if w.count >= w.maxFiles {
		return false, spec.NewError(spec.CodeLimitExceeded, "the workspace would hold more files than maxFiles allows")
	}
	w.count++
	w.seen[fold(path)] = entry{path, dir}
	return true, nil
}

// folder creates the given folders one below the other and opens the last.
func (w *Workspace) folder(segments []string) (*os.Root, error) {
	for i := range segments {
		isNew, err := w.claim(strings.Join(segments[:i+1], "/"), true)
		if err != nil {
			return nil, err
		}
		if !isNew {
			continue
		}
		parent, err := rooted.Dir(w.files, segments[:i])
		if err != nil {
			return nil, err
		}
		err = parent.Mkdir(segments[i], 0o700)
		parent.Close()
		if err != nil {
			return nil, err
		}
	}
	return rooted.Dir(w.files, segments)
}

func (w *Workspace) Mkdir(path string) error {
	segments, err := split(path)
	if err != nil {
		return err
	}
	dir, err := w.folder(segments)
	if err != nil {
		return err
	}
	return dir.Close()
}

func (w *Workspace) Create(path string) (io.WriteCloser, error) {
	segments, err := split(path)
	if err != nil {
		return nil, err
	}
	last := len(segments) - 1
	dir, err := w.folder(segments[:last])
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	if _, err := w.claim(path, false); err != nil {
		return nil, err
	}
	return w.create(dir, segments[last])
}

func (w *Workspace) create(dir *os.Root, name string) (io.WriteCloser, error) {
	f, err := dir.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, err
	}
	return &writer{w, f}, nil
}

// artifact file names have a prefix because a source may be called "nul".
func artifact(sourceID string) string { return "source-" + sourceID }

func (w *Workspace) CreateArtifact(sourceID string) (io.WriteCloser, error) {
	name := artifact(sourceID)
	if err := sdk.CheckPath(name); err != nil || strings.Contains(name, "/") {
		return nil, spec.NewError(spec.CodeUnsafePath, "the source ID cannot be used as a file name")
	}
	w.mu.Lock()
	full := w.count >= w.maxFiles
	if !full {
		w.count++
	}
	w.mu.Unlock()
	if full {
		return nil, spec.NewError(spec.CodeLimitExceeded, "the workspace would hold more files than maxFiles allows")
	}
	return w.create(w.artifacts, name)
}

func (w *Workspace) OpenArtifact(sourceID string) (*os.File, error) {
	return rooted.Open(w.artifacts, []string{artifact(sourceID)})
}

type writer struct {
	w *Workspace
	f *os.File
}

func (x *writer) Write(p []byte) (int, error) {
	x.w.mu.Lock()
	full := int64(len(p)) > x.w.maxBytes-x.w.bytes
	if !full {
		x.w.bytes += int64(len(p))
	}
	x.w.mu.Unlock()
	if full {
		return 0, spec.NewError(spec.CodeLimitExceeded, "the workspace would hold more data than maxBytes allows")
	}
	return x.f.Write(p)
}

func (x *writer) Close() error { return x.f.Close() }

// Inspect tells whether the folder exists and was created with this token.
func Inspect(parent *os.Root, name, token string) (sdk.Ownership, error) {
	info, err := parent.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return sdk.OwnershipAbsent, nil
	}
	if err != nil {
		return "", err
	}
	if !info.IsDir() || token == "" {
		return sdk.OwnershipUnproven, nil
	}
	root, err := rooted.Dir(parent, []string{name})
	if err != nil {
		return "", err
	}
	defer root.Close()
	f, err := rooted.Open(root, []string{markerName})
	if errors.Is(err, fs.ErrNotExist) {
		// A run that stops right after creating the folder leaves it empty.
		// Removing an empty folder with this random name cannot lose anything.
		entries, err := fs.ReadDir(root.FS(), ".")
		if err != nil {
			return "", err
		}
		if len(entries) == 0 {
			return sdk.OwnershipProven, nil
		}
		return sdk.OwnershipUnproven, nil
	}
	if spec.CodeOf(err) == spec.CodeUnsafePath {
		return sdk.OwnershipUnproven, nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	got, err := io.ReadAll(io.LimitReader(f, 1024))
	if err != nil {
		return "", err
	}
	if subtle.ConstantTimeCompare(got, []byte(token)) != 1 {
		return sdk.OwnershipUnproven, nil
	}
	return sdk.OwnershipProven, nil
}

// Destroy removes the folder if the token proves ownership. The marker goes
// last so that an interrupted removal can be continued.
func Destroy(ctx context.Context, parent *os.Root, name, token string) error {
	owned, err := Inspect(parent, name, token)
	if err != nil {
		return err
	}
	switch owned {
	case sdk.OwnershipAbsent:
		return nil
	case sdk.OwnershipUnproven:
		return spec.NewError(spec.CodeCleanupIncomplete, "a folder with the name of this workspace exists but does not carry its owner mark, so it was not deleted")
	}
	done := make(chan error, 1)
	go func() { done <- remove(ctx, parent, name) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func remove(ctx context.Context, parent *os.Root, name string) error {
	for _, sub := range []string{filesDir, artifactsDir, markerName} {
		if err := retry(ctx, func() error { return parent.RemoveAll(name + "/" + sub) }); err != nil {
			return err
		}
	}
	return retry(ctx, func() error { return parent.Remove(name) })
}

// retry covers scanners and indexers that hold a file open for a moment.
func retry(ctx context.Context, f func() error) error {
	var err error
	for wait := 50 * time.Millisecond; wait <= 400*time.Millisecond; wait *= 2 {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err = f(); err == nil {
			return nil
		}
		time.Sleep(wait)
	}
	return err
}
