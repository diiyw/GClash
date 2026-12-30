package core

import (
	"slices"
	"testing"
)

func TestProxyViewRulesAndActivePath(t *testing.T) {
	state := State{Settings: DefaultSettings(), Groups: []Group{
		{Name: "Unused", Type: "select", Proxies: []string{"DIRECT"}},
		{Name: "AI", Type: "select", Proxies: []string{"DIRECT"}},
		{Name: "Main", Type: "select", Proxies: []string{"Hidden", "AI"}},
		{Name: "Hidden", Type: "url-test", Config: map[string]any{"hidden": true}, Proxies: []string{"AI", "Balance"}},
		{Name: "Balance", Type: "load-balance", Proxies: []string{"DIRECT", "REJECT"}},
	}}
	view := state.ProxyView(nil)
	usage := CountRuleTargets([]CoreRule{{Proxy: "AI"}, {Proxy: "AI"}, {Proxy: "Main", Type: "Match"}, {Proxy: "Balance"}, {Proxy: "Hidden"}})
	for preferred, want := range map[string]string{"": "Main", "AI": "AI", "Unused": "Main", "Balance": "Main", "Hidden": "Main"} {
		list, i := view.OverviewEntries(usage, preferred)
		if len(list) != 2 || list[i].Name != want {
			t.Errorf("preferred=%q got list %v index %d, want %s", preferred, list, i, want)
		}
	}
	usage.Match = "DIRECT"
	if list, i := view.OverviewEntries(usage, ""); list[i].Name != "AI" {
		t.Error("did not choose the most-referenced visible selector")
	}
	usage = CountRuleTargets([]CoreRule{{Proxy: GlobalModeGroup, Type: "Match"}})
	if list, _ := view.OverviewEntries(usage, ""); len(list) != 1 || list[0].Name != GlobalModeGroup {
		t.Error("rules can explicitly target GLOBAL")
	}
	usage = CountRuleTargets([]CoreRule{{Proxy: "DIRECT"}})
	if list, i := view.OverviewEntries(usage, ""); len(list) != 4 || list[i].Name != "Unused" {
		t.Fatalf("empty usable rule table should fall back to all selectable groups: %v", list)
	}
	state.MatchTarget = "Main"
	online := state.ProxyView(view.ByName)
	if list, i := online.OverviewEntries(usage, ""); list[i].Name != "Unused" {
		t.Errorf("a stale local MATCH displaced the first visible group %v", list)
	}
	if list, i := state.ProxyView(nil).OverviewEntries(RuleUsage{}, ""); list[i].Name != "Main" {
		t.Error("offline local MATCH was ignored")
	}
	root := view.ByName["Main"]
	for _, test := range []struct {
		current string
		want    []string
	}{
		{"AI", []string{"Main", "Hidden", "AI"}}, {"Balance", []string{"Main", "Hidden"}}, {"removed", []string{"Main", "Hidden"}}, {"Main", []string{"Main", "Hidden"}},
	} {
		child := view.ByName["Hidden"]
		child.Now, child.Fixed = test.current, "Balance"
		if test.current == "Main" {
			child.All = append(child.All, "Main")
		}
		view.ByName["Hidden"] = child
		var got []string
		for _, level := range view.Path(root) {
			got = append(got, level.Name)
		}
		if !slices.Equal(got, test.want) {
			t.Errorf("path=%v, want %v", got, test.want)
		}
	}
	view.Mode = ModeDirect
	if list, _ := view.OverviewEntries(usage, ""); len(list) != 0 {
		t.Error("direct mode offered a root selector")
	}
	if tray := view.TrayGroups(); len(tray) != 5 || tray[0].Name != "Unused" || tray[4].Name != GroupName {
		t.Fatalf("unexpected tray order: %v", tray)
	}
	view.Mode = ModeGlobal
	if tray := view.TrayGroups(); len(tray) != 1 || tray[0].Name != GlobalModeGroup {
		t.Fatalf("global mode leaked rule groups: %v", tray)
	}
}

