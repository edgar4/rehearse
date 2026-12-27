// SPDX-License-Identifier: Apache-2.0

package rehearsal

import (
	"os/exec"
	"syscall"
)

// detach keeps Ctrl-C away from the process, which has to stay until its run
// has cleaned up.
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}
