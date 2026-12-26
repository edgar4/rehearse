// SPDX-License-Identifier: Apache-2.0

// Example plugin: an environment that keeps each workspace in its own folder
// and proves ownership with a mark that is stored next to it.
package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/edgar4/rehearse/pkg/plugin"
	"github.com/edgar4/rehearse/pkg/sdk"
	"github.com/edgar4/rehearse/pkg/spec"
)

func main() {
	plugin.Adapter{
		Name: "example.private-folder", Kind: "environment", Version: "0.1.0", Idempotent: true,
		Capabilities: []string{sdk.CapWorkspaceContainment, sdk.CapCleanupOwnership, sdk.CapLimitsBytes, sdk.CapLimitsFiles},
		Prepare:      prepare, Inspect: inspect, Destroy: destroy,
	}.Main()
}

func folder(p plugin.Params) string { return filepath.Join(p.DataDir, p.RunID) }
func mark(p plugin.Params) string   { return folder(p) + ".owner" }

// The mark comes first and goes last, so that an interrupted run can always
// be recognized.
func prepare(_ context.Context, p plugin.Params) (plugin.PrepareResult, error) {
	f, err := os.OpenFile(mark(p), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return plugin.PrepareResult{}, err
	}
	_, err = f.WriteString(p.Token)
	if err := errors.Join(err, f.Sync(), f.Close()); err != nil {
		return plugin.PrepareResult{}, err
	}
	return plugin.PrepareResult{Path: folder(p)}, os.Mkdir(folder(p), 0o700)
}

func inspect(_ context.Context, p plugin.Params) (plugin.InspectResult, error) {
	owner, err := os.ReadFile(mark(p))
	if errors.Is(err, fs.ErrNotExist) {
		if _, err := os.Lstat(folder(p)); errors.Is(err, fs.ErrNotExist) {
			return plugin.InspectResult{Ownership: string(sdk.OwnershipAbsent)}, nil
		}
		return plugin.InspectResult{Ownership: string(sdk.OwnershipUnproven)}, nil
	}
	if err != nil {
		return plugin.InspectResult{}, err
	}
	if subtle.ConstantTimeCompare(owner, []byte(p.Token)) != 1 {
		return plugin.InspectResult{Ownership: string(sdk.OwnershipUnproven)}, nil
	}
	return plugin.InspectResult{Ownership: string(sdk.OwnershipProven)}, nil
}

func destroy(ctx context.Context, p plugin.Params) error {
	r, err := inspect(ctx, p)
	if err != nil || r.Ownership == string(sdk.OwnershipAbsent) {
		return err
	}
	if r.Ownership != string(sdk.OwnershipProven) {
		return spec.NewError(spec.CodeCleanupIncomplete, "the folder belongs to another run")
	}
	return errors.Join(os.RemoveAll(folder(p)), os.Remove(mark(p)))
}
