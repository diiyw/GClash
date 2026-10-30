//go:build !linux && !windows

package core

import (
	"os/exec"
	"syscall"
)

// prepareProcess puts the core in its own process group so closing the GUI
// takes the child down instead of leaving an orphan holding the proxy port.
func prepareProcess(command *exec.Cmd) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}
