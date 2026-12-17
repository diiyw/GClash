//go:build windows

package core

import (
	"os/exec"
	"syscall"
)

// prepareProcess hides the console window of the child process.
func prepareProcess(command *exec.Cmd) {
	command.SysProcAttr = newProcessAttributes()
}

// newProcessAttributes keeps the core windowless while it runs in the
// background. The TUN service handles privileged adapter operations.
func newProcessAttributes() *syscall.SysProcAttr {
	const createNoWindow = 0x08000000
	return &syscall.SysProcAttr{HideWindow: true, CreationFlags: createNoWindow}
}

// stopProcess terminates the core; Windows has no graceful signal for a
// console application, so the core's own cache flush is skipped.
func stopProcess(command *exec.Cmd) bool {
	if command.Process == nil {
		return false
	}
	return command.Process.Kill() == nil
}
