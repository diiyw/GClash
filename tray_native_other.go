//go:build !windows || !cgo || onix_drm

package main

import "github.com/onix-engine/onix/systray"

type desktopTray = systray.Tray
