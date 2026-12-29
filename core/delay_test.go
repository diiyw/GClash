package core

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMemberDelayURLAndRetry(t *testing.T) {
	const group = "父组 | 1"
	var mu sync.Mutex
	calls := map[string]int{}
	expected := "http://group.example/204"
	proxies := map[string]CoreProxy{
		group:  {Type: "Selector", All: []string{"A", "B", "C", "D", "Auto"}, TestURL: expected},
		"Auto": {Type: "URLTest", Fixed: "B", Now: "A", All: []string{"A", "B"}},
	}
	for _, member := range []string{"A", "B", "C", "D"} {
		proxies[member] = CoreProxy{Type: "Http"}
	}
	e := controllerForSelections(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != "GET" {
			t.Errorf("changed proxy in delay test: %s", r.Method)
		}
		if r.URL.Path == "/proxies" {
			json.NewEncoder(w).Encode(map[string]any{"proxies": proxies})
			return
		}
		if !strings.HasPrefix(r.URL.Path, "/proxies/") || !strings.HasSuffix(r.URL.Path, "/delay") {
			t.Errorf("unexpected endpoint %s", r.URL.Path)
		}
		q := r.URL.Query()
		if q.Get("url") != expected || q.Get("timeout") != "10000" {
			t.Errorf("unexpected query %v, want %s", q, expected)
		}
		name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/proxies/"), "/delay")
		calls[name]++
		switch name {
		case "A":
			if calls[name] == 1 {
				http.Error(w, "timeout", 504)
				return
			}
		case "B":
			http.Error(w, "failed", 503)
			return
		case "C":
			w.Write([]byte(`{"delay":0}`))
			return
		case "D":
			w.Write([]byte(`{"delay":10000}`))
			return
		}
		w.Write([]byte(`{"delay":17}`))
	})
	want := map[string]int{"A": 17, "B": DelayError, "C": DelayTimeout, "D": DelayTimeout, "Auto": 17}
	if results := e.TestGroup(group); !maps.Equal(results, want) {
		t.Errorf("delays %v, want %v", results, want)
	}
	mu.Lock()
	if !maps.Equal(calls, map[string]int{"A": 2, "B": 1, "C": 2, "D": 2, "Auto": 1}) {
		t.Errorf("calls %v", calls)
	}
	expected = "https://override.example/probe?a=b%20c"
	mu.Unlock()
	if err := e.store.Update(func(s *State) error {
		s.Settings.GroupTestURLs = map[string]string{group: expected}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if result := e.MeasureDelays(t.Context(), group, []string{"Auto", "Auto"}); result["Auto"] != 17 || len(result) != 1 {
		t.Fatal(result)
	}
	mu.Lock()
	if calls["Auto"] != 2 {
		t.Errorf("duplicate requested twice: %v", calls)
	}
	mu.Unlock()
	if u := DefaultSettings().DelayURL(CoreProxy{}); u != "http://cp.cloudflare.com/generate_204" {
		t.Fatalf("default URL %s", u)
	}
}

func TestDelayConcurrencyAndCancellation(t *testing.T) {
	names := make([]string, 30)
	for i := range names {
		names[i] = strconv.Itoa(i)
	}
	var active, peak atomic.Int32
	var mu sync.Mutex
	calls := map[string]int{}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		measureBatch(ctx, names, func(name string) int {
			mu.Lock()
			calls[name]++
			n := calls[name]
			mu.Unlock()
			if n == 1 {
				return DelayTimeout
			}
			current := active.Add(1)
			defer active.Add(-1)
			for before := peak.Load(); current > before && !peak.CompareAndSwap(before, current); before = peak.Load() {
			}
			if current == 20 {
				cancel()
			}
			<-ctx.Done()
			return DelayTimeout
		})
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("batch did not release retries or stop on cancellation")
	}
	if peak.Load() != 20 || active.Load() != 0 {
		t.Fatalf("peak=%d active=%d", peak.Load(), active.Load())
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.ContainsFunc(names, func(name string) bool { return calls[name] == 0 }) {
		t.Fatal("dispatched whole batch despite cancellation")
	}
}
