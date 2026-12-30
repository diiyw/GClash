package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gclash/core"
	"github.com/onix-engine/onix/ecs"
	"github.com/onix-engine/onix/input"
	"github.com/onix-engine/onix/module"
	"github.com/onix-engine/onix/scene"
	htmlui "github.com/onix-engine/onix/ui/html"
)

// fakeRateCore serves the subset of mihomo's REST API that Apply and
// RefreshStats use. Each /connections answer advances the byte counters, so
// a real engine emits timestamped upload/download samples.
func fakeRateCore(t *testing.T, connections []core.Connection) *httptest.Server {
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
			_ = json.NewEncoder(w).Encode(core.CoreStats{UploadTotal: n * 23000, DownloadTotal: n * 47000, Connections: connections})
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

func openRateUI(t *testing.T, connections []core.Connection) (*ecs.World, ecs.Entity, *module.Runtime) {
	t.Helper()
	server := fakeRateCore(t, connections)
	t.Cleanup(server.Close)
	t.Cleanup(server.CloseClientConnections)
	home := t.TempDir()
	t.Setenv("GCLASH_HOME", home)
	t.Setenv("GCLASH_NO_CORE", "")
	t.Setenv("GCLASH_NO_AUTO_INSTALL", "0")
	settings := core.DefaultSettings()
	settings.RecordTraffic = true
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
		"if [ \"$1\" = -t ]; then exit 0; fi\nif [ \"$1\" = \"-v\" ]; then\n" +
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
	return openUI(t)
}

func TestOverviewRateCurvesUpdateLive(t *testing.T) {
	world, page, rt := openRateUI(t, nil)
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
		if !strings.Contains(curve, `src="gclash:overview-rates"`) || strings.Contains(curve, "hidden=") {
			continue
		}
		texture, ok := surface.Images.Provider.ResolveHTMLImage("gclash:overview-rates", 560, 78)
		if !ok || texture == nil || !texture.Valid() {
			t.Fatal("visible overview curve has no valid texture")
		}
		revision := texture.ContentRevision()
		if sawCurve && revision != firstRevision {
			updated = true
			break
		}
		sawCurve, firstRevision = true, revision
	}
	if !updated {
		t.Fatal("overview curve never received a second frame")
	}
	markup := serialize(t, world, page, "rate-lines")
	if !strings.Contains(markup, `id="rate-empty" hidden=""`) && !strings.Contains(markup, `hidden="" id="rate-empty"`) {
		t.Fatalf("waiting hint still covers the curves: %s", markup)
	}
	if status := serialize(t, world, page, "status-text"); !strings.Contains(status, "运行中") {
		t.Fatalf("the engine never reported running: %s", status)
	}
}

