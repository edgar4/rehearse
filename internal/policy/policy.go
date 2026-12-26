// SPDX-License-Identifier: Apache-2.0

// Package policy holds what the operator of this machine allows. A plan can
// ask for things but cannot change these decisions.
package policy

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/edgar4/rehearse/internal/config"
	"github.com/edgar4/rehearse/internal/rooted"
	"github.com/edgar4/rehearse/pkg/spec"
)

type Host struct {
	planDir string
	roots   []root
}

type root struct{ given, real string }

// New approves reading below sourceRoots. Relative roots start at the current
// folder, while relative paths in the plan start at the folder of the plan.
func New(planFile string, sourceRoots []string) (*Host, error) {
	planDir, err := real(filepath.Dir(planFile))
	if err != nil {
		return nil, spec.NewError(spec.CodeConfigInvalid, "the folder of the plan file cannot be resolved")
	}
	h := &Host{planDir: planDir}
	for _, r := range sourceRoots {
		given, err := filepath.Abs(r)
		if err != nil {
			return nil, spec.NewError(spec.CodeConfigInvalid, "an approved source folder cannot be resolved")
		}
		resolved, err := real(given)
		if err == nil {
			var info fs.FileInfo
			if info, err = os.Stat(resolved); err == nil && !info.IsDir() {
				err = errors.New("not a folder")
			}
		}
		if err != nil {
			return nil, spec.NewError(spec.CodeConfigInvalid, "an approved source folder does not exist or is not a folder")
		}
		h.roots = append(h.roots, root{given, resolved})
	}
	return h, nil
}

func real(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// Digest identifies the policy without revealing local paths.
func (h *Host) Digest() (string, error) {
	roots := []string{}
	for _, r := range h.roots {
		roots = append(roots, r.real)
	}
	slices.Sort(roots)
	return config.Digest(map[string]any{"sourceRoots": slices.Compact(roots)})
}

func (h *Host) locate(path string) (dir string, segments []string, err error) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(h.planDir, path)
	}
	path = filepath.Clean(path)
	for _, r := range h.roots {
		for _, base := range []string{r.given, r.real} {
			rel, err := filepath.Rel(base, path)
			if err == nil && rel != "." && filepath.IsLocal(rel) {
				return r.real, strings.Split(rel, string(filepath.Separator)), nil
			}
		}
	}
	return "", nil, spec.NewError(spec.CodePolicyDenied, "the backup is not below a folder that was approved with --allow-source-root")
}

// Check refuses unapproved paths without touching them.
func (h *Host) Check(path string) error {
	_, _, err := h.locate(path)
	return err
}

// Open opens an approved regular file. Links below the approved folder are
// refused, because they could lead to something that was not approved.
func (h *Host) Open(path string) (*os.File, error) {
	dir, segments, err := h.locate(path)
	if err != nil {
		return nil, err
	}
	r, err := os.OpenRoot(dir)
	if err != nil {
		return nil, spec.NewError(spec.CodeSourceUnavailable, "the approved source folder cannot be opened")
	}
	defer r.Close()
	f, err := rooted.Open(r, segments)
	switch {
	case err == nil:
		return f, nil
	case spec.CodeOf(err) != "":
		return nil, err
	case errors.Is(err, fs.ErrNotExist):
		return nil, spec.NewError(spec.CodeSourceUnavailable, "a file of the backup does not exist")
	case errors.Is(err, fs.ErrPermission):
		return nil, spec.NewError(spec.CodeSourceUnavailable, "a file of the backup may not be read by this user")
	}
	return nil, spec.NewError(spec.CodeSourceUnavailable, "a file of the backup cannot be opened")
}
