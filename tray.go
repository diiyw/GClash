package main

import (
	"context"
	_ "embed"
	"fmt"
	"log"
	"strconv"
	"time"

	"gclash/core"
	"gclash/internal/desktop"
	"gclash/internal/locale"

	"github.com/onix-engine/onix/systray"
	"golang.design/x/clipboard"
)

//go:embed internal/desktop/tray.svg
var trayIcon []byte

//go:embed internal/desktop/tray-template.svg
var trayTemplateIcon []byte

type trayIconSize struct{}

func (d *desktopApp) menu(open bool) []systray.Item {
	windowItem := systray.Item{Label: "显示主窗口", Action: d.showWindow}
	if open {
		windowItem = systray.Item{Label: "关闭主窗口", Action: d.closeWindow}
	}
	items := []systray.Item{windowItem, {Separator: true}}
	// The tray opens before the first window starts the engine.
	if s := d.session; s != nil {
		revision := s.Engine.ConfigRevision()
		options := s.Store.SettingsSnapshot().Desktop
		if options.TraySpeed {
			items = append(items[:1], systray.Item{Label: d.speedLabel(), Disabled: true}, systray.Item{Separator: true})
		}
		state := s.Store.NodeSnapshot()
		view := state.ProxyView(s.Engine.LiveProxies())
		groups := view.TrayGroups()
		enabled := s.Engine.Snapshot().SystemProxy
		items = append(items,
			systray.Item{Label: "系统代理", Checked: enabled, Action: func() {
				d.trayResult(s.Engine.SetSystemProxy(!enabled))
			}},
			systray.Item{Label: "代理模式", Submenu: d.modeMenu(state.Settings.Mode)},
			systray.Item{Label: "切换节点", Disabled: len(groups) == 0, Submenu: d.nodeMenu(groups, view.ByName, revision)},
		)
		var profiles []systray.Item
		for _, sub := range state.Subscriptions {
			profiles = append(profiles, systray.Item{Label: core.SubscriptionLabel(sub), Checked: sub.Enabled, Action: func() {
				if s.Engine.ConfigRevision() != revision {
					d.updateMenu()
					return
				}
				d.trayResult(s.Engine.UpdateConfig(func(draft *core.Store) error { return draft.SetSubscriptionEnabled(sub.ID, !sub.Enabled) }))
			}})
		}
		items = append(items,
			systray.Item{Label: "TUN", Checked: s.Engine.Snapshot().Tun, Action: func() { d.trayResult(s.Engine.SetTun(!s.Engine.Snapshot().Tun)) }},
			systray.Item{Label: "订阅", Disabled: len(profiles) == 0, Submenu: profiles},
			systray.Item{Label: "复制代理环境变量", Action: func() { d.trayResult(copyProxyEnvironment(s.Store.SettingsSnapshot())) }},
			systray.Item{Label: "重启内核", Action: func() {
				if s.SettingsTask != nil {
					return
				}
				if d.window != nil {
					s.StartSettingsTask(desktop.SettingsTask{
						Kind: desktop.RestartCore, Run: s.Engine.RestartCore, OnFinish: d.trayResult,
					}, d.window.RequestRender)
					d.window.RequestRender()
				} else {
					d.trayResult(s.Engine.RestartCore())
				}
			}},
			systray.Item{Label: "重启 GClash", Action: func() { d.restart = true; d.tray.Quit() }},
		)
		if s.TrayError != "" {
			items = append(items, systray.Item{Label: s.TrayError, Disabled: true})
		}
		items = append(items, systray.Item{Separator: true})
	}
	items = append(items, systray.Item{Label: "退出 GClash", Action: d.tray.Quit})
	if d.session != nil && d.session.Store.SettingsSnapshot().Desktop.Language == "en" {
		for i := range items {
			items[i].Label = locale.English(items[i].Label)
			if items[i].Label == "Mode" {
				for j := range items[i].Submenu {
					items[i].Submenu[j].Label = locale.English(items[i].Submenu[j].Label)
				}
			}
		}
	}
	return items
}

func (d *desktopApp) modeMenu(current core.Mode) []systray.Item {
	var items []systray.Item
	for _, choice := range []struct {
		mode  core.Mode
		label string
	}{{core.ModeRule, "规则"}, {core.ModeGlobal, "全局"}, {core.ModeDirect, "直连"}} {
		items = append(items, systray.Item{
			Label: choice.label, Checked: choice.mode == current,
			Action: func() {
				d.trayResult(d.session.Engine.SetMode(choice.mode))
			},
		})
	}
	return items
}

func (d *desktopApp) nodeMenu(groups []core.CoreProxy, proxies map[string]core.CoreProxy, revision uint64) []systray.Item {
	var items []systray.Item
	for _, group := range groups {
		members := d.memberMenu(group, proxies, revision)
		items = append(items, systray.Item{Label: core.ProxyLabel(group.Name), Submenu: members, Disabled: len(members) == 0})
	}
	return items
}

func (d *desktopApp) memberMenu(group core.CoreProxy, proxies map[string]core.CoreProxy, revision uint64) []systray.Item {
	items := make([]systray.Item, 0, len(group.All))
	for _, name := range group.All {
		delay := "-"
		if history := proxies[name].History; len(history) > 0 {
			if ms := history[len(history)-1].Delay; ms > 0 && ms < 10000 {
				delay = strconv.Itoa(ms)
			}
		}
		items = append(items, systray.Item{
			Label: core.ProxyLabel(name) + "   | " + delay + "ms", Checked: name == group.Now,
			Disabled: !group.Selectable(),
			Action: func() {
				d.trayResult(d.session.Engine.SelectDisplayed(group, name, revision))
			},
		})
	}
	return items
}

func (d *desktopApp) trayResult(err error) {
	s := d.session
	s.TrayError = ""
	if err != nil {
		s.TrayError = "操作失败：" + err.Error()
		s.Engine.Log("error", "托盘%s", s.TrayError)
	}
	s.TrayChanged = true
	if d.window != nil {
		d.window.RequestRender()
	}
	// With the window closed there is no frame callback to refresh checkmarks.
	d.updateMenu()
	s.TrimIdleMemory()
}

func (d *desktopApp) updateMenu() {
	if d.session.MinimizeOnClose {
		return
	}
	d.menuRevision = d.session.Engine.RoutingRevision()
	d.options = d.session.Store.SettingsSnapshot().Desktop
	if err := d.tray.SetMenu(d.menu(d.window != nil)); err != nil {
		log.Printf("更新托盘菜单失败：%v", err)
	}
}

func (d *desktopApp) pollTray() {
	if d.menuRevision != d.session.Engine.RoutingRevision() {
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
