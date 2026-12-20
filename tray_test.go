package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gclash/core"
	"gclash/internal/desktop"

	"github.com/onix-engine/onix/systray"
	htmlui "github.com/onix-engine/onix/ui/html"
)

func TestDesktopKeepsEngineAcrossWindows(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GCLASH_HOME", home)
	t.Setenv("GCLASH_NO_CORE", "1")
	session, err := desktop.Start(true, func() {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Stop() })
	_, _, first := openUI(t)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	// Apply writes the runtime config even when the test disables mihomo.
	// Reopening the window must not apply it again or restart the proxy.
	config := filepath.Join(home, "config.yaml")
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	_, _, second := openUI(t)
	if _, err := os.Stat(config); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reopening the UI regenerated the core config: %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
	if err := session.Engine.Apply(); err != nil {
		t.Fatalf("engine unavailable while in tray: %v", err)
	}
	if err := session.Stop(); err != nil {
		t.Fatal(err)
	}
	if err := session.Engine.Apply(); !errors.Is(err, context.Canceled) {
		t.Fatalf("engine still available after quit: %v", err)
	}
}

func TestTrayShortcuts(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	seedGroupedNodes(t)
	s, err := desktop.Start(true, func() {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop() })
	world, page, rt := openUI(t)
	d := &desktopApp{session: s}
	d.updateMenu()
	item := func(path ...string) systray.Item {
		t.Helper()
		menu := d.tray.Menu
		var found systray.Item
		for _, label := range path {
			found = systray.Item{}
			for _, it := range menu {
				if it.Label == label {
					found = it
					break
				}
			}
			if found.Label == "" {
				t.Fatalf("missing tray item %q", path)
			}
			menu = found.Submenu
		}
		return found
	}
	item("系统代理").Action()
	if !item("系统代理").Checked || !s.Engine.Snapshot().SystemProxy {
		t.Fatal("tray did not enable system proxy")
	}
	item("切换节点", "国内网站", "日本").Action()
	if !item("切换节点", "国内网站", "日本").Checked {
		t.Fatal("missing checkmark for selected node")
	}
	settleUI(t, rt, world, 1)
	if overviewControlValue(t, world, "overview-group") != "国内网站" ||
		!strings.Contains(serialize(t, world, page, overviewPickID("日本")), `aria-pressed="true"`) {
		t.Fatal("tray selection did not reach the overview")
	}
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "mode-direct", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Dispatch(); err != nil {
		t.Fatal(err)
	}
	if d.menuRevision == s.Engine.RoutingRevision() {
		t.Fatal("window mode change did not invalidate the menu")
	}
	d.updateMenu()
	if !item("代理模式", "直连").Checked || !item("切换节点").Disabled {
		t.Fatal("direct mode should disable node selection")
	}
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	item("代理模式", "全局").Action()
	item("切换节点", "美国").Action()
	if !item("代理模式", "全局").Checked || !item("切换节点", "美国").Checked {
		t.Fatal("global mode did not update without a window")
	}
	item("代理模式", "规则").Action()
	settings := s.Store.SettingsSnapshot()
	if settings.Mode != core.ModeRule || settings.GroupSelections[core.GlobalModeGroup] != "美国" ||
		settings.GroupSelections["国内网站"] != "日本" || !item("切换节点", "国内网站", "日本").Checked {
		t.Fatal("rule and global selections were not retained independently")
	}
}

func TestTrayLargeSelector(t *testing.T) {
	group := core.CoreProxy{Name: core.GroupName}
	for i := range 55 {
		group.All = append(group.All, fmt.Sprintf("节点 %d", i))
	}
	group.Now = group.All[37]
	d := &desktopApp{}
	pages := d.nodeMenu([]core.CoreProxy{group})
	if len(pages) != 3 || !pages[1].Checked {
		t.Fatal("missing pages or selected page")
	}
	index := 0
	for _, page := range pages {
		for _, it := range page.Submenu {
			if it.Label != group.All[index] || it.Checked != (it.Label == group.Now) || it.Action == nil {
				t.Fatalf("invalid menu member %d: %+v", index, it)
			}
			index++
		}
	}
	if index != len(group.All) {
		t.Fatalf("got %d of %d nodes", index, len(group.All))
	}
}
