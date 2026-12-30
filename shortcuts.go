package main

import (
	"context"
	"fmt"
	"time"

	"gclash/core"
	"golang.design/x/clipboard"
	"golang.design/x/hotkey"
)

type shortcuts struct {
	wake     func()
	bindings []*hotkey.Hotkey
	commands chan hotkey.Key
	done     chan struct{}
}

func (h *shortcuts) close() {
	if h.done != nil {
		close(h.done)
	}
	for _, binding := range h.bindings {
		_ = binding.Unregister()
	}
	*h = shortcuts{wake: h.wake}
}

func (h *shortcuts) configure(enabled bool) error {
	if enabled == (h.done != nil) {
		return nil
	}
	h.close()
	if !enabled {
		return nil
	}
	wake := h.wake
	commands, done := make(chan hotkey.Key, 4), make(chan struct{})
	h.commands, h.done = commands, done
	for _, key := range []hotkey.Key{hotkey.KeyP, hotkey.KeyT, hotkey.KeyM, hotkey.KeyG} {
		binding := hotkey.New([]hotkey.Modifier{hotkey.ModCtrl, hotkey.ModShift}, key)
		if err := binding.Register(); err != nil {
			h.close()
			return fmt.Errorf("注册快捷键失败：%w", err)
		}
		h.bindings = append(h.bindings, binding)
		down, up := binding.Keydown(), binding.Keyup()
		go func() {
			for {
				select {
				case <-done:
					return
				case _, ok := <-up:
					if !ok {
						return
					}
				case _, ok := <-down:
					if !ok {
						return
					}
					select {
					case commands <- key:
						if wake != nil {
							wake()
						}
					default:
					}
				}
			}
		}()
	}
	return nil
}

func (d *desktopApp) pollDesktop() {
	s := d.session
	select {
	case key := <-d.keys.commands:
		switch key {
		case hotkey.KeyG:
			if d.window == nil {
				d.showWindow()
			} else if !s.MinimizeOnClose {
				d.closeWindow()
			}
		case hotkey.KeyP:
			d.trayResult(s.Engine.SetSystemProxy(!s.Engine.Snapshot().SystemProxy))
		case hotkey.KeyT:
			d.trayResult(s.Engine.SetTun(!s.Engine.Snapshot().Tun))
		case hotkey.KeyM:
			mode := map[core.Mode]core.Mode{core.ModeRule: core.ModeGlobal, core.ModeGlobal: core.ModeDirect, core.ModeDirect: core.ModeRule}[s.Engine.Snapshot().Mode]
			d.trayResult(s.Engine.SetMode(mode))
		}
	default:
	}
	if d.menuRevision != s.Engine.RoutingRevision() && s.ConfigureHotkeys != nil {
		// Imports and WebDAV restore can change the preference outside the dialog.
		enabled := s.Store.SettingsSnapshot().Desktop.Hotkeys
		if d.options.Hotkeys != enabled {
			if err := s.ConfigureHotkeys(enabled); err != nil {
				s.TrayError = err.Error()
				s.Engine.Log("error", "%v", err)
			}
		}
		d.options.Hotkeys = enabled
	}
	if s.MinimizeOnClose {
		d.menuRevision = s.Engine.RoutingRevision()
		return
	}
	if d.menuRevision != s.Engine.RoutingRevision() {
		d.updateMenu()
	}
	if d.options.TraySpeed && time.Since(d.speedAt) >= 2*time.Second {
		d.speedAt = time.Now()
		if len(d.tray.Menu) > 1 {
			items := append(d.tray.Menu[:0:0], d.tray.Menu...)
			items[1].Label = d.speedLabel()
			_ = d.tray.SetMenu(items)
		}
	}
}

func (d *desktopApp) speedLabel() string {
	status := d.session.Engine.Snapshot()
	return fmt.Sprintf("↓ %.1f   ↑ %.1f KiB/s", float64(status.DownloadRate)/1024, float64(status.UploadRate)/1024)
}

func copyProxyEnvironment(settings core.Settings) error {
	if err := clipboard.Init(); err != nil {
		return err
	}
	addr := settings.ProxyAddress()
	text := fmt.Sprintf("export http_proxy=http://%s https_proxy=http://%s all_proxy=socks5://%s", addr, addr, addr)
	_, err := clipboard.Write(context.Background(), clipboard.FmtText, []byte(text))
	return err
}
