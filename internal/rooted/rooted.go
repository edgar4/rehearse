// SPDX-License-Identifier: Apache-2.0

// Package rooted opens files below a folder without following any link.
//
// os.Root already prevents leaving the folder but follows links that stay
// inside it. Here each component is compared with what was actually opened, so
// a link that is swapped in between the two steps is noticed as well.
package rooted

import (
	"io/fs"
	"os"
	"syscall"

	"github.com/edgar4/rehearse/pkg/spec"
)

var errUnsafe = spec.NewError(spec.CodeUnsafePath, "the path goes through a link or a special file")

// Dir opens a subfolder by its components. The caller closes the result.
func Dir(root *os.Root, segments []string) (*os.Root, error) {
	dir, err := root.OpenRoot(".")
	if err != nil {
		return nil, err
	}
	for _, name := range segments {
		next, err := child(dir, name)
		dir.Close()
		if err != nil {
			return nil, err
		}
		dir = next
	}
	return dir, nil
}

func child(dir *os.Root, name string) (*os.Root, error) {
	before, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if before.Mode().IsRegular() {
		return nil, fs.ErrNotExist
	}
	if !before.IsDir() {
		return nil, errUnsafe
	}
	next, err := dir.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	if after, err := next.Stat("."); err != nil || !os.SameFile(before, after) {
		next.Close()
		return nil, errUnsafe
	}
	return next, nil
}

// Stat describes the last component without following links. Links and special
// files are an error.
func Stat(root *os.Root, segments []string) (fs.FileInfo, error) {
	last := len(segments) - 1
	dir, err := Dir(root, segments[:last])
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	info, err := dir.Lstat(segments[last])
	if err == nil && !info.IsDir() && !info.Mode().IsRegular() {
		return nil, errUnsafe
	}
	return info, err
}

// Open opens a regular file for reading.
func Open(root *os.Root, segments []string) (*os.File, error) {
	last := len(segments) - 1
	dir, err := Dir(root, segments[:last])
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	before, err := dir.Lstat(segments[last])
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, errUnsafe
	}
	// Opening a pipe that was swapped in would otherwise wait forever.
	f, err := dir.OpenFile(segments[last], os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if after, err := f.Stat(); err != nil || !os.SameFile(before, after) {
		f.Close()
		return nil, errUnsafe
	}
	return f, nil
}
