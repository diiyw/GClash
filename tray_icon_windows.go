package main

import "golang.org/x/sys/windows"

// Supply an HICON at the shell's small-icon size to avoid a second resample.
func (trayIconSize) SVGIconSize() (int, int) {
	const smCXSmallIcon = 49
	size, _, _ := windows.NewLazySystemDLL("user32.dll").NewProc("GetSystemMetrics").Call(smCXSmallIcon)
	if size == 0 {
		size = 16
	}
	return int(size), int(size)
}
