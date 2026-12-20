package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"gclash/internal/desktop"
)

func TestDesktopKeepsEngineAcrossWindows(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GCLASH_HOME", home)
	t.Setenv("GCLASH_NO_CORE", "1")
	shutdown, err := desktop.Start(true, func() {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if shutdown != nil {
			_ = shutdown()
		}
	})
	session, err := desktop.Attach()
	if err != nil {
		t.Fatal(err)
	}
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
	err = shutdown()
	shutdown = nil
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Engine.Apply(); !errors.Is(err, context.Canceled) {
		t.Fatalf("engine still available after quit: %v", err)
	}
}
