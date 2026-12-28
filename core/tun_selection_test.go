package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestTunSelectGroupRollback(t *testing.T) {
	t.Setenv("GCLASH_NO_CORE", "")
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	settings := DefaultSettings()
	settings.Tun = true
	settings.Selected = "A"
	settings.GroupSelections = map[string]string{"节点选择": "A", GlobalModeGroup: "A"}
	if err := store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	rejectRoot := true
	var snapshots int
	var closed []string
	groups := map[string]CoreProxy{
		GroupName: {Name: GroupName, Type: "Selector", Now: "A", All: []string{"A", "B", "节点选择"}},
		"节点选择":    {Name: "节点选择", Now: "A", All: []string{"A", "B"}},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodGet && r.URL.Path == "/proxies" {
			json.NewEncoder(w).Encode(map[string]any{"proxies": groups})
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/rules" {
			w.Write([]byte(`{"rules":[{"type":"Match","proxy":"GCLASH"}]}`))
			return
		}
		if r.Method == http.MethodGet && r.URL.Path == "/connections" {
			snapshots++
			if rejectRoot || store.SettingsSnapshot().Selected != "节点选择" {
				t.Error("attempted connection cleanup before committing the switch")
			}
			w.Write([]byte(`{"connections":[
				{"id":"child","metadata":{"type":"Tun","network":"udp"},"chains":["A","节点选择","GCLASH"]},
				{"id":"root","metadata":{"type":"Socks5","inboundName":"GClash-TUN"},"chains":["A","GCLASH"]},
				{"id":"new","metadata":{"type":"Tun"},"chains":["B","节点选择","GCLASH"]},
				{"id":"direct","metadata":{"type":"Tun"},"chains":["DIRECT"]},
				{"id":"other","metadata":{"type":"Tun"},"chains":["A","GLOBAL"]},
				{"id":"mixed","metadata":{"type":"Socks5"},"chains":["A","GCLASH"]}
			]}`))
			return
		}
		if r.Method == http.MethodDelete {
			closed = append(closed, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		group := strings.TrimPrefix(r.URL.Path, "/proxies/")
		proxy, ok := groups[group]
		if !ok || r.Method != http.MethodPut {
			http.NotFound(w, r)
			return
		}
		var update CoreProxy
		if err := json.NewDecoder(r.Body).Decode(&update); err != nil {
			t.Error(err)
		}
		// A successful response alone does not prove a switch took effect.
		if group != GroupName || !rejectRoot {
			proxy.Now = update.Name
			groups[group] = proxy
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	engine := NewEngine(store)
	defer engine.cancelLifecycle()
	engine.client, err = NewClient(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	engine.proc = &process{exited: make(chan struct{})}
	engine.setTunActive(true)
	if engine.SelectGroup("节点选择", "B") == nil {
		t.Fatal("accepted a switch that the controller ignored")
	}
	if got := store.SettingsSnapshot(); got.Selected != "A" || got.GroupSelections["节点选择"] != "A" {
		t.Fatal("persisted rejected selection")
	}
	mu.Lock()
	if groups["节点选择"].Now != "A" {
		t.Error("child selector was not rolled back")
	}
	rejectRoot = false
	mu.Unlock()
	if err := engine.SelectGroup("节点选择", "B"); err != nil {
		t.Fatal(err)
	}
	// Re-selecting the same member must not interrupt any connections.
	if err := engine.SelectGroup("节点选择", "B"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	if snapshots != 1 || !slices.Equal(closed, []string{"/connections/child", "/connections/root"}) {
		t.Errorf("connection snapshots = %d, closed %v", snapshots, closed)
	}
	mu.Unlock()
	reopened, err := Open(store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	got := reopened.SettingsSnapshot()
	if got.Selected != "节点选择" || got.GroupSelections["节点选择"] != "B" || got.GroupSelections[GlobalModeGroup] != "A" {
		t.Fatal("did not persist TUN selectors independently from GLOBAL")
	}
	if got.TunGroup != "" {
		t.Fatal("persisted a TUN-specific choice")
	}
}

func TestTunSelectionMigration(t *testing.T) {
	for _, tc := range []struct {
		tun         bool
		group, want string
	}{
		{true, "节点选择", "节点选择"},
		{false, "节点选择", "A"},
		{true, GroupName, "A"},
		{true, "", "A"},
	} {
		store, err := Open(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		settings := DefaultSettings()
		settings.Tun, settings.TunGroup, settings.Selected = tc.tun, tc.group, "A"
		settings.UIState = map[string]string{"overviewGroup": "节点选择"}
		settings.GroupSelections = map[string]string{"节点选择": "B"}
		if err := store.SetSettings(settings); err != nil {
			t.Fatal(err)
		}
		got := store.SettingsSnapshot()
		if got.Selected != tc.want || got.TunGroup != "" || got.DisableAutoFollow {
			t.Fatalf("legacy settings %+v migrated to %+v", tc, got)
		}
	}
}
