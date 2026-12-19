package core

import (
	"encoding/json"
	"strconv"
	"testing"
	"time"
)

func TestTrafficSniffedHost(t *testing.T) {
	var conn Connection
	if err := json.Unmarshal([]byte(`{"id":"one","metadata":{"host":"","sniffHost":"site.example","destinationIP":"203.0.113.1","destinationPort":"443"}}`), &conn); err != nil {
		t.Fatal(err)
	}
	store := NewTrafficStore()
	now := time.Now()
	store.Update(now, []Connection{conn})
	active := store.Snapshot(CoreStats{}, 0, 0).Active[0]
	if active.Address != "site.example:443" || active.Host != "site.example" || active.Destination != "203.0.113.1:443" {
		t.Fatalf("active connection lost its name or IP: %+v", active)
	}
	store.Update(now.Add(time.Second), nil)
	if got := store.Snapshot(CoreStats{}, 0, 0).History[0]; got.Address != active.Address || got.Host != active.Host {
		t.Fatalf("history lost sniffed name: %+v", got)
	}
	conn.Meta.SniffHost = ""
	conn.Meta.Host = "dns.example"
	if got := conn.Meta.Address(); got != "dns.example:443" {
		t.Fatalf("DNS name = %s", got)
	}
	conn.Meta.Host = ""
	conn.Meta.DestinationIP = "2001:db8::1"
	if got := conn.Meta.Address(); got != "[2001:db8::1]:443" {
		t.Fatalf("IP fallback = %s", got)
	}
}

func TestTrafficStoreBoundsOverlappingWindows(t *testing.T) {
	store := NewTrafficStore()
	now := time.Now()
	conns := make([]Connection, trafficCapacity*2)
	for i := range conns {
		conns[i].ID = strconv.Itoa(i)
	}
	for end := trafficCapacity; end <= len(conns); end += 100 {
		store.Update(now, conns[:end])
		if len(store.active) != trafficCapacity || len(store.order) != trafficCapacity {
			t.Fatalf("after %d connections: active=%d order=%d", end, len(store.active), len(store.order))
		}
		stats := store.Snapshot(CoreStats{}, 0, 0)
		if len(stats.History) != 0 {
			t.Fatal("a live connection was reported as closed")
		}
		for i, conn := range stats.Active {
			if conn.ID != conns[end-1-i].ID {
				t.Fatalf("wrong connection at %d: %q", i, conn.ID)
			}
		}
	}
	store.Update(now, nil)
	store.Update(now, conns[:2])
	store.Update(now, nil)
	history := store.Snapshot(CoreStats{}, 0, 0).History
	if len(history) != trafficCapacity || history[0].ID != "1" || history[1].ID != "0" || history[2].ID != conns[len(conns)-1].ID {
		t.Fatal("history did not retain the most recent closures in order")
	}
	store.ClearHistory()
	store.Update(now, conns[:1])
	store.Update(now, nil)
	if history := store.Snapshot(CoreStats{}, 0, 0).History; len(history) != 1 || history[0].ID != "0" {
		t.Fatal("history did not reset after clearing")
	}
}

func TestTrafficStoreConnectionRates(t *testing.T) {
	store := NewTrafficStore()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.Local)
	conn := Connection{ID: "one", Start: start, Upload: 100, Download: 500}
	store.Update(start, []Connection{conn})
	conn.Upload += 300
	conn.Download += 1500
	store.Update(start.Add(2*time.Second), []Connection{conn})

	stats := store.Snapshot(CoreStats{}, 0, 0)
	if len(stats.Active) != 1 {
		t.Fatalf("got %d active connections, want 1", len(stats.Active))
	}
	got := stats.Active[0]
	if got.UploadRate != 150 || got.DownloadRate != 750 {
		t.Fatalf("rates = %d/%d B/s, want 150/750 B/s", got.UploadRate, got.DownloadRate)
	}

	store.Update(start.Add(3*time.Second), nil)
	if len(stats.History) != 0 {
		t.Fatal("stale snapshot unexpectedly has history")
	}
	stats = store.Snapshot(CoreStats{}, 0, 0)
	if len(stats.History) != 1 || !stats.History[0].Closed {
		t.Fatalf("history = %#v, want one closed connection", stats.History)
	}
	if stats.History[0].UploadRate != 0 || stats.History[0].DownloadRate != 0 {
		t.Fatal("a closed connection must not report a live rate")
	}
}

func TestTrafficStoreCounterResetDoesNotProduceRate(t *testing.T) {
	store := NewTrafficStore()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.Local)
	conn := Connection{ID: "one", Start: start, Upload: 1000, Download: 1000}
	store.Update(start, []Connection{conn})
	store.Update(start.Add(time.Second), []Connection{conn})
	conn.Upload, conn.Download = 10, 10
	store.Update(start.Add(2*time.Second), []Connection{conn})

	got := store.Snapshot(CoreStats{}, 0, 0).Active[0]
	if got.UploadRate != 0 || got.DownloadRate != 0 {
		t.Fatalf("counter reset produced rates %d/%d, want 0/0", got.UploadRate, got.DownloadRate)
	}
}

func TestTrafficIntoReusesFilteredSnapshot(t *testing.T) {
	engine := &Engine{traffic: NewTrafficStore()}
	now := time.Now()
	engine.traffic.Update(now, []Connection{{ID: "a"}, {ID: "b"}, {ID: "c"}})
	engine.traffic.Update(now, []Connection{{ID: "b"}, {ID: "c"}})
	stats, rows := engine.TrafficInto(nil)
	if len(stats.Active) != 2 || len(stats.History) != 1 || rows[0].ID != "c" || rows[1].ID != "b" || rows[2].ID != "a" {
		t.Fatalf("unexpected snapshot: %+v", rows)
	}
	if cap(stats.Active) != len(stats.Active) {
		t.Fatal("appending an active connection could overwrite history")
	}
	// The UI may sort and compact a snapshot before handing it back.
	rows[0] = rows[2]
	clear(rows[1:])
	_, next := engine.TrafficInto(rows[:1])
	if &next[0] != &rows[0] || next[0].ID != "c" || next[2].ID != "a" {
		t.Fatalf("filtered snapshot not refilled in place: %+v", next)
	}
	engine.traffic.ClearHistory()
	_, active := engine.TrafficInto(next)
	if len(active) != 2 || next[2].ID != "" {
		t.Fatal("clearing history retained a connection in the buffer")
	}
	engine.traffic.SetEnabled(false)
	if _, empty := engine.TrafficInto(active); cap(empty) != 0 {
		t.Fatal("disabled recording retained snapshot storage")
	}
}
