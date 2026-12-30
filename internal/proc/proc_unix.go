//go:build unix

// Package proc runs external commands so that cancelling one stops every process it
// started, not just the direct child.
package proc

import (
	"os/exec"
	"syscall"
)

// Run is cmd.Run for a command made with exec.CommandContext, except that when the
// context is done the command's whole process tree is killed. The command runs in its own
// process group. Set cmd.WaitDelay to stop waiting for output a stray child holds open.
func Run(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	return cmd.Run()
}
