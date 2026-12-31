package app

import (
	"slices"
	"testing"
	"time"

	"gclash/core"
)

func TestFilterMembersByNameTypeAndDelay(t *testing.T) {
	view := core.ProxyView{ByName: map[string]core.CoreProxy{"East": {Type: "URLTest"}}}
	for _, tc := range []struct {
		filter nodeFilter
		name   string
		delay  int
		want   bool
	}{
		{nodeFilter{Query: "HK"}, "hk 1", 0, true},
		{nodeFilter{Query: "HK", MatchCase: true}, "hk 1", 0, false},
		{nodeFilter{Query: "hk", WholeWord: true}, "HK2", 0, false},
		{nodeFilter{Query: "hk", WholeWord: true}, "HK-2", 0, true},
		{nodeFilter{Query: "^香.*[0-9]$", Regex: true}, "香港 2", 0, true},
		{nodeFilter{Query: "TyPe=urlt"}, "East", 0, true},
		{nodeFilter{Query: "type=ss"}, "HK", 0, true},
		{nodeFilter{Query: "delay<200"}, "HK", 200, true},
		{nodeFilter{Query: "delay>200"}, "HK", 200, true},
		{nodeFilter{Query: "delay=200"}, "HK", 199, false},
		{nodeFilter{Query: "delay=timeout"}, "HK", 2999, false},
		{nodeFilter{Query: "delay=timeout"}, "HK", 3000, true},
		{nodeFilter{Query: "delay=timeout"}, "HK", core.DelayTimeout, true},
		{nodeFilter{Query: "delay=timeout"}, "HK", core.DelayError, false},
		{nodeFilter{Query: "delay=error"}, "HK", core.DelayError, true},
		{nodeFilter{Query: "delay<200"}, "HK", 0, false},
	} {
		match, err := tc.filter.compile(view, false)
		if err != nil || match == nil || match(&core.Node{Name: tc.name, Type: "ss", Delay: tc.delay}) != tc.want {
			t.Errorf("filter %+v on %q (%d), want %t, err %v", tc.filter, tc.name, tc.delay, tc.want, err)
		}
	}
}

func TestDelayScopeExpiryHistoryAndOrder(t *testing.T) {
	now := time.Now()
	node := &core.Node{Name: "N", ID: "n", Delay: 99, DelayAt: now.Add(-time.Minute), DelayGroup: "Saved"}
	m := Mod{settings: core.DefaultSettings(), testGroupName: "Main", testNodes: map[string]string{"N": "n"}}
	m.proxyView.ByName = map[string]core.CoreProxy{"N": {History: []core.DelayRecord{{Delay: 55}, {Delay: 41}}}}
	m.cacheDelays(map[string]int64{"N": 15}, now)
	check := func(group string, want int) {
		t.Helper()
		nodes := []*core.Node{node}
		m.applyDelays(group, nodes)
		if nodes[0].Delay != want || node.Delay != 99 {
			t.Errorf("%s delay %d, want %d, original %d", group, nodes[0].Delay, want, node.Delay)
		}
	}
	check("Main", 15)
	check("Saved", 99)
	check("Other", 41)
	if !m.nextDelayExpiry.Equal(node.DelayAt.Add(core.DelayTTL)) {
		t.Errorf("next expiry %v", m.nextDelayExpiry)
	}
	m.delays[delayKey{"Main", "n"}] = delayEntry{delay: 17, at: now.Add(-core.DelayTTL - time.Second)}
	check("Main", 41)
	m.proxyView.ByName["N"] = core.CoreProxy{History: []core.DelayRecord{{Delay: 0}}}
	check("Main", core.DelayError)
	m.proxyView.ByName["N"] = core.CoreProxy{History: []core.DelayRecord{{Delay: 10000}}}
	check("Main", core.DelayTimeout)
	m.testGroupName = ""
	m.cacheDelays(map[string]int64{"N": 24}, now)
	check("Saved", 24)
	check("Other", 24)
	if len(m.delays) != 1 {
		t.Errorf("expired entries retained: %v", m.delays)
	}

	m.testing = true
	nodes := []*core.Node{{Name: "unknown"}, {Name: "N", ID: "n"}, {Name: "error", Delay: core.DelayError}, {Name: "timeout", Delay: core.DelayTimeout}, {Name: "B", Delay: 80}, {Name: "A", Delay: 15}, {Name: "C", Delay: 80}}
	m.sortGroupNodes(nodes, 1)
	var got []string
	for _, n := range nodes {
		got = append(got, n.Name)
	}
	if !slices.Equal(got, []string{"A", "B", "C", "timeout", "error", "unknown", "N"}) {
		t.Fatalf("unexpected delay order %q", got)
	}
}

