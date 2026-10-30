package core

import (
	"testing"
	"time"
)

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
