// SPDX-License-Identifier: Apache-2.0

// Package fixture creates small synthetic backups for the example and tests.
package fixture

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/edgar4/thawtest/pkg/spec"
)

// File is one file in a backup.
type File struct{ Name, Content string }

// Default is the content that examples/filesystem.yaml expects.
var Default = []File{{"data/items.json", `{"items":[{"id":1}]}` + "\n"}, {"ready.txt", "thawtest fixture ready\n"}}

//go:embed app.py
var appServer string

// Upload is the file that the record in the application database refers to.
const Upload = "uploads/contract.txt"

// Application is the backup that examples/application.yaml expects: a small
// web application, its database and one uploaded file.
var Application = []File{
	{"app.py", appServer},
	{"database.sql", "CREATE TABLE documents (id integer PRIMARY KEY, title text NOT NULL, file text NOT NULL);\nINSERT INTO documents VALUES (1, 'Synthetic contract', 'contract.txt');\n"},
	{Upload, "synthetic contract\n"},
}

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

// Write stores name.tar.gz and name.metadata.json in dir.
func Write(dir, name string, archive []byte, at time.Time) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	sum := sha256.Sum256(archive)
	meta, err := json.MarshalIndent(spec.SourceMetadata{PointID: "fixture-v1", RecoveredAt: at.UTC().Format(time.RFC3339), SHA256: hex.EncodeToString(sum[:])}, "", "  ")
	if err != nil {
		return err
	}
	return errors.Join(
		os.WriteFile(filepath.Join(dir, name+".tar.gz"), archive, 0o644),
		os.WriteFile(filepath.Join(dir, name+".metadata.json"), append(meta, '\n'), 0o644))
}
