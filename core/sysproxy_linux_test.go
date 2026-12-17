package core

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// Use a private, persistent GSettings backend. An in-memory backend would
// forget the proxy between successive gsettings invocations.
func isolatedProxy(t *testing.T) *Store {
	t.Helper()
	t.Setenv("GCLASH_NO_CORE", "")
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("GSETTINGS_BACKEND", "keyfile")
	if _, err := exec.LookPath("gsettings"); err != nil {
		t.Skip("gsettings unavailable")
	}
	if _, err := getGSettings(proxySchema, "mode"); err != nil {
		t.Skipf("GNOME proxy schema unavailable: %v", err)
	}
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	settings := store.SettingsSnapshot()
	settings.SystemProxy = true
	if err := store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	return store
}

func checkProxyMode(t *testing.T, want string) {
	t.Helper()
	if got, err := getGSettings(proxySchema, "mode"); err != nil || got != want {
		t.Fatalf("proxy mode = %q, %v, want %q", got, err, want)
	}
}

func TestShutdownReleasesSystemProxyBeforeCoreExit(t *testing.T) {
	store := isolatedProxy(t)
	engine := NewEngine(store)
	t.Cleanup(func() { _ = engine.Shutdown() })
	binary := filepath.Join(store.Dir(), "fake-core")
	script := `#!/bin/sh
trap 'gsettings get org.gnome.system.proxy mode > "$2/exit-mode"; exit 0' TERM
touch "$2/ready"
while true; do sleep 0.05; done
`
	if err := os.WriteFile(binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := engine.startCore(binary, filepath.Join(store.Dir(), "config.yaml")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, func() bool {
		_, err := os.Stat(filepath.Join(store.Dir(), "ready"))
		return err == nil
	})
	if err := engine.SetSystemProxy(true); err != nil {
		t.Fatal(err)
	}
	checkProxyMode(t, "manual")
	if err := engine.Shutdown(); err != nil {
		t.Fatal(err)
	}
	if mode, err := os.ReadFile(filepath.Join(store.Dir(), "exit-mode")); err != nil || string(mode) != "'none'\n" {
		t.Fatalf("mode at core exit = %q, %v", mode, err)
	}
	for _, schema := range proxySchemas {
		if host, err := getGSettings(schema, "host"); err != nil || host != "" {
			t.Fatalf("%s host = %q, %v", schema, host, err)
		}
	}
	if engine.Snapshot().SystemProxy || !store.SettingsSnapshot().SystemProxy {
		t.Fatal("shutdown must release the live proxy and keep the saved preference")
	}
	if err := engine.Shutdown(); err != nil {
		t.Fatal(err)
	}
}

func TestSystemProxyRecoveryBeforeCoreStarts(t *testing.T) {
	store := isolatedProxy(t)
	engine := NewEngine(store)
	if err := engine.applySystemProxy(store.SettingsSnapshot()); err != nil {
		t.Fatal(err)
	}
	checkProxyMode(t, "manual")
	// Simulate a crash without Shutdown. Even if the preference is on, the
	// previous listener is gone and the next core might never start.
	next := NewEngine(store)
	t.Cleanup(func() { _ = next.Shutdown() })
	checkProxyMode(t, "none")
	if next.Snapshot().SystemProxy || !store.SettingsSnapshot().SystemProxy {
		t.Fatal("startup did not separate the saved preference from the desktop proxy")
	}
}

func TestShutdownPreservesReplacementProxy(t *testing.T) {
	store := isolatedProxy(t)
	engine := NewEngine(store)
	if err := engine.applySystemProxy(store.SettingsSnapshot()); err != nil {
		t.Fatal(err)
	}
	if err := runGSettings("set", proxySchema+".http", "port", "8123"); err != nil {
		t.Fatal(err)
	}
	if err := engine.Shutdown(); err != nil {
		t.Fatal(err)
	}
	checkProxyMode(t, "manual")
	if port, err := getGSettings(proxySchema+".http", "port"); err != nil || port != "8123" {
		t.Fatalf("replacement proxy removed: %q, %v", port, err)
	}
	if host, err := getGSettings(proxySchema+".https", "host"); err != nil || host != "" {
		t.Fatalf("stale HTTPS proxy host = %q, %v", host, err)
	}
}

func TestFailedShutdownRetainsProxyRecord(t *testing.T) {
	store := isolatedProxy(t)
	engine := NewEngine(store)
	if err := engine.applySystemProxy(store.SettingsSnapshot()); err != nil {
		t.Fatal(err)
	}
	path := os.Getenv("PATH")
	t.Setenv("PATH", t.TempDir())
	if err := engine.Shutdown(); !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("shutdown error = %v", err)
	}
	saved := newSysProxyState(store.Path())
	saved.load()
	if !saved.installed.Enabled {
		t.Fatal("lost cleanup record on failure")
	}
	t.Setenv("PATH", path)
	if err := engine.Shutdown(); err != nil {
		t.Fatal(err)
	}
	checkProxyMode(t, "none")
}

func TestUnexpectedCoreExitReleasesSystemProxy(t *testing.T) {
	store := isolatedProxy(t)
	engine := NewEngine(store)
	t.Cleanup(func() { _ = engine.Shutdown() })
	binary := filepath.Join(store.Dir(), "fake-core")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := engine.startCore(binary, filepath.Join(store.Dir(), "config.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := engine.SetSystemProxy(true); err != nil {
		t.Fatal(err)
	}
	engine.mu.RLock()
	proc := engine.proc
	engine.mu.RUnlock()
	if err := proc.command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 3*time.Second, func() bool { return !engine.Snapshot().SystemProxy })
	checkProxyMode(t, "none")
}
