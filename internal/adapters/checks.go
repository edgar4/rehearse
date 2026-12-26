// SPDX-License-Identifier: Apache-2.0

package adapters

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"

	"github.com/edgar4/rehearse/pkg/sdk"
	"github.com/edgar4/rehearse/pkg/spec"
)

var (
	_ sdk.Check = FileExists{}
	_ sdk.Check = FileSHA256{}
)

func (FileExists) Verify(_ context.Context, req sdk.CheckRequest) error {
	var cfg struct{ Path, Type string }
	if err := json.Unmarshal(req.Config, &cfg); err != nil {
		return err
	}
	info, err := req.Workspace.Stat(cfg.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return spec.NewError(spec.CodeAssertionFailed, "it does not exist")
	}
	if err != nil {
		return err
	}
	if info.IsDir() != (cfg.Type == "directory") {
		return spec.NewError(spec.CodeAssertionFailed, "it exists but is not a "+map[string]string{"directory": "folder", "regular": "regular file"}[cfg.Type])
	}
	return nil
}

func (FileSHA256) Verify(ctx context.Context, req sdk.CheckRequest) error {
	var cfg struct{ Path, Expected string }
	if err := json.Unmarshal(req.Config, &cfg); err != nil {
		return err
	}
	info, err := req.Workspace.Stat(cfg.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return spec.NewError(spec.CodeAssertionFailed, "the file does not exist")
	}
	if err != nil {
		return err
	}
	if info.IsDir() {
		return spec.NewError(spec.CodeAssertionFailed, "it is a folder, not a file")
	}
	f, err := req.Workspace.Open(cfg.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, sdk.ContextReader(ctx, f)); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != cfg.Expected {
		return spec.NewError(spec.CodeAssertionFailed, "the checksum differs from the expected one")
	}
	return nil
}