func TestPingKeepsPreviousRankUntilResult(t *testing.T) {
	m := Mod{testing: true, testGroupName: "Main", testNodes: map[string]string{"N": "n"}}
	target := &core.Node{Name: "N", ID: "n", Delay: 40}
	nodes := []*core.Node{{Name: "B", Delay: 80}, target, {Name: "A", Delay: 15}}
	m.sortGroupNodes(nodes, 1)
	if nodes[1] != target {
		t.Fatal("pending ping changed the node's position")
	}

	m.testing = false
	m.cacheDelays(map[string]int64{"N": 10}, time.Now())
	m.applyDelays("Main", nodes)
	m.sortGroupNodes(nodes, 1)
	if nodes[0].ID != target.ID {
		t.Fatal("new ping result did not move the node to first place")
	}
}

func TestDisplayRepeatedProviderMembers(t *testing.T) {
	group := core.CoreProxy{Name: "Main", Type: "Selector", All: []string{"N", "N", "unknown"}, ProviderMembers: map[string][]core.ProviderMember{
		"N": {{Name: "N", Provider: "east", Type: "Http", History: []core.DelayRecord{{Delay: 18}}}, {Name: "N", Provider: "west", Type: "Socks5", History: []core.DelayRecord{{Delay: 29}}}},
	}}
	state := core.State{
		Subscriptions: []core.Subscription{{ID: "disabled"}},
		Nodes:         []core.Node{{ID: "inactive", SubID: "disabled", Name: "N", Type: "ss"}, {ID: "manual", Name: "manual"}},
	}
	active := enabledNodesByName(state)
	if active["manual"] == nil || active["N"] != nil {
		t.Fatalf("incorrect static node identities: %v", active)
	}
	nodes := displayMembers(group, core.ProxyView{}, active)
	if len(nodes) != 3 || nodes[0].Delay != 18 || nodes[1].Delay != 29 || measurementKey(nodes[0]) == measurementKey(nodes[1]) || !unresolvedNode(nodes[2]) || canMeasure(nodes[2], false, false) {
		t.Fatalf("provider members %v", nodes)
	}
	if testableNode(nodes[0]) || !canMeasure(nodes[0], false, true) {
		t.Fatal("provider card enabled the wrong actions")
	}
}

func TestRefreshRejectsStaleRoutesAndAcceptsLateRules(t *testing.T) {
	t.Setenv("GCLASH_NO_CORE", "1")
	store, err := core.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	engine := core.NewEngine(store)
	defer engine.Shutdown()
	m := Mod{engine: engine}
	refresh := func(r proxyRefresh) {
		result := make(chan proxyRefresh, 1)
		result <- r
		m.groupCheck = result
		m.refreshGroupChoices()
	}
	proxies := map[string]core.CoreProxy{"Main": {Name: "Main", Type: "Selector", Now: "A", All: []string{"A", "B"}}}
	refresh(proxyRefresh{proxies: proxies})
	rev := engine.RoutingRevision()
	if rev == 0 || m.liveProxies["Main"].Now != "A" {
		t.Fatal("did not publish the new route")
	}
	refresh(proxyRefresh{revision: rev, proxies: proxies})
	if engine.RoutingRevision() != rev {
		t.Fatal("an unchanged snapshot triggered another refresh")
	}
	usage := core.CountRuleTargets([]core.CoreRule{{Type: "Match", Proxy: "Main"}})
	refresh(proxyRefresh{revision: rev, proxies: proxies, rules: &usage})
	if m.ruleUsage.Match != "Main" || engine.RoutingRevision() != rev {
		t.Fatal("late rules lost or invalidated the stable proxy table")
	}
	changed := map[string]core.CoreProxy{"Main": {Name: "Main", Type: "Selector", Now: "B", All: []string{"A", "B"}}}
	refresh(proxyRefresh{revision: rev, proxies: changed})
	refresh(proxyRefresh{revision: rev, proxies: proxies, rules: &core.RuleUsage{Match: "Old"}})
	if m.liveProxies["Main"].Now != "B" || m.ruleUsage.Match != "Main" {
		t.Fatal("late response replaced the latest selection")
	}
}

func TestRulePageWithOnlyCustomGlobal(t *testing.T) {
	state := core.State{
		Settings: core.DefaultSettings(),
		Nodes:    []core.Node{{ID: "one", Name: "A", Type: "http", Server: "127.0.0.1"}, {ID: "two", Name: "B", Type: "http", Server: "127.0.0.1"}},
		Groups:   []core.Group{{Name: core.GlobalModeGroup, Type: "select", Proxies: []string{"REJECT", "A"}}},
	}
	view := state.ProxyView(nil)
	groups := groupNodes(state, view)
	if len(groups) != 2 || groups[0].Proxy.Name != core.GlobalModeGroup || len(groups[0].Nodes) != 2 || groups[0].Nodes[0].Name != "REJECT" ||
		groups[1].Proxy.Name != core.GroupName || len(groups[1].Nodes) != 1 || groups[1].Nodes[0].Name != "B" {
		t.Fatalf("custom GLOBAL or manual imports missing: %+v", groups)
	}
	state.Groups = nil
	if groups := groupNodes(state, state.ProxyView(nil)); len(groups) != 1 || groups[0].Proxy.Name != core.GroupName {
		t.Fatalf("automatic GLOBAL duplicated manual nodes: %+v", groups)
	}
}
