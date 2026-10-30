//go:build !windows

package core

import (
	"syscall"
	"time"
)

// pidAlive reports whether a process with this id still exists.
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	// Signal 0 only performs the permission and existence checks.
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// terminatePID asks a process to exit and escalates if it ignores the request.
func terminatePID(pid int) {
	if pid <= 0 {
		return
	}
	_ = syscall.Kill(pid, syscall.SIGTERM)
	for waited := 0; waited < 2000; waited += 100 {
		if !pidAlive(pid) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
}
