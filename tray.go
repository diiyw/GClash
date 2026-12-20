package main

import (
	_ "embed"
	"fmt"
	"log"
	"slices"

	"gclash/core"

	"github.com/onix-engine/onix/systray"
)

//go:embed internal/desktop/tray.svg
var trayIcon []byte

type trayIconSize struct{}

func (d *desktopApp) menu(open bool) []systray.Item {
	label := "显示主窗口"
	if open {
		label = "关闭主窗口"
	}
	items := []systray.Item{{Label: label, Action: d.toggleWindow}, {Separator: true}}
	// The tray opens before the first window starts the engine.
	if s := d.session; s != nil {
		state := s.Store.NodeSnapshot()
		groups := s.Engine.SelectorGroups(state)
		enabled := s.Engine.Snapshot().SystemProxy
		items = append(items,
			systray.Item{Label: "系统代理", Checked: enabled, Action: func() {
				d.trayResult("", s.Engine.SetSystemProxy(!enabled))
			}},
			systray.Item{Label: "代理模式", Submenu: d.modeMenu(state.Settings.Mode)},
			systray.Item{Label: "切换节点", Disabled: len(groups) == 0, Submenu: d.nodeMenu(groups)},
		)
		if s.TrayError != "" {
			items = append(items, systray.Item{Label: s.TrayError, Disabled: true})
		}
		items = append(items, systray.Item{Separator: true})
	}
	return append(items, systray.Item{Label: "退出 GClash", Action: d.tray.Quit})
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
				d.trayResult("", d.session.Engine.SetMode(choice.mode))
			},
		})
	}
	return items
}

func (d *desktopApp) nodeMenu(groups []core.CoreProxy) []systray.Item {
	var items []systray.Item
	for _, group := range groups {
		members := d.memberMenu(group)
		if len(groups) == 1 {
			return members
		}
		items = append(items, systray.Item{Label: group.Name, Submenu: members, Disabled: len(members) == 0})
	}
	return items
}

func (d *desktopApp) memberMenu(group core.CoreProxy) []systray.Item {
	current := group.Now
	if len(group.All) > 0 && !slices.Contains(group.All, current) {
		current = group.All[0]
	}
	// Keep large subscriptions usable on short screens.
	const pageSize = 24
	var pages []systray.Item
	for start := 0; start < len(group.All); start += pageSize {
		end := min(start+pageSize, len(group.All))
		items := make([]systray.Item, 0, end-start)
		for _, name := range group.All[start:end] {
			items = append(items, systray.Item{
				Label: name, Checked: name == current,
				Action: func() {
					d.trayResult(group.Name, d.session.Engine.SelectGroup(group.Name, name))
				},
			})
		}
		if len(group.All) <= pageSize {
			return items
		}
		pages = append(pages, systray.Item{
			Label:   fmt.Sprintf("%d–%d  %s", start+1, end, group.All[start]),
			Checked: slices.Contains(group.All[start:end], current), Submenu: items,
		})
	}
	return pages
}

func (d *desktopApp) trayResult(group string, err error) {
	s := d.session
	s.TrayError = ""
	if err != nil {
		s.TrayError = "操作失败：" + err.Error()
		s.Engine.Log("error", "托盘%s", s.TrayError)
	} else if group != "" && group != core.GlobalModeGroup {
		s.TrayGroup = group
	}
	s.TrayChanged = true
	if d.window != nil {
		d.window.RequestRender()
	}
	// With the window closed there is no frame callback to refresh checkmarks.
	d.updateMenu()
}

func (d *desktopApp) updateMenu() {
	if d.session.MinimizeOnClose {
		return
	}
	d.menuRevision = d.session.Engine.RoutingRevision()
	if err := d.tray.SetMenu(d.menu(d.window != nil)); err != nil {
		log.Printf("更新托盘菜单失败：%v", err)
	}
}
