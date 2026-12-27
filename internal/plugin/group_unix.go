// SPDX-License-Identifier: Apache-2.0

//go:build unix

package plugin

import (
	"os/exec"
	"time"

	"golang.org/x/sys/unix"
)

// group is a process with everything it starts, as one process group.
type group struct{ pid int }

func startGroup(cmd *exec.Cmd) (*group, error) {
	cmd.SysProcAttr = &unix.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &group{cmd.Process.Pid}, nil
}

// wait returns once the first process has ended or the time is over,
// and reports whether it ended by itself. It is not reaped yet, so its ID
// cannot be given to another one.
func (g *group) wait(limit time.Duration) bool {
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ended(g.pid) {
			return true
		}
	}
	unix.Kill(-g.pid, unix.SIGTERM)
	for end := time.Now().Add(time.Second); time.Now().Before(end) && !ended(g.pid); time.Sleep(5 * time.Millisecond) {
	}
	return false
}

func (g *group) kill() { unix.Kill(-g.pid, unix.SIGKILL) }

// alone tells, after the first process was reaped, whether it left others.
func (g *group) alone() bool { return unix.Kill(-g.pid, 0) == unix.ESRCH }
