// SPDX-License-Identifier: Apache-2.0

// Package private creates and recognizes folders and files that no other
// ordinary user of this machine can read.
package private

import "os"

// Path reports whether a file or folder exists and is closed to other users.
func Path(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	return Is(f)
}
