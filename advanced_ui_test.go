package main

import (
	"strings"
	"testing"
	"time"

	"gclash/core"
	"gclash/internal/desktop"
	htmlui "github.com/onix-engine/onix/ui/html"
	"golang.design/x/hotkey"
	"os"
	"runtime"
)

func TestAdvancedToolsUI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GCLASH_HOME", home)
	t.Setenv("GCLASH_NO_CORE", "1")
	store, err := core.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(s *core.State) error {
		s.Nodes = []core.Node{{ID: "a", Name: "A", Type: "http", Server: "localhost", Port: 8080}, {ID: "b", Name: "B", Type: "http", Server: "localhost", Port: 8081}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	world, page, rt := openUI(t)
	event := func(ev htmlui.Event) {
		t.Helper()
		ev.Entity = page
		if err := rt.HandleHTMLEvent(ev); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
	}
	click := func(id string) { t.Helper(); event(htmlui.Event{ID: id, Kind: htmlui.EventClick}) }
	change := func(id, value string) {
		t.Helper()
		event(htmlui.Event{ID: id, Kind: htmlui.EventChange, Value: value})
	}
	visible := func(id string) {
		t.Helper()
		if rect, ok := boundsOf(world, page, id); !ok || rect.Height <= 0 {
			t.Fatalf("%s missing %+v", id, rect)
		}
	}
	save := func(id string) {
		t.Helper()
		visible(id)
		click(id)
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			settleUI(t, rt, world, 1)
			if _, ok := boundsOf(world, page, "tools-save"); !ok {
				return
			}
		}
		t.Fatal(serialize(t, world, page, "tools-status"))
	}
	click("nav-nodes")
	visible("open-chain")
	click("open-chain")
	visible("chain-add")
	click("chain-add")
	change("chain-choice", "b")
	click("chain-add")
	visible("step-up-1")
	click("step-up-1")
	save("tools-save")
	if c := readState(t).Settings.Chain; !c.Enabled || len(c.Hops) != 2 || c.Hops[0].Key != "b" {
		t.Fatal(c)
	}
	click("open-chain")
	save("chain-stop")
	if readState(t).Settings.Chain.Enabled {
		t.Fatal("chain still active")
	}
	click("nav-settings")
	click("settings-tab-network")
	visible("open-pac")
	click("open-pac")
	visible("net-pac-script")
	change("net-mode", "1")
	change("net-guard", "1")
	change("net-host", "localhost")
	save("tools-save")
	click("open-ports")
	visible("net-socks")
	change("net-socks", "9998")
	save("tools-save")
	if n := readState(t).Settings.Network; !n.PAC || !n.Guard || n.Host != "localhost" || n.SOCKS != 9998 {
		t.Fatal(n)
	}
	click("settings-tab-general")
	click("open-dav")
	visible("dav-key")
	change("dav-url", "https://example.test/backups")
	change("dav-key", "example-passphrase")
	save("tools-save")
	if store.WebDAV().URL != "https://example.test/backups" {
		t.Fatal("missing WebDAV settings")
	}
	click("open-desktop")
	visible("desk-language")
	change("desk-language", "en")
	change("desk-accent", "jade")
	change("desk-speed", "1")
	save("tools-save")
	if d := readState(t).Settings.Desktop; d.Language != "en" || d.Accent != "jade" || !d.TraySpeed {
		t.Fatal(d)
	}
	if !strings.Contains(serialize(t, world, page, "nav-settings"), "Settings") {
		t.Fatal(serialize(t, world, page, "nav-settings"))
	}
	click("nav-traffic")
	visible("open-columns")
	click("open-columns")
	change("col-0", "process")
	change("col-3", "off")
	save("tools-save")
	if !strings.Contains(serialize(t, world, page, "traffic-head-host"), "Process") {
		t.Fatal(serialize(t, world, page, "traffic-head-host"))
	}
	if _, ok := boundsOf(world, page, "traffic-head-start"); ok {
		t.Fatal("hidden column still visible")
	}
}

func TestDesktopMenuAndKeys(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	s, err := desktop.Start(true, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Stop()
	if _, err := s.Engine.SaveSubscription(t.Context(), core.Subscription{Name: "test-profile", LocalYAML: "proxies: [{type: http, name: demo, server: localhost, port: 8080}]"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Engine.EditSettings(func(opts *core.Settings) { opts.Desktop = core.DesktopOptions{Language: "en", TraySpeed: true} }); err != nil {
		t.Fatal(err)
	}
	d := &desktopApp{session: s}
	d.keys.commands = make(chan hotkey.Key, 2)
	d.updateMenu()
	if !strings.Contains(d.tray.Menu[1].Label, "KiB/s") {
		t.Fatal("missing speed")
	}
	changed := false
	for _, item := range d.tray.Menu {
		if item.Label == "Profiles" && len(item.Submenu) > 0 {
			item.Submenu[0].Action()
			changed = !s.Store.NodeSnapshot().Subscriptions[0].Enabled
		}
	}
	if !changed {
		t.Fatal("tray did not toggle profile")
	}
	d.keys.commands <- hotkey.KeyP
	d.keys.commands <- hotkey.KeyM
	d.pollDesktop()
	d.pollDesktop()
	if !s.Engine.Snapshot().SystemProxy || s.Engine.Snapshot().Mode != core.ModeGlobal {
		t.Fatal("hotkey commands were not applied")
	}
	if d.tray.Menu[0].Label != "Show window" || !strings.Contains(d.tray.Menu[1].Label, "KiB/s") {
		t.Fatal("lost menu after periodic refresh")
	}
}

// Opt in only under an isolated virtual display, never grab desktop shortcuts
// from the developer's running session during ordinary tests.
func TestVirtualDisplayShortcuts(t *testing.T) {
	if runtime.GOOS != "linux" || os.Getenv("GCLASH_TEST_XVFB") != "1" {
		t.Skip("run under xvfb-run")
	}
	var keys shortcuts
	defer keys.close()
	for range 2 {
		if err := keys.configure(true); err != nil {
			t.Fatal(err)
		}
		if len(keys.bindings) != 4 {
			t.Fatal("incomplete registration")
		}
		if err := keys.configure(false); err != nil {
			t.Fatal(err)
		}
	}
}
