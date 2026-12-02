package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gclash/core"
	htmlui "github.com/onix-engine/onix/ui/html"
)

// fakeRateCore serves the subset of mihomo's REST API that Apply and
// RefreshStats use. Each /connections answer advances the byte counters, so
// a real engine emits timestamped upload/download samples.
func fakeRateCore(t *testing.T) *httptest.Server {
	var requests atomic.Int64
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/version":
			_, _ = w.Write([]byte(`{"version":"v9.9.9"}`))
		case "/configs":
			_, _ = w.Write([]byte(`{"mode":"rule","mixed-port":7890,"tun":{"enable":false}}`))
		case "/proxies":
			_, _ = w.Write([]byte(`{"proxies":{}}`))
		case "/connections":
			n := requests.Add(1)
			_, _ = fmt.Fprintf(w, `{"uploadTotal":%d,"downloadTotal":%d,"connections":[]}`, n*23000, n*47000)
		case "/memory":
			_, _ = w.Write([]byte(`{"inuse":0,"oslimit":0}` + "\n"))
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
				<-r.Context().Done()
			}
		case "/logs":
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
				<-r.Context().Done()
			}
		default:
			http.NotFound(w, r)
		}
	}))
}

func TestSidebarRateCurvesUpdateLive(t *testing.T) {
	server := fakeRateCore(t)
	defer server.Close()
	defer server.CloseClientConnections()
	home := t.TempDir()
	t.Setenv("GCLASH_HOME", home)
	t.Setenv("GCLASH_NO_CORE", "")
	t.Setenv("GCLASH_NO_AUTO_INSTALL", "0")
	settings := core.DefaultSettings()
	settings.Controller = strings.TrimPrefix(server.URL, "http://")
	store, err := core.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	// A tiny stand-in core keeps ProcessAlive true while the in-process
	// httptest server answers the control API the engine polls.
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = \"-v\" ]; then\n" +
		"  echo \"Mihomo Meta v9.9.9 linux amd64 with go1.24.0\"\n" +
		"  exit 0\n" +
		"fi\n" +
		"trap 'exit 0' TERM INT\n" +
		"while true; do sleep 1; done\n"
	path := home + "/mihomo"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv(core.CoreBinaryEnv, path)
	world, page, rt := openUI(t)
	surface, _ := world.Get[htmlui.Surface](page)
	var firstRevision uint64
	sawCurve, updated := false, false
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(150 * time.Millisecond)
		if err := rt.Update(1.0 / 60); err != nil {
			t.Fatal(err)
		}
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
		curve := serialize(t, world, page, "rate-curve")
		if !strings.Contains(curve, `src="gclash:sidebar-rates"`) || strings.Contains(curve, "hidden=") {
			continue
		}
		texture, ok := surface.Images.Provider.ResolveHTMLImage("gclash:sidebar-rates", 160, 54)
		if !ok || texture == nil || !texture.Valid() {
			t.Fatal("visible sidebar curve has no valid texture")
		}
		revision := texture.ContentRevision()
		if sawCurve && revision != firstRevision {
			updated = true
			break
		}
		sawCurve, firstRevision = true, revision
	}
	if !updated {
		t.Fatal("sidebar curve never received a second frame")
	}
	markup := serialize(t, world, page, "rate-lines")
	if !strings.Contains(markup, `id="rate-empty" hidden=""`) && !strings.Contains(markup, `hidden="" id="rate-empty"`) {
		t.Fatalf("waiting hint still covers the curves: %s", markup)
	}
	if status := serialize(t, world, page, "status-text"); !strings.Contains(status, "运行中") {
		t.Fatalf("the engine never reported running: %s", status)
	}
}
