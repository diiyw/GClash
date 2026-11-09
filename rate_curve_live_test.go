package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"gclash/core"
	htmlui "github.com/onix-engine/onix/ui/html"
)

// fakeRateCore serves the subset of mihomo's REST API that Apply and
// RefreshStats use. Each /connections answer advances the byte counters, so
// a real engine emits timestamped upload/download samples.
func fakeRateCore(t *testing.T, requests *int) *httptest.Server {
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
			*requests++
			_, _ = w.Write([]byte(`{"uploadTotal":1024,"downloadTotal":2048,"connections":[]}`))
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
	requests := 0
	server := fakeRateCore(t, &requests)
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
	var markup string
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(150 * time.Millisecond)
		if err := rt.Update(1.0 / 60); err != nil {
			t.Fatal(err)
		}
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
		markup = serialize(t, world, page, "rate-lines")
		if strings.Contains(markup, "rate-segment up") && strings.Contains(markup, "rate-segment down") {
			break
		}
	}
	if !strings.Contains(markup, "rate-segment up") || !strings.Contains(markup, "rate-segment down") {
		t.Fatalf("live curves never rendered: %s", markup)
	}
	if !strings.Contains(markup, `id="rate-empty" hidden=""`) && !strings.Contains(markup, `hidden="" id="rate-empty"`) {
		t.Fatalf("waiting hint still covers the curves: %s", markup)
	}
	if status := serialize(t, world, page, "status-text"); !strings.Contains(status, "运行中") {
		t.Fatalf("the engine never reported running: %s", status)
	}
}
