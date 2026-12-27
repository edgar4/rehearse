// SPDX-License-Identifier: Apache-2.0

package adapters

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
	"github.com/edgar4/thawtest/schemas"
)

const (
	maxCatalogBytes = 32 << 20
	maxChainParts   = 4096 // the report lists them all
)

// chain is a full backup with everything that has to be applied to it. As an
// artifact it is a tar file with chain.json, followed by the parts.
type chain struct {
	Version     string    `json:"version"`
	RecoveredAt time.Time `json:"recoveredAt"`
	// Target is where the replay of the logs has to stop. They can go on after
	// it even if the catalog, which may be cautious, says otherwise.
	Target *time.Time  `json:"target,omitempty"`
	Parts  []chainPart `json:"parts"`
}

type chainPart struct {
	spec.PointPart
	File string `json:"file"` // in the artifact
	Path string `json:"path"` // relative to the catalog
}

func badCatalog(format string, args ...any) error {
	return spec.NewError(spec.CodeAdapterError, "the backup catalog is not valid: "+fmt.Sprintf(format, args...))
}

func readCatalog(r io.Reader) (*spec.BackupCatalog, error) {
	b, err := io.ReadAll(io.LimitReader(r, maxCatalogBytes+1))
	if err != nil {
		return nil, unavailable("the backup catalog cannot be read")
	}
	var c spec.BackupCatalog
	if len(b) > maxCatalogBytes {
		return nil, badCatalog("it is larger than 32 MiB")
	}
	if !jsontext.Value(b).IsValid() {
		return nil, badCatalog("it is not a JSON document")
	}
	var made struct{ Version string }
	if json.Unmarshal(b, &made) == nil && made.Version != "" && made.Version != "1" {
		return nil, spec.NewError(spec.CodeVersionUnsupported, "the backup catalog has a version that this program does not know")
	}
	// The error of the schema can quote the catalog.
	if schemas.Validate(schemas.BackupCatalog, b) != nil {
		return nil, badCatalog("it does not match the schema of a catalog")
	}
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, badCatalog("a time cannot be read")
	}
	return &c, nil
}

// choose selects the newest backup that is not after the target, everything
// that it builds on, and the logs that lead from it towards the target.
func choose(c *spec.BackupCatalog, target *time.Time) (*chain, string, error) {
	byID, next := map[string]spec.CatalogEntry{}, map[string]spec.CatalogEntry{}
	for _, e := range c.Backups {
		if _, twice := byID[e.ID]; twice {
			return nil, "", badCatalog("two backups have the same id")
		}
		byID[e.ID] = e
		if e.Type != spec.BackupLog || e.Parent == "" {
			continue
		}
		if _, twice := next[e.Parent]; twice {
			return nil, "", badCatalog("two logs follow the same log")
		}
		next[e.Parent] = e
	}
	var last *spec.CatalogEntry
	for i, e := range c.Backups {
		if e.Type != spec.BackupLog && (target == nil || !e.RecoveredAt.After(*target)) && (last == nil || !e.RecoveredAt.Before(last.RecoveredAt)) {
			last = &c.Backups[i]
		}
	}
	if last == nil {
		return nil, "", unavailable("the catalog has no backup from before the recovery point")
	}
	entries := []spec.CatalogEntry{*last}
	for e := *last; e.Type == spec.BackupIncremental; {
		parent, ok := byID[e.Parent]
		if !ok || parent.Type == spec.BackupLog {
			return nil, "", badCatalog("a backup that an incremental one builds on is missing")
		}
		if parent.RecoveredAt.After(e.RecoveredAt) || len(entries) > len(c.Backups) {
			return nil, "", badCatalog("an incremental backup builds on a newer one")
		}
		entries = append(entries, parent)
		e = parent
	}
	slices.Reverse(entries)
	out, group := &chain{Version: "1", RecoveredAt: last.RecoveredAt.UTC(), Target: target}, last.ConsistencyGroup
	if last.FirstLog != "" {
		log, ok := byID[last.FirstLog]
		if !ok || log.Type != spec.BackupLog {
			return nil, "", badCatalog("the first log of a backup is missing")
		}
		// What is replayed decides, even if the backup itself claims to be newer.
		out.RecoveredAt, group = log.RecoveredAt.UTC(), ""
		for ; ok && len(entries) <= maxChainParts; log, ok = next[log.ID] {
			entries = append(entries, log)
			if log.RecoveredAt.After(out.RecoveredAt) {
				out.RecoveredAt = log.RecoveredAt.UTC()
			}
			if target != nil && !log.RecoveredAt.Before(*target) {
				out.RecoveredAt = *target
				break
			}
		}
	}
	if len(entries) > maxChainParts {
		return nil, "", spec.NewError(spec.CodeLimitExceeded, "more than 4096 backups and logs would have to be applied; make full backups more often")
	}
	for i, e := range entries {
		if err := sdk.CheckPath(e.Path); err != nil {
			return nil, "", badCatalog("a path is refused: %s", err)
		}
		out.Parts = append(out.Parts, chainPart{File: fmt.Sprintf("%04d/%s", i+1, path.Base(e.Path)), Path: e.Path,
			PointPart: spec.PointPart{ID: e.ID, Type: e.Type, RecoveredAt: e.RecoveredAt.UTC(), SHA256: e.SHA256, SizeBytes: e.SizeBytes}})
	}
	return out, group, nil
}

