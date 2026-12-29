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

	"github.com/onix-engine/onix"
	"github.com/onix-engine/onix/systray"
	"github.com/onix-engine/onix/text"
	htmlui "github.com/onix-engine/onix/ui/html"
	"github.com/onix-engine/onix/window/codec/svg"
)

type menuBarIconSize struct{}

func (menuBarIconSize) SVGIconSize() (int, int) { return 36, 36 }

func TestMenuBarTemplateIcon(t *testing.T) {
	icon, err := (svg.Decoder[menuBarIconSize]{}).DecodeIcon(trayTemplateIcon)
	if err != nil {
		t.Fatal(err)
	}
	// AppKit tints the alpha mask. Check both the open G and the separate dot.
	for _, p := range []struct {
		x, y   int
		filled bool
	}{{2, 18, false}, {5, 18, true}, {11, 18, false}, {30, 7, true}, {30, 12, false}} {
		_, _, _, a := icon.At(p.x, p.y).RGBA()
		if (a >= 0x8000) != p.filled {
			t.Errorf("unexpected alpha %d at (%d, %d)", a, p.x, p.y)
		}
	}
}

func TestWindowMenuActionsDoNotToggleAfterReopen(t *testing.T) {
	var d desktopApp
	show := d.menu(false)[0]
	// A Dock reopen wins the race with a previously queued tray click.
	existing := &onix.App{}
	d.window = existing
	show.Action()
	if d.window != existing {
		t.Fatal("a second show request replaced the open window")
	}
	closeItem := d.menu(true)[0]
	d.window = nil
	closeItem.Action()
	if d.window != nil {
		t.Fatal("a late close request reopened the window")
	}
}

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
	cache := text.DefaultFont().GlyphCache(16, 72)
	if !cache.Glyph('A').Visible() {
		t.Fatal("missing initial glyph")
	}
	releaseWindowCaches()
	if cache.AtlasCount() != 0 {
		t.Fatal("tray-only mode retained the closed window's glyph atlas")
	}
	// Apply writes the runtime config even when the test disables mihomo.
	// Reopening the window must not apply it again or restart the proxy.
	config := filepath.Join(home, "config.yaml")
	if err := os.Remove(config); err != nil {
		t.Fatal(err)
	}
	_, _, second := openUI(t)
	if fresh := text.DefaultFont().GlyphCache(16, 72); fresh == cache || !fresh.Glyph('A').Visible() {
		t.Fatal("reopened window did not recreate its glyph atlas")
	}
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
				if strings.Split(it.Label, "   | ")[0] == label {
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
	item("切换节点", "默认出口", "手动").Action()
	if s.Store.SettingsSnapshot().Selected != "手动" || !item("切换节点", "默认出口", "手动").Checked {
		t.Fatal("tray did not update the default selector")
	}
	item("切换节点", "国内网站", "日本").Action()
	if !item("切换节点", "国内网站", "日本").Checked || item("切换节点", "默认出口", "日本").Checked ||
		!item("切换节点", "默认出口", "手动").Checked {
		t.Fatal("tray checkmarks should be independent for nodes in multiple groups")
	}
	settleUI(t, rt, world, 1)
	if overviewControlValue(t, world, "overview-group") != core.GroupName ||
		!strings.Contains(serialize(t, world, page, overviewPickID("手动")), `aria-pressed="true"`) {
		t.Fatal("tray changed the overview root or lost the default choice")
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
	if !item("代理模式", "直连").Checked || item("切换节点").Disabled || !item("切换节点", "国内网站", "日本").Checked {
		t.Fatal("direct mode should permit preselection in the tray")
	}
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	item("代理模式", "全局").Action()
	item("切换节点", "GLOBAL", "默认出口").Action()
	if s.Store.SettingsSnapshot().GroupSelections[core.GlobalModeGroup] != core.GroupName || !item("切换节点", "GLOBAL", "默认出口").Checked {
		t.Fatal("global mode did not select the underlying default group")
	}
	item("切换节点", "GLOBAL", "美国").Action()
	if !item("代理模式", "全局").Checked || !item("切换节点", "GLOBAL", "美国").Checked {
		t.Fatal("global mode did not update without a window")
	}
	item("代理模式", "规则").Action()
	settings := s.Store.SettingsSnapshot()
	if settings.Mode != core.ModeRule || settings.GroupSelections[core.GlobalModeGroup] != "美国" ||
		settings.GroupSelections["国内网站"] != "日本" || !item("切换节点", "国内网站", "日本").Checked {
		t.Fatal("rule and global selections were not retained independently")
	}
	stale := item("切换节点", "国内网站", "香港")
	if err := s.Engine.EditSettings(func(settings *core.Settings) { settings.TestTimeout = 7000 }); err != nil {
		t.Fatal(err)
	}
	stale.Action()
	if !strings.Contains(s.TrayError, "配置已更新") || s.Store.SettingsSnapshot().GroupSelections["国内网站"] != "日本" {
		t.Fatal("tray replayed a selection after configuration change")
	}
}

func TestTrayLargeSelector(t *testing.T) {
	group := core.CoreProxy{Name: core.GroupName}
	for i := range 55 {
		group.All = append(group.All, fmt.Sprintf("节点 %d", i))
	}
	group.Now = group.All[37]
	d := &desktopApp{}
	checkMembers := func(items []systray.Item, current string) {
		t.Helper()
		if len(items) != len(group.All) {
			t.Fatalf("got %d of %d nodes", len(items), len(group.All))
		}
		for i, it := range items {
			if it.Label != group.All[i]+"   | -ms" || it.Checked != (group.All[i] == current) || it.Disabled || it.Action == nil || len(it.Submenu) != 0 {
				t.Fatalf("invalid menu member %d: %+v", i, it)
			}
		}
	}
	checkMembers(d.nodeMenu([]core.CoreProxy{group}, nil, 0)[0].Submenu, group.Now)

	other := core.CoreProxy{Name: "节点选择", All: group.All, Now: "已移除"}
	items := d.nodeMenu([]core.CoreProxy{group, other}, nil, 0)
	if len(items) != 2 || items[0].Label != "默认出口" || items[1].Label != "节点选择" || items[0].Disabled || items[1].Disabled {
		t.Fatal("expected separate submenus for both selectors")
	}
	checkMembers(items[0].Submenu, group.Now)
	checkMembers(items[1].Submenu, "")
}