func TestTrafficRowsStayMountedAcrossSamplesAndScrollWhilePaused(t *testing.T) {
	connections := make([]core.Connection, 500)
	for i := range connections {
		id := fmt.Sprintf("conn-%03d", i)
		connections[i] = core.Connection{ID: id, Meta: core.ConnectionMeta{Host: id + ".example", DestinationPort: "443"}}
	}
	connections[0].Meta = core.ConnectionMeta{Type: "Tun", SniffHost: "conn-000.example", DestinationIP: "203.0.113.45", DestinationPort: "443"}
	connections[0].Chains = []string{"日本", core.GroupName}
	world, page, rt := openRateUI(t, connections)
	click := func(id string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
	}
	click("nav-traffic")
	waitFor := func(condition func() bool) {
		t.Helper()
		deadline := time.Now().Add(6 * time.Second)
		for time.Now().Before(deadline) {
			settleUI(t, rt, world, 1)
			if condition() {
				return
			}
		}
		t.Fatalf("traffic page did not receive the expected sample: %s, %s", serialize(t, world, page, "traffic-count"), serialize(t, world, page, "traffic-hint"))
	}
	const newest = "traffic-info-conn-499"
	waitFor(func() bool {
		_, ok := htmlui.ControlByID(world, page, newest)
		return ok
	})
	rows := serialize(t, world, page, "traffic-list")
	if n := strings.Count(rows, "<tr"); n < 2 || n > 50 {
		t.Fatalf("mounted %d rows for 500 connections", n)
	}
	control, _ := htmlui.ControlByID(world, page, newest)
	if !htmlui.SetControlHover(world, control, true) {
		t.Fatal("could not hover the newest connection")
	}
	total := serialize(t, world, page, "traffic-up-total")
	waitFor(func() bool { return serialize(t, world, page, "traffic-up-total") != total })
	if hovered, _ := htmlui.ControlByID(world, page, newest); hovered != control {
		t.Fatal("a live traffic update replaced the hovered button")
	}
	click("traffic-pause")
	pane, _ := htmlui.NodeByID(world, page, "traffic-scroll")
	area, _ := pane.ScrollContainer()
	scroll, ok := world.Get[scene.UIScroll](area)
	if !ok || scroll.ContentSize.Y() != 500*33 {
		t.Fatalf("wrong scroll extent for 500 rows: %v", scroll.ContentSize)
	}
	if err := scene.SyncUIGlobalTransformSystem("").Run(world); err != nil {
		t.Fatal(err)
	}
	box, _ := pane.Bounds()
	in, _ := world.GetResource[*input.State]()
	in.MoveMouse(float64(box.X+10), float64(box.Y+10))
	in.ScrollMouse(0, -1000)
	if err := scene.UIScrollSystem("").Run(world); err != nil {
		t.Fatal(err)
	}
	in.EndFrame()
	settleUI(t, rt, world, 2)
	const oldest = "traffic-info-conn-000"
	if _, ok := htmlui.ControlByID(world, page, oldest); !ok {
		t.Fatal("the final connection is missing at the bottom of the paused list")
	}
	click(oldest)
	if details := serialize(t, world, page, "traffic-details"); !strings.Contains(details, "conn-000.example:443") || !strings.Contains(details, "203.0.113.45:443") || !strings.Contains(details, "日本 → 默认出口") {
		t.Fatalf("wrong connection after scrolling: %s", details)
	}
	click("traffic-dialog-close")
	longBody, _ := boundsOf(world, page, "traffic-list")
	search := func(query string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "traffic-search", Kind: htmlui.EventInput, Value: query}); err != nil {
			t.Fatal(err)
		}
		settleUI(t, rt, world, 2)
	}
	for _, tc := range []struct {
		query string
		rows  int
	}{{"gemini", 0}, {"conn-012", 1}, {"conn-000.example", 1}, {"203.0.113.45", 1}, {"默认出口", 1}, {"gclash", 1}} {
		search(tc.query)
		if rows := serialize(t, world, page, "traffic-list"); strings.Count(rows, "<tr") != tc.rows {
			t.Fatalf("search %q: expected %d rows, got %s", tc.query, tc.rows, rows)
		}
		area, _ := pane.ScrollContainer()
		in.ScrollMouse(0, -10)
		if err := scene.UIScrollSystem("").Run(world); err != nil {
			t.Fatal(err)
		}
		in.EndFrame()
		if s, ok := world.Get[scene.UIScroll](area); ok && (s.Vertical || s.Position.Y() != 0 || s.ContentSize.Y() > s.ViewportSize.Y()) {
			t.Fatalf("search %q still scrolls: offset %g, content %g, viewport %g, bar %t", tc.query, s.Position.Y(), s.ContentSize.Y(), s.ViewportSize.Y(), s.Vertical)
		}
	}
	body, _ := boundsOf(world, page, "traffic-list")
	if body.X != longBody.X || body.Width != longBody.Width || body.Y != box.Y {
		t.Fatalf("short result shifted under the header: body %+v, long body %+v, pane %+v", body, longBody, box)
	}
	search("")
	if _, ok := htmlui.ControlByID(world, page, newest); !ok {
		t.Fatal("clearing search did not restore the first connection")
	}
	area, _ = pane.ScrollContainer()
	if scroll, ok := world.Get[scene.UIScroll](area); !ok || !scroll.Vertical || scroll.ContentSize.Y() != 500*33 {
		t.Fatalf("clearing search did not restore the full scroll range: %v", scroll.ContentSize)
	}
}
