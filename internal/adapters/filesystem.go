// SPDX-License-Identifier: Apache-2.0

package adapters

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"io"
	"time"

	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
	"github.com/edgar4/thawtest/schemas"
)

var _ sdk.Source = Filesystem{}

const maxMetadataBytes = 64 << 10

type filesystemConfig struct {
	Path     string `json:"path"`
	Metadata string `json:"metadata"`
}

// Discover hashes the archive so that Fetch can prove it copied the same bytes.
func (Filesystem) Discover(ctx context.Context, req sdk.DiscoverRequest) (sdk.Point, error) {
	var cfg filesystemConfig
	if err := json.Unmarshal(req.Config, &cfg); err != nil {
		return sdk.Point{}, err
	}
	p := sdk.Point{Provenance: "no metadata; identified by checksum only"}
	var meta spec.SourceMetadata
	if cfg.Metadata != "" {
		var err error
		if meta, err = readMetadata(req.Open, cfg.Metadata); err != nil {
			return p, err
		}
		p.Provenance = "metadata file supplied by the operator"
		p.ConsistencyGroup = meta.ConsistencyGroup
		if meta.RecoveredAt != "" {
			at, err := time.Parse(time.RFC3339, meta.RecoveredAt)
			if err != nil {
				return p, badMetadata
			}
			at = at.UTC()
			p.RecoveredAt = &at
		}
	}
	f, err := req.Open(cfg.Path)
	if err != nil {
		return p, err
	}
	defer f.Close()
	h := sha256.New()
	if p.SizeBytes, err = io.Copy(h, io.LimitReader(sdk.ContextReader(ctx, f), req.MaxBytes+1)); err != nil {
		return p, readFailure(ctx, err)
	}
	if p.SizeBytes > req.MaxBytes {
		return p, spec.NewError(spec.CodeLimitExceeded, "the backup is larger than maxBytes allows")
	}
	p.Locator = hex.EncodeToString(h.Sum(nil))
	p.ID, p.SHA256 = meta.PointID, meta.SHA256
	if p.ID == "" {
		p.ID = "sha256:" + p.Locator
	}
	if p.SHA256 == "" {
		p.SHA256 = p.Locator
	}
	return p, nil
}

func (Filesystem) Fetch(ctx context.Context, req sdk.FetchRequest) error {
	var cfg filesystemConfig
	if err := json.Unmarshal(req.Config, &cfg); err != nil {
		return err
	}
	f, err := req.Open(cfg.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(req.Dest, h), io.LimitReader(sdk.ContextReader(ctx, f), req.Point.SizeBytes+1))
	if err != nil {
		return readFailure(ctx, err)
	}
	got := hex.EncodeToString(h.Sum(nil))
	if n != req.Point.SizeBytes || got != req.Point.Locator {
		return spec.NewError(spec.CodeSourceChanged, "the backup changed while it was being read")
	}
	if got != req.Point.SHA256 {
		return spec.NewError(spec.CodeIntegrityMismatch, "the backup does not match the checksum in its metadata")
	}
	return nil
}

var badMetadata = spec.NewError(spec.CodeAdapterError, "the metadata file is not valid")

func readMetadata(open sdk.OpenHostFunc, path string) (spec.SourceMetadata, error) {
	var m spec.SourceMetadata
	f, err := open(path)
	if err != nil {
		return m, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxMetadataBytes+1))
	if err != nil {
		return m, spec.NewError(spec.CodeSourceUnavailable, "the metadata file cannot be read")
	}
	if len(b) > maxMetadataBytes || !jsontext.Value(b).IsValid() || schemas.Validate(schemas.SourceMetadata, b) != nil || json.Unmarshal(b, &m) != nil {
		return m, badMetadata
	}
	return m, nil
}

// readFailure keeps errors that already have a code, such as a full workspace.
func readFailure(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if spec.CodeOf(err) != "" {
		return err
	}
	return spec.NewError(spec.CodeSourceUnavailable, "the backup cannot be read or copied completely")
}
