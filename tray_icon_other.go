//go:build !windows

package main

import "runtime"

func (trayIconSize) SVGIconSize() (int, int) {
	if runtime.GOOS == "darwin" {
		return 36, 36 // Onix uses an 18-point menu bar item.
	}
	return 48, 48
}
