// SPDX-License-Identifier: Apache-2.0

package adapters

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"sync"

	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

var _ sdk.Step = ArchiveExtract{}

func (ArchiveExtract) Run(ctx context.Context, req sdk.StepRequest) error {
	var cfg struct{ Source, Destination, Format string }
	if err := json.Unmarshal(req.Config, &cfg); err != nil {
		return err
	}
	if err := newFolder(req.Workspace, cfg.Destination); err != nil {
		return err
	}
	if cfg.Format == "tar.gz-incremental" {
		return extractIncremental(ctx, req.Workspace, cfg.Source, cfg.Destination)
	}
	f, err := req.Workspace.OpenArtifact(cfg.Source)
	if err != nil {
		return err
	}
	defer f.Close()
	src := &sourceReader{r: sdk.ContextReader(ctx, f)}
	err = extract(src, req.Workspace, cfg.Destination)
	if src.err != nil {
		return src.err
	}
	return err
}

var creating sync.Mutex

// newFolder lets only one of several steps with the same destination pass.
func newFolder(w sdk.Workspace, path string) error {
	creating.Lock()
	defer creating.Unlock()
	if _, err := w.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		if err != nil {
			return err
		}
		return spec.NewError(spec.CodeUnsafePath, "the destination already exists")
	}
	return w.Mkdir(path)
}

// sourceReader remembers read failures, so that a disk error or a
// cancellation is not mistaken for a damaged archive.
type sourceReader struct {
	r   io.Reader
	err error
}

func (s *sourceReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && err != io.EOF {
		s.err = err
	}
	return n, err
}

var damaged = spec.NewError(spec.CodeIntegrityMismatch, "the archive is damaged or is not a tar.gz file")

func extract(src io.Reader, w sdk.Workspace, destination string) error {
	gz, err := gzip.NewReader(src)
	if err != nil {
		return damaged
	}
	tr := tar.NewReader(gz)
	for n := 1; ; n++ {
		h, err := tr.Next()
		if err == io.EOF {
			return drain(gz)
		}
		if errors.Is(err, tar.ErrInsecurePath) {
			return unsafeEntry(n, "has an unsafe path")
		}
		if err != nil {
			return damaged
		}
		for key := range h.PAXRecords {
			if strings.HasPrefix(key, "GNU.sparse.") {
				return unsafeEntry(n, "is a sparse file, which is not supported")
			}
		}
		name := strings.TrimPrefix(h.Name, "./")
		switch h.Typeflag {
		case tar.TypeReg:
			// macOS tar stores the metadata of the root folder in this entry.
			if name == "._." {
				continue
			}
		case tar.TypeDir:
			if h.Name == "./" {
				continue
			}
			name = strings.TrimSuffix(name, "/")
		case tar.TypeSymlink, tar.TypeLink:
			return unsafeEntry(n, "is a link")
		default:
			return unsafeEntry(n, "is neither a file nor a folder")
		}
		if err := sdk.CheckPath(name); err != nil {
			return unsafeEntry(n, "is refused: "+err.Error())
		}
		path := destination + "/" + name
		if h.Typeflag == tar.TypeDir {
			err = w.Mkdir(path)
		} else {
			err = extractFile(tr, w, path)
		}
		if err != nil {
			return err
		}
	}
}

// unsafeEntry gives the position of an entry, not its name, because names can
// be sensitive and end up in the report.
func unsafeEntry(n int, what string) error {
	return spec.NewError(spec.CodeUnsafePath, fmt.Sprintf("archive entry %d %s", n, what))
}

func extractFile(tr *tar.Reader, w sdk.Workspace, path string) error {
	f, err := w.Create(path)
	if err != nil {
		return err
	}
	out := &destWriter{w: f}
	_, err = io.Copy(out, tr)
	if cerr := f.Close(); out.err == nil {
		out.err = cerr
	}
	if out.err != nil {
		return out.err
	}
	if err != nil {
		return damaged
	}
	return nil
}

type destWriter struct {
	w   io.Writer
	err error
}

func (d *destWriter) Write(p []byte) (int, error) {
	n, err := d.w.Write(p)
	d.err = err
	return n, err
}

// drain reads to the end so that the gzip checksum is verified. Anything but
// padding there would be data that was silently left out.
func drain(r io.Reader) error {
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Read(buf)
		for _, b := range buf[:n] {
			if b != 0 {
				return spec.NewError(spec.CodeIntegrityMismatch, "there is more data after the end of the archive")
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return damaged
		}
	}
}