func discoverChain(r io.Reader, req sdk.DiscoverRequest) (sdk.Point, error) {
	catalog, err := readCatalog(r)
	if err != nil {
		return sdk.Point{}, err
	}
	c, group, err := choose(catalog, req.Target)
	if err != nil {
		return sdk.Point{}, err
	}
	p := sdk.Point{ID: c.Parts[len(c.Parts)-1].ID, RecoveredAt: &c.RecoveredAt, Provenance: "backup catalog supplied by the operator", ConsistencyGroup: group}
	for _, x := range c.Parts {
		p.Parts = append(p.Parts, x.PointPart)
		if x.SizeBytes > req.MaxBytes-p.SizeBytes {
			return sdk.Point{}, spec.NewError(spec.CodeLimitExceeded, "the backups are larger than maxBytes allows")
		}
		p.SizeBytes += x.SizeBytes
	}
	b, err := json.Marshal(c)
	p.Locator = string(b)
	return p, err
}

// fetchChain copies the parts that Discover selected. Their checksums in the
// catalog prove that they are still the same.
func fetchChain(ctx context.Context, req sdk.FetchRequest, open func(path string) (io.ReadCloser, error)) error {
	var c chain
	if err := json.Unmarshal([]byte(req.Point.Locator), &c); err != nil {
		return err
	}
	tw := tar.NewWriter(req.Dest)
	if err := tw.WriteHeader(&tar.Header{Name: "chain.json", Mode: 0o600, Size: int64(len(req.Point.Locator))}); err != nil {
		return err
	}
	if _, err := io.WriteString(tw, req.Point.Locator); err != nil {
		return err
	}
	for _, x := range c.Parts {
		if err := tw.WriteHeader(&tar.Header{Name: x.File, Mode: 0o600, Size: x.SizeBytes}); err != nil {
			return err
		}
		if err := copyPart(ctx, tw, x, open); err != nil {
			return err
		}
	}
	return tw.Close()
}

func copyPart(ctx context.Context, w io.Writer, x chainPart, open func(string) (io.ReadCloser, error)) error {
	f, err := open(x.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	r, h := sdk.ContextReader(ctx, f), sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), io.LimitReader(r, x.SizeBytes))
	if err != nil {
		return readFailure(ctx, err)
	}
	more, err := io.CopyN(io.Discard, r, 1)
	if err != nil && err != io.EOF {
		return readFailure(ctx, err)
	}
	if n != x.SizeBytes || more != 0 || hex.EncodeToString(h.Sum(nil)) != x.SHA256 {
		return spec.NewError(spec.CodeIntegrityMismatch, "a backup or log does not match its size and checksum in the catalog")
	}
	return nil
}

// FilesystemChain reads a catalog on this machine.
type FilesystemChain struct{}

var _ sdk.Source = FilesystemChain{}

func (FilesystemChain) Describe() sdk.Descriptor {
	return sdk.Descriptor{
		Name: "filesystem.chain", Kind: sdk.KindSource, Version: version, HostPaths: []string{"catalog"},
		ConfigSchema: json.RawMessage(`{
			"type": "object",
			"additionalProperties": false,
			"properties": {
				"catalog": {"type": "string", "minLength": 1, "description": "JSON file that lists the backups and logs"}
			},
			"required": ["catalog"]
		}`),
	}
}

func (FilesystemChain) Discover(_ context.Context, req sdk.DiscoverRequest) (sdk.Point, error) {
	var cfg struct{ Catalog string }
	if err := json.Unmarshal(req.Config, &cfg); err != nil {
		return sdk.Point{}, err
	}
	f, err := req.Open(cfg.Catalog)
	if err != nil {
		return sdk.Point{}, err
	}
	defer f.Close()
	return discoverChain(f, req)
}

