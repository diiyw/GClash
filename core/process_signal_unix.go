//go:build !windows

package core

import (
	"os/exec"
	"syscall"
)

// stopProcess delivers SIGTERM so the core can flush its cache and release the
// TUN device before the process exits.
func stopProcess(command *exec.Cmd) bool {
	if command.Process == nil {
		return false
	}
	return command.Process.Signal(syscall.SIGTERM) == nil
}