func TestGlobalStartupLeavesBuiltinUnlessExplicit(t *testing.T) {
	if testing.Short() {
		t.Skip("starts mihomo")
	}
	t.Setenv(CoreBinaryEnv, coreBinary(t))
	t.Setenv("GCLASH_NO_CORE", "")
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(s *State) error {
		s.Settings.Controller = "127.0.0.1:" + itoa(freePort(t))
		s.Settings.MixedPort = freePort(t)
		s.Settings.Mode = ModeGlobal
		s.Groups = []Group{
			{Name: "Hidden", Type: "select", Config: map[string]any{"hidden": true}, Proxies: []string{"DIRECT"}},
			{Name: "Main", Type: "select", Proxies: []string{"DIRECT", "REJECT"}},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(store)
	defer engine.Shutdown()
	apply := func(want string) {
		t.Helper()
		if err := engine.Apply(); err != nil {
			t.Fatal(err)
		}
		if current := engine.LiveGroups()[GlobalModeGroup]; current.Now != want {
			t.Fatalf("GLOBAL = %+v, want %q", current, want)
		}
	}
	apply("Main")
	if store.SettingsSnapshot().GroupSelections[GlobalModeGroup] != "" {
		t.Fatal("automatic global exit was persisted")
	}
	if err := engine.SelectGroup(GlobalModeGroup, "DIRECT"); err != nil {
		t.Fatal(err)
	}
	apply("DIRECT")
	if err := engine.SetMode(ModeRule); err != nil {
		t.Fatal(err)
	}
	if err := engine.SetMode(ModeGlobal); err != nil {
		t.Fatal(err)
	}
	if got := engine.ActiveGroups()[GlobalModeGroup]; got != "DIRECT" {
		t.Fatalf("global direct was overridden: %q", got)
	}
}

func TestGlobalAndIncludeAllMemberOrder(t *testing.T) {
	if testing.Short() {
		t.Skip("starts mihomo")
	}
	t.Setenv(CoreBinaryEnv, coreBinary(t))
	t.Setenv("GCLASH_NO_CORE", "")
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(state *State) error {
		state.Settings.Controller = "127.0.0.1:" + itoa(freePort(t))
		state.Settings.MixedPort = freePort(t)
		state.Subscriptions = []Subscription{{ID: "first", Enabled: true}, {ID: "second", Enabled: true}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	const manual = "手动 / 100%|入口"
	replace := func(id string, names ...string) {
		t.Helper()
		nodes := make([]Node, 0, len(names))
		for _, name := range names {
			nodes = append(nodes, Node{Type: "http", Name: name, Server: "127.0.0.1", Port: 1})
		}
		var groups []Group
		if id == "first" {
			groups = []Group{{Name: manual, Type: "select", Proxies: slices.Clone(names)}, {Name: "All", Type: "select", Config: map[string]any{"include-all": true}}}
		}
		if err := store.ReplaceSubscriptionNodesWithGroups(id, nodes, groups, nil); err != nil {
			t.Fatal(err)
		}
	}
	replace("first", "Z", "A")
	replace("second", "B")
	engine := NewEngine(store)
	defer engine.Shutdown()
	check := func() {
		t.Helper()
		if err := engine.Apply(); err != nil {
			t.Fatal(err)
		}
		proxies := engine.LiveProxies()
		if got := proxies["GLOBAL"].All; !slices.Equal(got, []string{"DIRECT", "REJECT", "Z", "A", "B", manual, "All", GroupName}) {
			t.Errorf("GLOBAL lost document order %v", got)
		}
		if got := proxies["All"].All; !slices.Equal(got, []string{"A", "Z"}) {
			t.Errorf("include-all must stay within its subscription in mihomo order %v", got)
		}
		if got := proxies[GroupName].All; !slices.Equal(got, []string{"A", "B", "Z", manual, "All", "DIRECT"}) {
			t.Errorf("built-in selector order %v", got)
		}
		if got := proxies[manual].All; !slices.Equal(got, []string{"Z", "A"}) {
			t.Errorf("manual member order %v", got)
		}
	}
	check()
	group := engine.LiveProxies()[manual]
	if _, err := engine.PickDisplayed(group, "A", engine.ConfigRevision()); err != nil {
		t.Fatal(err)
	}
	if p, err := engine.Client().Proxy(t.Context(), manual); err != nil || p.Now != "A" {
		t.Fatalf("escaped group pick %+v err %v", p, err)
	}
	replace("first", "Z", "A")
	check()
	if current := engine.LiveProxies()[manual].Now; current != "A" {
		t.Errorf("reloading earlier profile changed selection to %q", current)
	}
}
