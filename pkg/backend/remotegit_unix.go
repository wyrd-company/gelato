//go:build unix

package backend

import (
	"errors"
	"os/exec"
	"syscall"
)

// killProcessGroupOnCancel starts cmd in a new process group and makes the
// cancellation of its context kill every process in that group.
func killProcessGroupOnCancel(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		// The group's ID is the ID of its first process, cmd's. The group
		// is gone once all its processes have exited.
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		return nil
	}
}
