//go:build unix

package main

import (
	"os/exec"
	"syscall"
)

// hookGroup runs a hook in a process group of its own, so that a timeout
// kills whatever it started.
func hookGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
}
