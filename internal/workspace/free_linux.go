// SPDX-License-Identifier: Apache-2.0

package workspace

import "golang.org/x/sys/unix"

// blockSize is not Bsize, which can differ on network file systems.
func blockSize(s *unix.Statfs_t) uint64 { return uint64(s.Frsize) }
