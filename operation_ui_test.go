package main

import (
	"strings"
	"testing"
	"time"

	"gclash/internal/desktop"

	"github.com/onix-engine/onix"
	"github.com/onix-engine/onix/ecs"
	"github.com/onix-engine/onix/module"
	"github.com/onix-engine/onix/scene"
	htmlui "github.com/onix-engine/onix/ui/html"
)

func waitForSettingsSave(t *testing.T, rt *module.Runtime, world *ecs.World, page ecs.Entity) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		settleUI(t, rt, world, 1)
		if _, visible := boundsOf(world, page, "operation-dialog"); !visible {
			if !strings.Contains(serialize(t, world, page, "set-status"), "设置已保存并应用") {
				t.Fatal("save completed without confirmation")
			}
			return
		}
	}
	t.Fatal(serialize(t, world, page, "operation-dialog"))
}

func TestCheckListAndOperationFeedback(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, rt := openUI(t)
	event := func(id string, kind htmlui.EventKind, value string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: kind, Value: value}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
	}
	click := func(id string) { t.Helper(); event(id, htmlui.EventClick, "") }
	expect := func(id, text string) {
		t.Helper()
		if got := serialize(t, world, page, id); !strings.Contains(got, text) {
			t.Fatalf("missing %q in %s", text, got)
		}
	}
	visible := func(id string, want bool) {
		t.Helper()
		if _, ok := boundsOf(world, page, id); ok != want {
			t.Fatalf("%s visibility = %v", id, ok)
		}
	}
	click("open-checks")
	expect("check-ip-label", "IPQuery")
	expect("check-summary", "等待检测")
	for _, name := range []string{"Google", "GitHub", "YouTube Premium", "Netflix", "ChatGPT"} {
		expect("check-list", name)
	}
	visible("tools-actions", false)
	for _, width := range []float32{1100, 480} {
		world.InsertResource(scene.ViewportSize{Width: width, Height: 720})
		settleUI(t, rt, world, 1)
		var bottom float32
		for _, id := range []string{"check-ip", "check-start", "check-toggle-1", "check-toggle-2", "check-toggle-3", "check-toggle-4", "check-toggle-5", "check-note"} {
			b, ok := boundsOf(world, page, id)
			if !ok || b.Width < 20 || b.Height < 12 || b.Y < bottom || b.X < 0 || b.X+b.Width > width+1 || b.Y+b.Height > 720 {
				t.Fatalf("check layout at width %.0f: %s %+v after %g", width, id, b, bottom)
			}
			bottom = b.Y + b.Height
		}
	}
	click("check-start")
	expect("check-start", "检测中")
	expect("check-start", "disabled")
	settleUI(t, rt, world, 2)
	expect("check-summary", "请先启动内核")
	expect("check-start", "重新检测")
	click("tools-close")
	click("nav-settings")
	click("settings-tab-core")
	click("core-restart")
	expect("operation-title", "正在重启内核")
	expect("operation-icon", "sub-refreshing")
	visible("operation-dialog", true)
	click("set-save")
	expect("operation-title", "正在重启内核")
	settleUI(t, rt, world, 3)
	expect("operation-title", "重启内核失败")
	expect("operation-info", "内核已禁用")
	visible("operation-retry", true)
	click("operation-retry")
	expect("operation-title", "正在重启内核")
	settleUI(t, rt, world, 3)
	click("operation-close")
	visible("operation-dialog", false)
	click("settings-tab-network")
	event("set-controller", htmlui.EventInput, "http://[")
	event("set-port", htmlui.EventInput, "8211")
	click("set-save")
	expect("operation-title", "正在保存设置")
	settleUI(t, rt, world, 3)
	expect("operation-title", "设置未保存")
	expect("operation-icon", "result-error")
	click("operation-close")
	expect("settings-hint", "未保存")
	event("set-controller", htmlui.EventInput, "127.0.0.1:9090")
	click("set-save")
	settleUI(t, rt, world, 3)
	expect("operation-icon", "result-ok")
	waitForSettingsSave(t, rt, world, page)
	if saved := readState(t).Settings.MixedPort; saved != 8211 {
		t.Fatalf("lost draft after failure: %d", saved)
	}
}

func TestRestartFromTrayWithWindow(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	s, err := desktop.Start(true, func() {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Stop() })
	world, page, rt := openUI(t)
	d := &desktopApp{session: s, window: onix.NewApp()}
	defer d.window.Destroy()
	for _, entry := range d.menu(true) {
		if entry.Label != "重启内核" {
			continue
		}
		entry.Action()
		first := s.SettingsTask
		entry.Action()
		if first == nil || first != s.SettingsTask {
			t.Fatal("tray restart was not coalesced")
		}
		settleUI(t, rt, world, 1)
		if !strings.Contains(serialize(t, world, page, "operation-title"), "正在重启内核") {
			t.Fatal("tray operation has no progress dialog")
		}
		settleUI(t, rt, world, 4)
		if s.SettingsTask != nil || !strings.Contains(s.TrayError, "内核已禁用") || !strings.Contains(serialize(t, world, page, "operation-title"), "重启内核失败") {
			t.Fatal("restart error did not reach both window and tray")
		}
		return
	}
	t.Fatal("missing tray restart action")
}
