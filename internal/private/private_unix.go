// SPDX-License-Identifier: Apache-2.0

//go:build unix

package private

import "os"

func Mkdir(path string) error { return os.Mkdir(path, 0o700) }

// Is reports whether an open file or folder is closed to other users.
func Is(f *os.File) bool {
	info, err := f.Stat()
	return err == nil && info.Mode().Perm()&0o077 == 0
}
