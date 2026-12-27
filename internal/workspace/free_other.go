// SPDX-License-Identifier: Apache-2.0

//go:build unix && !linux

package workspace

import "golang.org/x/sys/unix"

func blockSize(s *unix.Statfs_t) uint64 { return uint64(s.Bsize) }
