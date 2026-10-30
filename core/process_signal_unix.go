//go:build !windows

package core

import (
	"os/exec"
	"syscall"
)

// stopProcess delivers SIGTERM so the core can flush its cache and release the
// TUN device before the process exits.
func stopProcess(command *exec.Cmd) {
	if command.Process == nil {
		return
	}
	_ = command.Process.Signal(syscall.SIGTERM)
}
