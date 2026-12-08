package core

import (
	"fmt"
	"slices"
	"testing"
)

func TestDefaultSystemProxyBypass(t *testing.T) {
	defaults := DefaultSettings().ProxyBypassEntries()
	for _, goos := range []string{"linux", "darwin", "windows"} {
		t.Run(goos, func(t *testing.T) {
			patterns := systemProxyBypassForOS(goos, defaults)
			want := defaults
			if goos == "windows" {
				want = []string{"127.*", "[::1]", "192.168.*", "10.*"}
				for secondOctet := 16; secondOctet <= 31; secondOctet++ {
					want = append(want, fmt.Sprintf("172.%d.*", secondOctet))
				}
				want = append(want, "169.254.*", "localhost", "*.localhost", "*.local")
			}
			if !slices.Equal(patterns, want) {
				t.Fatalf("bypass patterns = %v, want %v", patterns, want)
			}
		})
	}
}

func TestSystemProxyBypassLegacyAndExplicitEmpty(t *testing.T) {
	t.Setenv("GCLASH_NO_CORE", "1")
	dir := t.TempDir()
	store, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	settings := store.Snapshot().Settings
	settings.SystemProxyBypass = "intranet, localhost"
	if err := store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	entries := store.Snapshot().Settings.ProxyBypassEntries()
	if !slices.Contains(entries, "intranet") || !slices.Contains(entries, "*.local") ||
		len(entries) != len(DefaultSettings().ProxyBypassEntries())+1 {
		t.Fatalf("legacy additional addresses did not merge with defaults: %v", entries)
	}
	engine := NewEngine(store)
	t.Cleanup(func() { _ = engine.Shutdown() })
	if err := engine.SetSystemProxyOptions(settings.MixedPort, settings.AllowLan, ""); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.Snapshot().Settings.ProxyBypassEntries(); len(got) != 0 {
		t.Fatalf("cleared bypass list restored addresses on reopen: %v", got)
	}
}
