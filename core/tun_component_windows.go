package core

import "gclash/internal/tunhelper"

func platformTunComponent() *tunComponent {
	return &tunComponent{
		bridge: true, installed: tunhelper.Installed, ready: tunhelper.Ready,
		install: tunhelper.Install, uninstall: tunhelper.Uninstall, open: tunhelper.Open,
	}
}
