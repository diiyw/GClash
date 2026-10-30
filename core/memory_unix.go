//go:build !windows

package core

import (
	"os/exec"
	"strconv"
	"strings"
)

// processResidentMemory reports the resident set size of a process in bytes.
// ps is used because it is present everywhere and needs no cgo.
func processResidentMemory(pid int) (uint64, error) {
	output, err := exec.Command("ps", "-o", "rss=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, err
	}
	kilobytes, err := strconv.ParseUint(strings.TrimSpace(string(output)), 10, 64)
	if err != nil {
		return 0, err
	}
	return kilobytes * 1024, nil
}
