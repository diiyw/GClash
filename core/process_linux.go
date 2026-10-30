//go:build linux

package core

import (
	"os/exec"
	"syscall"
)

// prepareProcess makes the kernel take the core down with the GUI: the child
// runs in its own process group so a term signal reaches its whole tree, and
// Pdeathsig covers the case where the GUI dies without any cleanup at all.
func prepareProcess(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
}