func (FilesystemChain) Fetch(ctx context.Context, req sdk.FetchRequest) error {
	var cfg struct{ Catalog string }
	if err := json.Unmarshal(req.Config, &cfg); err != nil {
		return err
	}
	return fetchChain(ctx, req, func(p string) (io.ReadCloser, error) {
		return req.Open(filepath.Join(filepath.Dir(cfg.Catalog), filepath.FromSlash(p)))
	})
}

// S3Chain reads a catalog from a server that speaks the S3 protocol.
type S3Chain struct{}

var _ sdk.Source = S3Chain{}

func (S3Chain) Describe() sdk.Descriptor {
	return sdk.Descriptor{
		Name: "s3.chain", Kind: sdk.KindSource, Version: version,
		EndpointKeys: []string{"endpoint"}, CredentialKeys: []string{"credential"},
		ConfigSchema: json.RawMessage(`{
			"type": "object",
			"additionalProperties": false,
			"properties": {` + s3Properties + `,
				"catalog": {"type": "string", "minLength": 1, "maxLength": 1024, "description": "key of the JSON object that lists the backups and logs"}
			},
			"required": ["endpoint", "bucket", "catalog", "credential"]
		}`),
	}
}

type s3ChainConfig struct {
	s3Config
	Catalog string
}

func (S3Chain) Discover(ctx context.Context, req sdk.DiscoverRequest) (sdk.Point, error) {
	var c s3ChainConfig
	if err := json.Unmarshal(req.Config, &c); err != nil {
		return sdk.Point{}, err
	}
	c.Key = c.Catalog
	res, err := c.request(ctx, http.MethodGet, req.Credential, s3Version{})
	if err != nil {
		return sdk.Point{}, err
	}
	defer res.Body.Close()
	return discoverChain(res.Body, req)
}

func (S3Chain) Fetch(ctx context.Context, req sdk.FetchRequest) error {
	var c s3ChainConfig
	if err := json.Unmarshal(req.Config, &c); err != nil {
		return err
	}
	return fetchChain(ctx, req, func(p string) (io.ReadCloser, error) {
		c.Key = c.Catalog[:strings.LastIndex(c.Catalog, "/")+1] + p
		res, err := c.request(ctx, http.MethodGet, req.Credential, s3Version{})
		if err != nil {
			return nil, err
		}
		return res.Body, nil
	})
}

// openedChain is a fetched chain whose parts can be read in any order.
type openedChain struct {
	chain
	f       *os.File
	offsets []int64
}

var notAChain = spec.NewError(spec.CodeIntegrityMismatch, "the backup is not a chain of backups; use a source such as filesystem.chain")

func openChain(w sdk.Workspace, source string) (*openedChain, error) {
	f, err := w.OpenArtifact(source)
	if err != nil {
		return nil, err
	}
	c := &openedChain{f: f}
	if err := c.index(); err != nil {
		f.Close()
		return nil, err
	}
	return c, nil
}

func (c *openedChain) Close() error { return c.f.Close() }

func (c *openedChain) index() error {
	tr := tar.NewReader(c.f)
	h, err := tr.Next()
	if err != nil || h.Name != "chain.json" || h.Size > maxCatalogBytes {
		return notAChain
	}
	b, err := io.ReadAll(tr)
	if err != nil || json.Unmarshal(b, &c.chain) != nil || c.Version != "1" || len(c.Parts) == 0 {
		return notAChain
	}
	for _, x := range c.Parts {
		h, err := tr.Next()
		if err != nil || h.Name != x.File || h.Size != x.SizeBytes {
			return notAChain
		}
		// The reader takes whole blocks, so the file now stands at the content.
		at, err := c.f.Seek(0, io.SeekCurrent)
		if err != nil {
			return err
		}
		c.offsets = append(c.offsets, at)
	}
	return nil
}

func (c *openedChain) raw(ctx context.Context, i int) io.Reader {
	return sdk.ContextReader(ctx, io.NewSectionReader(c.f, c.offsets[i], c.Parts[i].SizeBytes))
}

// open gives the content of a part, which may be a gzip file.
func (c *openedChain) open(ctx context.Context, i int) (*input, error) {
	in := &input{f: io.NopCloser(nil), raw: &sourceReader{r: c.raw(ctx, i)}}
	in.out = in.raw
	buffered := bufio.NewReader(in.raw)
	in.Reader = buffered
	if magic, _ := buffered.Peek(2); bytes.Equal(magic, []byte{0x1f, 0x8b}) {
		gz, err := gzip.NewReader(buffered)
		if err != nil {
			return nil, damaged
		}
		in.out = &sourceReader{r: gz}
		in.Reader = in.out
	}
	return in, nil
}
