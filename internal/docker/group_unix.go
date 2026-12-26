// SPDX-License-Identifier: Apache-2.0

//go:build unix

package docker

import (
	"os/exec"
	"syscall"
)

// detach keeps Ctrl-C in a terminal away from the docker program, because only
// Rehearse may decide when a request to the engine is interrupted.
func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }
