// SPDX-License-Identifier: Apache-2.0

//go:build unix && !linux

package plugin

import "golang.org/x/sys/unix"

func ended(pid int) bool {
	const zombie = 5
	p, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	return err != nil || p.Proc.P_stat == zombie
}
