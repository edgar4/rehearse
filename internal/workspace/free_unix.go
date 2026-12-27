// SPDX-License-Identifier: Apache-2.0

//go:build unix

package workspace

import (
	"os"

	"golang.org/x/sys/unix"
)

// Free returns how many bytes this user can still store in a folder, and
// whether that is known.
func Free(dir string) (uint64, bool) {
	var s unix.Statfs_t
	if err := unix.Statfs(dir, &s); err != nil || s.Blocks == 0 {
		return 0, false // some virtual file systems do not know their size
	}
	blocks := uint64(s.Bavail)
	if os.Geteuid() == 0 {
		blocks = uint64(s.Bfree) // with the part that is reserved for root
	}
	return blocks * blockSize(&s), true
}
