// SPDX-License-Identifier: Apache-2.0

// Package policy holds what the operator of this machine allows. A plan can
// ask for things but cannot change these decisions.
package policy

import (
	"errors"
	"io"
	"io/fs"
	"iter"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/edgar4/rehearse/internal/config"
	"github.com/edgar4/rehearse/internal/private"
	"github.com/edgar4/rehearse/internal/rooted"
	"github.com/edgar4/rehearse/pkg/spec"
)

// Approvals are the decisions of the operator. They can be stored together
// with a plan that is started later without the operator.
type Approvals struct {
	// SourceRoots are the folders below which backups may be read.
	SourceRoots []string `json:"sourceRoots"`
	// DedicatedHost is the confirmation that nothing else of value runs on
	// this machine, because containers share its kernel.
	DedicatedHost bool `json:"dedicatedHost"`
	// TrustedImages may be started, each named exactly as in the plan.
	TrustedImages []string `json:"trustedImages"`
	// Endpoints are the only servers that a source may contact.
	Endpoints []string `json:"endpoints"`
	// Credentials maps names in the plan to files with secrets.
	Credentials map[string]string `json:"credentials"`
	// MaxBytes is the most that a plan may set as maxBytes; 0 allows any.
	MaxBytes int64 `json:"maxBytes,omitempty"`
}

type Host struct {
	Approvals

	planDir string
	roots   []root
}

type root struct{ given, real string }

// New applies the approvals to a plan. Relative folders start at the current
// folder, while relative paths in the plan start at the folder of the plan.
func New(planFile string, a Approvals) (*Host, error) {
	planDir, err := real(filepath.Dir(planFile))
	if err != nil {
		return nil, spec.NewError(spec.CodeConfigInvalid, "the folder of the plan file cannot be resolved")
	}
	h := &Host{planDir: planDir, Approvals: a}
	for _, r := range a.SourceRoots {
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
	policy := map[string]any{"sourceRoots": sorted(slices.Values(roots)), "trustedImages": sorted(slices.Values(h.TrustedImages)), "dedicatedHost": h.DedicatedHost,
		"endpoints": sorted(slices.Values(h.Endpoints)), "credentials": sorted(maps.Keys(h.Credentials))}
	if h.MaxBytes > 0 {
		policy["maxBytes"] = h.MaxBytes
	}
	return config.Digest(policy)
}

// Admit decides whether the plan may use this machine at all.
func (h *Host) Admit(images []string, dedicatedHost bool, maxBytes int64) error {
	if h.MaxBytes > 0 && maxBytes > h.MaxBytes {
		return spec.NewError(spec.CodePolicyDenied, "maxBytes of the plan is above the limit that was set with --max-bytes")
	}
	if dedicatedHost && !h.DedicatedHost {
		return spec.NewError(spec.CodePolicyDenied, "the plan starts containers, which needs a machine set aside for recovery tests; confirm that with --dedicated-host")
	}
	for _, image := range images {
		if !slices.Contains(h.TrustedImages, image) {
			return spec.NewError(spec.CodePolicyDenied, "the plan starts an image that was not approved with --trust-image: "+image)
		}
	}
	return nil
}

func sorted(s iter.Seq[string]) []string {
	return slices.Compact(slices.AppendSeq([]string{}, slices.Values(slices.Sorted(s))))
}

func (h *Host) CheckEndpoint(url string) error {
	if !slices.Contains(h.Endpoints, url) {
		return spec.NewError(spec.CodePolicyDenied, "the plan contacts a server that was not approved with --allow-endpoint")
	}
	return nil
}

func (h *Host) CheckCredential(name string) error {
	if _, ok := h.Credentials[name]; !ok {
		return spec.NewError(spec.CodePolicyDenied, "the plan needs the credential "+name+", which was not supplied with --credential")
	}
	return nil
}

// Credential reads a secret at the moment it is needed. It is never stored.
func (h *Host) Credential(name string) ([]byte, error) {
	if err := h.CheckCredential(name); err != nil {
		return nil, err
	}
	f, err := os.Open(h.Credentials[name])
	if err != nil {
		return nil, spec.NewError(spec.CodePolicyDenied, "the file of the credential "+name+" cannot be opened")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || !private.Is(f) {
		return nil, spec.NewError(spec.CodePolicyDenied, "the file of the credential "+name+" must be a regular file that only you can read (chmod 600, or its security settings on Windows)")
	}
	const limit = 64 << 10
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(b) > limit {
		return nil, spec.NewError(spec.CodePolicyDenied, "the file of the credential "+name+" cannot be read or is too large")
	}
	return b, nil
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
