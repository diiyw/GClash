//go:build darwin || linux

package core

import (
	"os"

	"gclash/internal/tunhelper"
)

func platformTunComponent() *tunComponent {
	if os.Geteuid() == 0 {
		return nil
	}
	return &tunComponent{
		installed: tunhelper.Installed, ready: tunhelper.Ready,
		install: tunhelper.Install, uninstall: tunhelper.Uninstall,
		open: tunhelper.Open,
	}
}
