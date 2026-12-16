//go:build !unix

package tools

import (
	"os"
	"os/exec"
)

// bashGroup does nothing where process groups are not available.
func bashGroup(*exec.Cmd) {}

// bashKill kills the command's process; its children may survive.
func bashKill(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}

func bashSignal(*os.ProcessState) (int, bool) { return 0, false }
