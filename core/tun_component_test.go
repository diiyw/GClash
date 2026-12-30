//go:build !windows

package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gclash/internal/tunhelper"
)

// Use a real child, an inherited descriptor and a controller stub without
// touching the host's network configuration or invoking the macOS dialog.
type fakeComponent struct {
	installed                bool
	installs, removes, opens int
	denied, failOpen         bool
	reject                   atomic.Bool
	initializing             atomic.Bool
	peer                     net.Conn
}

func componentEngine(t *testing.T, f *fakeComponent, requested bool) *Engine {
	t.Helper()
	t.Setenv("GCLASH_NO_CORE", "")
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(store.Dir(), "fake-core")
	script := `#!/bin/sh
[ "$1" = -t ] && exit 0
# The external stub can report ready before this script gets scheduled.
# The validated file may already have been renamed into place.
if grep -q 'file-descriptor: 3' "$4" 2>/dev/null || { [ ! -f "$4" ] && grep -q 'file-descriptor: 3' "$2/config.yaml"; }; then
    cat <&3 > "$2/inherited"
fi
exec sleep 60
`
	if err := os.WriteFile(binary, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	var disabled atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			fmt.Fprint(w, `{"version":"v1.19.33"}`)
		case "/proxies":
			fmt.Fprint(w, `{"proxies":{}}`)
		case "/configs":
			if r.Method == http.MethodPatch {
				disabled.Store(true)
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if f.initializing.Swap(false) {
				fmt.Fprint(w, `{"tun":{"enable":false,"file-descriptor":0}}`)
				return
			}
			fmt.Fprintf(w, `{"tun":{"enable":%t,"file-descriptor":3}}`, !disabled.Load() && !f.reject.Load())
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	settings := DefaultSettings()
	settings.CoreBinary, settings.Controller = binary, server.URL
	settings.Tun = requested
	settings.TunOptions = &TunOptions{AutoRoute: true, AutoDetectInterface: true, RouteExcludeAddress: []string{"192.168.0.0/16"}}
	if err := store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(store)
	engine.tunComponent = &tunComponent{
		installed: func() bool { return f.installed },
		ready:     func() bool { return f.installed },
		install: func(context.Context) error {
			f.installs++
			if f.denied {
				return context.Canceled
			}
			f.installed = true
			return nil
		},
		uninstall: func(context.Context) error {
			f.removes++
			if f.denied {
				return context.Canceled
			}
			f.installed = false
			return nil
		},
		open: func(_ context.Context, req tunhelper.Request) (*os.File, net.Conn, error) {
			f.opens++
			if !req.AutoRoute || len(req.Exclude) != 1 || req.Exclude[0].String() != "192.168.0.0/16" {
				t.Fatalf("invalid request: %+v", req)
			}
			if f.failOpen {
				return nil, nil, errors.New("utun unavailable")
			}
			disabled.Store(false)
			device, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprint(writer, "utun")
			writer.Close()
			parent, peer := net.Pipe()
			f.peer = peer
			t.Cleanup(func() { peer.Close() })
			return device, parent, nil
		},
	}
	t.Cleanup(func() { _ = engine.Shutdown() })
	if err := engine.Apply(); err != nil {
		t.Fatal(err)
	}
	return engine
}

func (f *fakeComponent) checkReleased(t *testing.T) {
	t.Helper()
	_ = f.peer.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := f.peer.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("component session has not been released: %v", err)
	}
}

func TestTunComponentFirstUseAndRemoval(t *testing.T) {
	f := &fakeComponent{denied: true}
	engine := componentEngine(t, f, false)
	pid := engine.proc.command.Process.Pid
	if err := engine.SetTunWithInstall(true); !errors.Is(err, context.Canceled) || engine.Snapshot().Tun || engine.store.SettingsSnapshot().Tun || engine.proc.command.Process.Pid != pid {
		t.Fatalf("cancelled authorization affected proxy: %v", err)
	}
	f.denied = false
	if err := engine.SetTunWithInstall(true); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool {
		data, _ := os.ReadFile(filepath.Join(engine.store.Dir(), "inherited"))
		return string(data) == "utun"
	})
	if !engine.Snapshot().Tun || !engine.store.SettingsSnapshot().Tun || f.installs != 2 {
		t.Fatal("first enable failed")
	}
	if err := engine.Apply(); err != nil || f.opens != 1 || !engine.Snapshot().Tun {
		t.Fatalf("a reload replaced the TUN session: %v", err)
	}
	pid = engine.proc.command.Process.Pid
	if err := engine.SetTunWithInstall(false); err != nil || engine.Snapshot().Tun || engine.proc.command.Process.Pid != pid {
		t.Fatalf("disabling TUN interrupted ordinary proxy: %v", err)
	}
	f.checkReleased(t)
	if err := engine.SetTunWithInstall(true); err != nil || f.installs != 2 || f.opens != 2 {
		t.Fatalf("second enable requested authorization: %v", err)
	}
	f.denied = true
	if err := engine.UninstallTunComponent(); !errors.Is(err, context.Canceled) || !engine.Snapshot().Tun {
		t.Fatalf("cancelled uninstall affected live TUN: %v", err)
	}
	f.denied = false
	if err := engine.UninstallTunComponent(); err != nil {
		t.Fatal(err)
	}
	f.checkReleased(t)
	if f.removes != 2 || engine.TunComponentStatus().Installed || engine.Snapshot().Tun || engine.store.SettingsSnapshot().Tun || strings.Contains(engine.Config(), "file-descriptor") || !engine.ProcessAlive() {
		t.Fatal("uninstall left stale TUN state")
	}
}

func TestTunComponentStartupAndFailures(t *testing.T) {
	t.Run("missing at startup", func(t *testing.T) {
		f := &fakeComponent{}
		engine := componentEngine(t, f, true)
		if f.installs != 0 || f.opens != 0 || engine.Snapshot().Tun || !engine.ProcessAlive() || strings.Contains(engine.Config(), "file-descriptor") {
			t.Fatal("startup prompted or requested a missing descriptor")
		}
	})
	t.Run("installed at startup", func(t *testing.T) {
		f := &fakeComponent{installed: true}
		f.initializing.Store(true)
		engine := componentEngine(t, f, true)
		if f.installs != 0 || f.opens != 1 || !engine.Snapshot().Tun {
			t.Fatal("did not restore TUN without prompting")
		}
		if err := engine.Shutdown(); err != nil {
			t.Fatal(err)
		}
		f.checkReleased(t)
	})
	t.Run("manual install and device failures", func(t *testing.T) {
		f := &fakeComponent{}
		engine := componentEngine(t, f, false)
		if err := engine.InstallTunComponent(); err != nil || f.installs != 1 || f.opens != 0 || engine.Snapshot().Tun {
			t.Fatalf("installation enabled TUN: %v", err)
		}
		for _, failOpen := range []bool{true, false} {
			f.failOpen = failOpen
			f.reject.Store(!failOpen)
			err := engine.SetTunWithInstall(true)
			if err == nil || engine.Snapshot().Tun || engine.store.SettingsSnapshot().Tun || !engine.ProcessAlive() || strings.Contains(engine.Config(), "file-descriptor") || f.installs != 1 {
				t.Fatalf("failed enable did not restore ordinary proxy (open=%v): %v", !failOpen, err)
			}
			if !failOpen {
				f.checkReleased(t)
			}
		}
	})
}
