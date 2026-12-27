// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"os/exec"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// group is a job object, which ends all its processes when it is closed.
type group struct {
	job     windows.Handle
	process windows.Handle
}

func startGroup(cmd *exec.Cmd) (*group, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE},
	}
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err == nil {
		err = cmd.Start()
	}
	if err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	// The plugin waits for its first message, so it has started nothing yet.
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.SYNCHRONIZE, false, uint32(cmd.Process.Pid))
	if err == nil {
		if err = windows.AssignProcessToJobObject(job, h); err == nil {
			return &group{job, h}, nil
		}
		windows.CloseHandle(h)
	}
	cmd.Process.Kill()
	cmd.Wait()
	windows.CloseHandle(job)
	return nil, err
}

func (g *group) wait(limit time.Duration) bool {
	event, err := windows.WaitForSingleObject(g.process, uint32(limit.Milliseconds()))
	return err == nil && event == windows.WAIT_OBJECT_0
}

func (g *group) kill() {
	if g.job != 0 {
		windows.CloseHandle(g.process)
		windows.CloseHandle(g.job)
		g.process, g.job = 0, 0
	}
}

// alone is not checked here: closing the job ends every process anyway.
func (g *group) alone() bool { return true }
