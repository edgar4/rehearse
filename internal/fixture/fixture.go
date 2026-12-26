// SPDX-License-Identifier: Apache-2.0

// Package fixture creates small synthetic backups for the example and tests.
package fixture

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/edgar4/rehearse/pkg/spec"
)

// File is one file in a backup.
type File struct{ Name, Content string }

// Default is the content that examples/filesystem.yaml expects.
var Default = []File{{"data/items.json", `{"items":[{"id":1}]}` + "\n"}, {"ready.txt", "rehearse fixture ready\n"}}

// Archive packs files into a tar.gz that is always the same for the same input.
func Archive(files []File) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range files {
		if err := tw.WriteHeader(&tar.Header{Name: f.Name, Size: int64(len(f.Content)), Mode: 0o600}); err != nil {
			return nil, err
		}
		if _, err := io.WriteString(tw, f.Content); err != nil {
			return nil, err
		}
	}
	if err := errors.Join(tw.Close(), gz.Close()); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Write stores backup.tar.gz and backup.metadata.json in dir.
func Write(dir string, archive []byte, at time.Time) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	sum := sha256.Sum256(archive)
	meta, err := json.MarshalIndent(spec.SourceMetadata{PointID: "fixture-v1", RecoveredAt: at.UTC().Format(time.RFC3339), SHA256: hex.EncodeToString(sum[:])}, "", "  ")
	if err != nil {
		return err
	}
	return errors.Join(
		os.WriteFile(filepath.Join(dir, "backup.tar.gz"), archive, 0o644),
		os.WriteFile(filepath.Join(dir, "backup.metadata.json"), append(meta, '\n'), 0o644))
}
