//go:build linux || darwin

package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	htmlui "github.com/onix-engine/onix/ui/html"
)

func TestAutostartSetting(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GCLASH_HOME", home)
	t.Setenv("GCLASH_NO_CORE", "1")
	t.Setenv("XDG_CONFIG_HOME", home)
	t.Setenv("HOME", home)
	entry := filepath.Join(home, "autostart", "gclash.desktop")
	if runtime.GOOS == "darwin" {
		entry = filepath.Join(home, "Library", "LaunchAgents", "com.gclash.desktop.plist")
	}
	world, page, rt := openUI(t)
	click := func(id string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
	}
	check := func(value string) {
		t.Helper()
		if button := serialize(t, world, page, "set-autostart"); !strings.Contains(button, `aria-checked="`+value+`"`) {
			t.Fatalf("expected switch %s, got %s", value, button)
		}
	}
	click("nav-settings")
	check("false")
	click("set-autostart")
	check("true")
	if _, err := os.Stat(entry); err != nil {
		t.Fatal(err)
	}
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	world, page, rt = openUI(t)
	click("nav-settings")
	check("true")
	click("set-autostart")
	check("false")
	if _, err := os.Stat(entry); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("startup entry after disabling: %v", err)
	}

	// An inaccessible OS entry should show an error next to the switch.
	if err := os.Mkdir(entry, 0o700); err != nil {
		t.Fatal(err)
	}
	click("set-autostart")
	check("false")
	if got := serialize(t, world, page, "autostart-error"); strings.Contains(got, "hidden") || !strings.Contains(got, "无法设置开机启动") {
		t.Fatalf("missing error: %s", got)
	}
}
