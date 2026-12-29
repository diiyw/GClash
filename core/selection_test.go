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

func TestAutomaticSelectionClosesPreviousMember(t *testing.T) {
	t.Setenv("GCLASH_NO_CORE", "")
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(store)
	defer engine.cancelLifecycle()
	// A connection opened through the mixed port is just as eligible as a
	// system proxy connection, even while system proxy and TUN are both off.
	var mu sync.Mutex
	group := CoreProxy{Type: "Fallback", Name: "Auto", Now: "A", All: []string{"A", "B", "C"}}
	var closed []string
	snapshots := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == "GET" && r.URL.Path == "/proxies":
			json.NewEncoder(w).Encode(map[string]any{"proxies": map[string]CoreProxy{"Auto": group}})
		case r.Method == "PUT" && r.URL.Path == "/proxies/Auto":
			var req CoreProxy
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Error(err)
			}
			if req.Name == "C" {
				http.Error(w, "rejected", http.StatusBadRequest)
				return
			}
			group.Now, group.Fixed = req.Name, req.Name
			w.WriteHeader(http.StatusNoContent)
		case r.Method == "DELETE" && r.URL.Path == "/proxies/Auto":
			group.Fixed = ""
			w.WriteHeader(http.StatusNoContent)
		case r.Method == "GET" && r.URL.Path == "/connections":
			snapshots++
			w.Write([]byte(`{"connections":[
				{"id":"old","metadata":{"type":"HTTP"},"chains":["A","Auto","Main"]},
				{"id":"other","metadata":{"type":"HTTP"},"chains":["Inner","A","Other"]},
				{"id":"new","metadata":{"type":"HTTP"},"chains":["B","Auto","Main"]},
				{"id":"direct","chains":["DIRECT"]}
			]}`))
		case r.Method == "DELETE" && strings.HasPrefix(r.URL.Path, "/connections/"):
			closed = append(closed, r.URL.Path)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	engine.client, err = NewClient(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	engine.proc = &process{exited: make(chan struct{})}
	pick := func(name string) CoreProxy {
		t.Helper()
		got, err := engine.PickGroup("Auto", name)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for i, action := range []struct{ member, fixed string }{{"A", "A"}, {"A", ""}, {"B", "B"}} {
		if pick(action.member).Fixed != action.fixed {
			t.Fatalf("wrong fixed member after action %d", i)
		}
		engine.background.Wait()
		mu.Lock()
		slices.Sort(closed)
		if snapshots != i+1 || !slices.Equal(closed, []string{"/connections/old", "/connections/other"}) {
			t.Errorf("step %d snapshots=%d, closed=%v", i, snapshots, closed)
		}
		closed = nil
		mu.Unlock()
	}
	if _, err := engine.PickGroup("Auto", "C"); err == nil || store.SettingsSnapshot().GroupSelections["Auto"] != "B" {
		t.Fatal("rejected change overwrote the preference")
	}
	if err := store.Update(func(s *State) error {
		s.Settings.DisableAutoClose = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	pick("A")
	engine.background.Wait()
	mu.Lock()
	defer mu.Unlock()
	if snapshots != 3 || len(closed) != 0 {
		t.Fatalf("snapshots=%d, closed=%v", snapshots, closed)
	}
}

func controllerForSelections(t *testing.T, handler http.HandlerFunc) *Engine {
	t.Helper()
	t.Setenv("GCLASH_NO_CORE", "")
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	e := NewEngine(store)
	e.client, err = NewClient(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	e.proc = &process{exited: make(chan struct{})}
	t.Cleanup(func() {
		e.cancelLifecycle()
		e.background.Wait()
		e.logs.Close()
	})
	return e
}

func TestGlobalDefaultExit(t *testing.T) {
	for _, tc := range []struct {
		name, current, saved, target             string
		rejectPatch, rejectPick, keepConnections bool
	}{
		{name: "visible group", current: "DIRECT", target: "自动"},
		{name: "reject builtin", current: "REJECT", target: "自动", keepConnections: true},
		{name: "preserve current member", current: "香港"},
		{name: "explicit direct", current: "DIRECT", saved: "DIRECT"},
		{name: "explicit reject", current: "REJECT", saved: "REJECT"},
		{name: "failed mode change", current: "DIRECT", rejectPatch: true},
		{name: "failed optional selection", current: "DIRECT", target: "自动", rejectPick: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var requests []string
			e := controllerForSelections(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				requests = append(requests, r.Method+" "+r.URL.Path)
				switch requests[len(requests)-1] {
				case "PATCH /configs":
					if tc.rejectPatch {
						http.Error(w, "rejected", 400)
						return
					}
				case "GET /proxies":
					json.NewEncoder(w).Encode(map[string]any{"proxies": map[string]CoreProxy{
						"GLOBAL": {Type: "Selector", Now: tc.current, All: []string{"DIRECT", "REJECT", "香港", "隐藏", "自动", "手动"}},
						"香港":     {Type: "Shadowsocks"},
						"隐藏":     {Type: "Selector", Hidden: true},
						"自动":     {Type: "URLTest"},
						"手动":     {Type: "Selector"},
					}})
					return
				case "PUT /proxies/GLOBAL":
					var pick CoreProxy
					if err := json.NewDecoder(r.Body).Decode(&pick); err != nil || pick.Name != tc.target {
						t.Errorf("target %q, err %v", pick.Name, err)
					}
					if tc.rejectPick {
						http.Error(w, "missing", 400)
						return
					}
				case "DELETE /connections":
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
				}
				w.WriteHeader(http.StatusNoContent)
			})
			s := DefaultSettings()
			s.GroupSelections = map[string]string{"手动": "香港"}
			s.rememberChoice(GlobalModeGroup, tc.saved)
			s.DisableAutoClose = tc.keepConnections
			if err := e.store.SetSettings(s); err != nil {
				t.Fatal(err)
			}
			err := e.SetMode(ModeGlobal)
			e.background.Wait()
			if (err != nil) != tc.rejectPatch {
				t.Fatalf("unexpected mode outcome: %v", err)
			}
			got := e.store.SettingsSnapshot()
			if (got.Mode == ModeGlobal) == tc.rejectPatch || got.GroupSelections[GlobalModeGroup] != tc.saved {
				t.Fatalf("unexpected mode or selection %s %v", got.Mode, got.GroupSelections)
			}
			want := []string{"PATCH /configs"}
			if !tc.rejectPatch {
				if tc.saved == "" {
					want = append(want, "GET /proxies")
				}
				if tc.target != "" {
					want = append(want, "PUT /proxies/GLOBAL")
				}
				if !tc.keepConnections {
					want = append(want, "DELETE /connections")
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(requests, want) {
				t.Fatalf("got %v, want %v", requests, want)
			}
		})
	}
	for _, typ := range []string{"Fallback", "LoadBalance", "Selector", "URLTest", "Socks5"} {
		proxies := map[string]CoreProxy{"GLOBAL": {Now: "DIRECT", All: []string{"DIRECT", "REJECT", "A", "B"}}, "B": {Type: typ}}
		want := "B"
		if typ == "Socks5" {
			want = "A"
		}
		if got := globalExitTarget(proxies); got != want {
			t.Errorf("type %s target %q, want %q", typ, got, want)
		}
	}
}

func TestPickDisplayedUsesCardPinAndRevision(t *testing.T) {
	var mu sync.Mutex
	var writes []string
	reads := 0
	card := CoreProxy{Name: "Auto", Type: "URLTest", All: []string{"A", "B"}, Now: "A"}
	live := card
	e := controllerForSelections(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /proxies/Auto":
			reads++
			json.NewEncoder(w).Encode(live)
		case "PUT /proxies/Auto":
			var body CoreProxy
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			live.Fixed = body.Name // health check keeps Now at A
			writes = append(writes, "pin "+body.Name)
			w.WriteHeader(204)
		case "DELETE /proxies/Auto":
			live.Fixed = ""
			writes = append(writes, "unpin")
			w.WriteHeader(204)
		case "GET /proxies":
			json.NewEncoder(w).Encode(map[string]any{"proxies": map[string]CoreProxy{"Auto": live}})
		case "GET /connections":
			w.Write([]byte(`{"connections":[]}`))
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	revision := e.ConfigRevision()
	var pinned CoreProxy
	for range 2 {
		got, err := e.PickDisplayed(card, "B", revision)
		if err != nil || got.Fixed != "B" || got.Now != "A" {
			t.Fatalf("displayed pin got %+v, err %v", got, err)
		}
		pinned = got
	}
	if got, err := e.PickDisplayed(pinned, "B", revision); err != nil || got.Fixed != "" {
		t.Fatalf("displayed unpin got %+v, err %v", got, err)
	}
	e.configRevision.Add(1)
	if _, err := e.PickDisplayed(card, "A", revision); err == nil {
		t.Fatal("accepted a card displayed before config reload")
	}
	e.appliedProfiles = []string{"different profile"}
	if _, err := e.PickDisplayed(card, "A", e.ConfigRevision()); err == nil {
		t.Fatal("accepted a card from a different subscription set")
	}
	e.background.Wait()
	mu.Lock()
	defer mu.Unlock()
	if reads != 3 || !slices.Equal(writes, []string{"pin B", "pin B", "unpin"}) || e.store.SettingsSnapshot().GroupSelections["Auto"] != "" {
		t.Fatalf("previous reads %d, writes %v, saved %#v", reads, writes, e.store.SettingsSnapshot().GroupSelections)
	}
}

func TestProfileSwitchAndProxyOffCloseConnections(t *testing.T) {
	var mu sync.Mutex
	closed := 0
	e := controllerForSelections(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.Method != http.MethodDelete || r.URL.Path != "/connections" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		closed++
		w.WriteHeader(204)
	})
	check := func(want int) {
		t.Helper()
		e.background.Wait()
		mu.Lock()
		defer mu.Unlock()
		if closed != want {
			t.Fatalf("closed %d times, want %d", closed, want)
		}
	}
	reload := func() {
		e.lifecycleMu.Lock()
		defer e.lifecycleMu.Unlock()
		e.restoreSelections(t.Context(), e.client, e.store.SettingsSnapshot())
	}
	reload()
	reload()
	check(0)
	// The temporary engine owns no system proxy, so both calls skip OS writes.
	if err := e.SetSystemProxy(false); err != nil {
		t.Fatal(err)
	}
	check(1)
	if err := e.store.Update(func(state *State) error {
		state.Settings.DisableAutoClose = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.SetSystemProxy(false); err != nil {
		t.Fatal(err)
	}
	check(1)
	if _, err := e.store.AddSubscription(Subscription{ID: "one", URL: "https://one.invalid"}); err != nil {
		t.Fatal(err)
	}
	reload()
	check(1)
	if err := e.store.ReplaceSubscriptionNodes("one", []Node{{Name: "new", Type: "http", Server: "127.0.0.1", Port: 1}}); err != nil {
		t.Fatal(err)
	}
	reload()
	reload()
	check(2)
	if err := e.store.SetSubscriptionEnabled("one", false); err != nil {
		t.Fatal(err)
	}
	reload()
	check(3)
}

func TestPendingSubscriptionKeepsDisplayedChoices(t *testing.T) {
	card := CoreProxy{Name: "Main", Type: "Selector", All: []string{"A", "B"}, Now: "A"}
	e := controllerForSelections(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/proxies/Main" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	if err := e.store.Update(func(s *State) error {
		s.Settings.DisableAutoClose, s.Settings.DisableAutoFollow = true, true
		s.Settings.UIState = map[string]string{"overviewGroup": "Main"}
		s.Settings.rememberChoice("Main", "A")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	e.appliedProfiles = e.store.ActiveProfiles()
	id, err := e.store.AddSubscription(Subscription{URL: "https://new.invalid"})
	if err != nil {
		t.Fatal(err)
	}
	if err := e.store.SetSubscriptionError(id, http.ErrHandlerTimeout); err != nil {
		t.Fatal(err)
	}
	if _, err := e.PickDisplayed(card, "B", e.ConfigRevision()); err != nil {
		t.Fatalf("pending subscription blocked the current route: %v", err)
	}
	check := func(want string) {
		t.Helper()
		s := e.store.SettingsSnapshot()
		if s.GroupSelections["Main"] != want || (s.UIState["overviewGroup"] == "Main") != (want != "") {
			t.Fatalf("wrong preference set %v, %v", s.GroupSelections, s.UIState)
		}
	}
	check("B")
	if err := e.store.ReplaceSubscriptionNodes(id, []Node{{Name: "C", Type: "http", Server: "127.0.0.1", Port: 1}}); err != nil {
		t.Fatal(err)
	}
	check("")
	if err := e.SelectDisplayed(card, "A", e.ConfigRevision()); err == nil {
		t.Fatal("previous tray entry still active after first download")
	}
	if err := e.store.SetSubscriptionEnabled(id, false); err != nil {
		t.Fatal(err)
	}
	check("B")
}

func TestSwitchWhilePickingSkipsStaleParent(t *testing.T) {
	for _, changeOn := range []string{"PUT /proxies/Child", "GET /rules"} {
		t.Run(changeOn, func(t *testing.T) {
			child := CoreProxy{Name: "Child", Type: "Selector", All: []string{"A", "B"}, Now: "A"}
			parent := CoreProxy{Name: GroupName, Type: "Selector", All: []string{"A", "Child"}, Now: "A"}
			var e *Engine
			e = controllerForSelections(t, func(w http.ResponseWriter, r *http.Request) {
				key := r.Method + " " + r.URL.Path
				if key == changeOn {
					if err := e.store.SetSubscriptionEnabled("old", false); err != nil {
						t.Error(err)
					}
				}
				switch key {
				case "PUT /proxies/Child":
					w.WriteHeader(http.StatusNoContent)
				case "GET /proxies":
					json.NewEncoder(w).Encode(map[string]any{"proxies": map[string]CoreProxy{GroupName: parent, "Child": child}})
				case "GET /rules":
					w.Write([]byte(`{"rules":[{"type":"Match","proxy":"GCLASH"}]}`))
				default:
					t.Errorf("stale request reached parent %s", key)
					http.NotFound(w, r)
				}
			})
			if err := e.store.Update(func(s *State) error {
				s.Settings.DisableAutoClose = true
				s.Subscriptions = []Subscription{{ID: "old", Enabled: true}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := e.PickDisplayed(child, "B", e.ConfigRevision()); err != nil {
				t.Fatalf("child was already accepted by the core: %v", err)
			}
			if s, ids := e.store.SelectionSnapshot(); len(ids) != 0 || len(s.GroupSelections) != 0 || s.Selected != GroupName {
				t.Fatalf("stale pick leaked into new profile: %v %v %q", ids, s.GroupSelections, s.Selected)
			}
		})
	}
}
