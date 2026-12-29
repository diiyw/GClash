package core

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRestoreAndRepairSelections(t *testing.T) {
	var mu sync.Mutex
	var writes []string
	e := controllerForSelections(t, func(w http.ResponseWriter, r *http.Request) {
		var member CoreProxy
		if err := json.NewDecoder(r.Body).Decode(&member); err != nil {
			t.Error(err)
		}
		mu.Lock()
		writes = append(writes, strings.TrimPrefix(r.URL.Path, "/proxies/")+"="+member.Name)
		mu.Unlock()
		w.WriteHeader(204)
	})
	settings := DefaultSettings()
	settings.Mode = ModeGlobal
	settings.GroupSelections = map[string]string{
		"manual": "A", "pinned": "B", "auto": "A", "missing": "B", "deleted": "B", "loading": "B", "late": "B", "empty": "B",
	}
	if err := e.store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	manual := CoreProxy{Type: "Selector", Now: "A", All: []string{"A", "B"}}
	first := map[string]CoreProxy{
		"manual":  manual,
		"pinned":  {Type: "URLTest", Now: "A", Fixed: "B", All: manual.All},
		"auto":    {Type: "Fallback", Now: "A", All: manual.All},
		"missing": {Type: "Selector", Now: "A", All: []string{"A"}},
		"loading": {Type: "Selector"},
		"empty":   {Type: "Selector"},
		"GLOBAL":  {Type: "Selector", Now: "DIRECT", All: []string{"DIRECT", "A", "manual"}},
	}
	pending := selectionRequests(settings)
	warned := map[string]bool{}
	e.restorePass(t.Context(), e.client, pending, warned, first, nil)
	if !maps.Equal(e.store.SettingsSnapshot().GroupSelections, settings.GroupSelections) {
		t.Fatal("pruned on first read")
	}
	second := maps.Clone(first)
	second["late"] = manual
	second["loading"] = first["missing"]
	e.restorePass(t.Context(), e.client, pending, warned, second, first)
	got := e.store.SettingsSnapshot()
	want := maps.Clone(settings.GroupSelections)
	delete(want, "deleted")
	want["missing"] = "A"
	if !maps.Equal(got.GroupSelections, want) {
		t.Errorf("got choices %v, want %v", got.GroupSelections, want)
	}
	mu.Lock()
	defer mu.Unlock()
	slices.Sort(writes)
	if !slices.Equal(writes, []string{"GLOBAL=manual", "auto=A", "late=B"}) {
		t.Fatalf("unexpected writes: %v", writes)
	}
}

func TestLateProviderCannotOverwritePick(t *testing.T) {
	for _, pick := range []bool{false, true} {
		t.Run(map[bool]string{false: "settle", true: "superseded"}[pick], func(t *testing.T) {
			var mu sync.Mutex
			var writes []string
			reads := 0
			e := controllerForSelections(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.Method {
				case "GET":
					reads++
					members := []string{"A"}
					if reads >= 3 {
						members = append(members, "B")
					}
					json.NewEncoder(w).Encode(map[string]any{"proxies": map[string]CoreProxy{
						"Auto": {Name: "Auto", Type: "Fallback", All: members, Now: "A"},
					}})
				case "PUT":
					var body CoreProxy
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					writes = append(writes, body.Name)
					w.WriteHeader(204)
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL)
				}
			})
			s := DefaultSettings()
			s.DisableAutoFollow, s.DisableAutoClose = true, true
			s.GroupSelections = map[string]string{"Auto": "B"}
			if err := e.store.SetSettings(s); err != nil {
				t.Fatal(err)
			}
			e.lifecycleMu.Lock()
			e.restoreSelections(e.lifecycle, e.client, s)
			e.lifecycleMu.Unlock()
			want := "B"
			if pick {
				want = "A"
				if err := e.SelectGroup("Auto", "A"); err != nil {
					t.Fatal(err)
				}
			}
			done := make(chan struct{})
			go func() { e.background.Wait(); close(done) }()
			select {
			case <-done:
			case <-time.After(4 * time.Second):
				t.Fatal("restoration failed to stop")
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(writes, []string{want}) || e.store.SettingsSnapshot().GroupSelections["Auto"] != want {
				t.Fatalf("writes = %v, saved = %v", writes, e.store.SettingsSnapshot().GroupSelections)
			}
		})
	}
}

func TestRestoreRejectionDoesNotBlockOtherGroups(t *testing.T) {
	var mu sync.Mutex
	var writes []string
	e := controllerForSelections(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		writes = append(writes, r.URL.Path)
		if r.URL.Path == "/proxies/bad" {
			http.Error(w, "missing", 400)
			return
		}
		w.WriteHeader(204)
	})
	pending := map[string]string{"bad": "B", "other": "B"}
	proxy := CoreProxy{Type: "Selector", Now: "A", All: []string{"A", "B"}}
	warned := map[string]bool{}
	e.restorePass(context.Background(), e.client, pending, warned, map[string]CoreProxy{"bad": proxy, "other": proxy}, nil)
	mu.Lock()
	defer mu.Unlock()
	if len(writes) != 2 || len(pending) != 1 || pending["bad"] != "B" || len(warned) != 1 || !warned["bad"] {
		t.Fatalf("writes %v, pending %v", writes, pending)
	}
}
