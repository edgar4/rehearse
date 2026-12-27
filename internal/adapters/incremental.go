// SPDX-License-Identifier: Apache-2.0

package adapters

import (
	"archive/tar"
	"context"
	"io"
	"path"
	"slices"
	"strings"

	"github.com/edgar4/thawtest/pkg/sdk"
	"github.com/edgar4/thawtest/pkg/spec"
)

// maxDumpdir limits the list of names in one folder.
const maxDumpdir = 64 << 20

// All names of one archive are in memory. A plan can have a million files at
// most, but an older archive may list some that are gone.
const (
	maxListed      = 4_000_000
	maxListedBytes = 512 << 20
	maxFolderName  = 64 << 10
)

func inconsistent(what string) error {
	return spec.NewError(spec.CodeIntegrityMismatch, "the incremental archives do not fit together: "+what)
}

// extractIncremental restores the state of the last archive of a chain that GNU
// tar made with --listed-incremental. Each archive lists the content of every
// folder, so the files are looked up from the newest archive to the oldest.
// This way, nothing that was deleted in between is ever written.
func extractIncremental(ctx context.Context, w sdk.Workspace, source, destination string) error {
	c, err := openChain(w, source)
	if err != nil {
		return err
	}
	defer c.Close()
	// The files that no archive has delivered so far, by the name that they had
	// in the archive that is read next.
	var want map[string]string
	for i := len(c.Parts) - 1; i >= 0; i-- {
		if c.Parts[i].Type == spec.BackupLog {
			return spec.NewError(spec.CodeConfigInvalid, "the chain has logs, which archive.extract cannot replay")
		}
		in, err := c.open(ctx, i)
		if err != nil {
			return err
		}
		l, err := extractLayer(in, w, destination, want)
		if in.raw.err != nil {
			return in.raw.err
		}
		if err != nil {
			return err
		}
		if want == nil {
			want = map[string]string{}
			for name := range l.files {
				want[name] = name
			}
		}
		older, folders, size := map[string]string{}, map[string]string{}, 0
		for name, final := range want {
			inArchive, ok := l.files[name]
			if !ok {
				return inconsistent("an older one does not know a file that is said to be unchanged")
			}
			if inArchive {
				continue
			}
			folder, base := path.Split(name)
			before, known := folders[folder]
			if !known {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				if before, err = l.before(folder); err != nil {
					return err
				}
				folders[folder] = before
			}
			before += base
			if size += len(before); size > maxListedBytes {
				return spec.NewError(spec.CodeLimitExceeded, "an incremental archive lists too many files")
			}
			if _, twice := older[before]; twice {
				return inconsistent("two files have the same origin")
			}
			older[before] = final
		}
		want = older
	}
	if len(want) > 0 {
		return inconsistent("no archive has the content of a file")
	}
	return nil
}

// layer is what one archive says about the folder that it was made from.
type layer struct {
	files   map[string]bool // whether the archive has the content
	renamed [][2]string     // folders, from and to, in this order
}

// before gives the name that a folder had when the archive before this one was
// made. Both end with a slash, except for the folder of the archive itself.
func (l *layer) before(folder string) (string, error) {
	for _, r := range slices.Backward(l.renamed) {
		if rest, ok := strings.CutPrefix(folder, r[1]+"/"); ok {
			if folder = r[0] + "/" + rest; len(folder) > maxFolderName {
				return "", inconsistent("the name of a folder is too long")
			}
		}
	}
	return folder, nil
}

// extractLayer writes the files of one archive that are wanted, or all of them
// and the folders if want is nil.
func extractLayer(r io.Reader, w sdk.Workspace, destination string, want map[string]string) (*layer, error) {
	newest := want == nil
	listed, folders, delivered := map[string]bool{}, map[string]bool{}, map[string]bool{}
	l := &layer{files: listed}
	from := ""
	var below []string
	names, size := 0, 0
	count := func(name string) error {
		if names, size = names+1, size+len(name); names > maxListed || size > maxListedBytes {
			return spec.NewError(spec.CodeLimitExceeded, "an incremental archive lists too many files")
		}
		return nil
	}
	tr := tar.NewReader(r)
	for n := 1; ; n++ {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, damaged
		}
		if strings.HasPrefix(h.Name, "/") {
			return nil, unsafeEntry(n, "has an absolute path")
		}
		name := strings.Trim(strings.TrimPrefix(h.Name, "./"), "/")
		dump, isFolder := h.PAXRecords["GNU.dumpdir"]
		if h.Typeflag == 'D' {
			b, err := io.ReadAll(io.LimitReader(tr, maxDumpdir+1))
			if err != nil || len(b) > maxDumpdir {
				return nil, damaged
			}
			dump, isFolder = string(b), true
		}
		if isFolder {
			if name != "" {
				if err := sdk.CheckPath(name); err != nil {
					return nil, unsafeEntry(n, "is refused: "+err.Error())
				}
				if newest {
					if err := w.Mkdir(destination + "/" + name); err != nil {
						return nil, err
					}
				}
			}
			if err := count(name); err != nil {
				return nil, err
			}
			folders[name] = true
			for entry := range strings.SplitSeq(strings.TrimRight(dump, "\x00"), "\x00") {
				if entry == "" {
					continue
				}
				child := path.Join(name, entry[1:])
				if err := count(child); err != nil {
					return nil, err
				}
				switch entry[0] {
				case 'Y', 'N':
					if strings.Contains(entry[1:], "/") {
						return nil, unsafeEntry(n, "lists an unsafe name")
					}
					listed[child] = entry[0] == 'Y'
				case 'D':
					below = append(below, child)
				case 'R':
					from = folderName(entry)
				case 'T':
					l.renamed = append(l.renamed, [2]string{from, folderName(entry)})
				case 'X':
				default:
					return nil, damaged
				}
			}
			continue
		}
		inArchive, known := listed[name]
		if !known || !inArchive {
			return nil, inconsistent("an entry is in no folder list; use tar --listed-incremental on one folder")
		}
		if delivered[name] {
			return nil, unsafeEntry(n, "is there twice")
		}
		delivered[name] = true
		final, wanted := want[name]
		if newest {
			final = name
		} else if !wanted {
			continue
		}
		if h.Typeflag != tar.TypeReg {
			return nil, unsafeEntry(n, "is not a regular file")
		}
		for key := range h.PAXRecords {
			if strings.HasPrefix(key, "GNU.sparse.") {
				return nil, unsafeEntry(n, "is a sparse file, which is not supported")
			}
		}
		if err := sdk.CheckPath(final); err != nil {
			return nil, unsafeEntry(n, "is refused: "+err.Error())
		}
		if err := extractFile(tr, w, destination+"/"+final); err != nil {
			return nil, err
		}
	}
	if len(folders) == 0 {
		return nil, inconsistent("one was not made with tar --listed-incremental")
	}
	for name, inArchive := range listed {
		if inArchive && !delivered[name] {
			return nil, inconsistent("one does not have a file that it lists")
		}
	}
	for _, name := range below {
		if !folders[name] {
			return nil, inconsistent("one does not have a folder that it lists")
		}
	}
	return l, drain(r)
}

// folderName reads the name in a rename. An empty one stands for a temporary
// folder, which GNU tar uses if folders swapped their names.
func folderName(entry string) string {
	if len(entry) == 1 {
		return "\x00"
	}
	return strings.Trim(strings.TrimPrefix(entry[1:], "./"), "/")
}
