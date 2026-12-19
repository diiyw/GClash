package core

import "testing"

func TestNodeSnapshotOmitsPayloadsAndIsolatesSelections(t *testing.T) {
	store := &Store{state: State{
		Settings: Settings{GroupSelections: map[string]string{"group": "node"}, ExtraRules: []string{"MATCH,DIRECT"}},
		Nodes:    []Node{{Name: "node", Config: map[string]any{"password": "secret"}}},
		Subscriptions: []Subscription{{
			Enabled: true,
			Rules:   []string{"DOMAIN,example.com,DIRECT"},
			Groups:  []Group{{Name: "group", Proxies: []string{"node"}}},
		}},
	}}
	view := store.NodeSnapshot()
	if view.Nodes[0].Config != nil || view.Subscriptions[0].Rules != nil || view.Settings.ExtraRules != nil {
		t.Fatal("node snapshot retained proxy configuration or routing rules")
	}
	view.Nodes[0].Name = "edited"
	view.Settings.GroupSelections["group"] = "edited"
	view.Subscriptions[0].Groups[0].Proxies[0] = "edited"
	state := store.Snapshot()
	if state.Nodes[0].Name != "node" || state.Settings.GroupSelections["group"] != "node" || state.Subscriptions[0].Groups[0].Proxies[0] != "node" {
		t.Fatal("editing the node snapshot changed stored nodes or selectors")
	}
}

func TestStoreBackupRoundTrip(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.AddSubscription(Subscription{URL: "https://proxy.example.com/sub/abc.yaml"}); err != nil {
		t.Fatal(err)
	}
	exported, err := store.ExportJSON()
	if err != nil {
		t.Fatal(err)
	}
	if err := store.WriteBackup(); err != nil {
		t.Fatal(err)
	}
	other, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := other.ImportJSON(exported); err != nil {
		t.Fatal(err)
	}
	restored := other.Snapshot()
	if len(restored.Subscriptions) != 1 || restored.Subscriptions[0].URL != "https://proxy.example.com/sub/abc.yaml" {
		t.Fatalf("import did not restore the subscription: %#v", restored.Subscriptions)
	}
	if got := restored.Subscriptions[0].Name; got != "abc.yaml" {
		t.Fatalf("import lost the derived label: %q", got)
	}
	// A malformed document is rejected without touching the live state.
	if err := other.ImportJSON([]byte("{not json")); err == nil {
		t.Fatal("malformed backup was accepted")
	}
	if len(other.Snapshot().Subscriptions) != 1 {
		t.Fatal("a failed import changed the live state")
	}
}

func TestSubscriptionRefreshSnapshotAndRemoval(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	id, err := store.AddSubscription(Subscription{
		URL:     "https://example.com/list.yaml",
		Renames: map[string]string{"node": "custom"},
		Rules:   []string{"DOMAIN,old.example,DIRECT"},
		Groups:  []Group{{Name: "old"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	summary := store.SubscriptionSummaries()[0]
	if summary.Groups != nil || summary.Rules != nil || summary.Renames != nil || summary.ID != id {
		t.Fatal("subscription summary retained downloaded data or lost its ID")
	}
	target, ok := store.subscriptionForRefresh(id)
	if !ok || target.Renames["node"] != "custom" || target.Groups != nil || target.Rules != nil {
		t.Fatal("unexpected download snapshot")
	}
	target.Renames["node"] = "changed"
	doc := parsedSubscription{
		nodes: []Node{{ID: "one", Name: "custom", SubID: id, Config: map[string]any{"server": "test"}}},
		rules: []string{"DOMAIN,new.example,DIRECT"},
	}
	info := SubscriptionUserInfo{Upload: 1, Download: 2, Total: 10, Expire: 2000000000}
	if err := store.replaceSubscriptionDocument(id, doc, "new.yaml", &info); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	state := reopened.Snapshot()
	sub := state.Subscriptions[0]
	if len(state.Nodes) != 1 || sub.NodeCount != 1 || sub.Renames["node"] != "custom" || sub.Name != "new.yaml" || sub.FileName != sub.Name ||
		sub.Upload != 1 || sub.Download != 2 || sub.TrafficTotal != 10 || sub.ExpireAt.Unix() != info.Expire || len(sub.Rules) != 1 || sub.Rules[0] != doc.rules[0] {
		t.Fatal("saved subscription does not match the download")
	}
	if node, found := store.NodeByID("one"); !found || node.Config != nil {
		t.Fatal("node lookup returned credentials or missed the node")
	}
	if err := store.DeleteSubscription(id); err != nil {
		t.Fatal(err)
	}
	if err := store.replaceSubscriptionDocument(id, doc, "new.yaml", &info); err == nil {
		t.Fatal("late refresh restored a deleted subscription")
	}
	if nodes, subs := store.Counts(); nodes != 0 || subs != 0 {
		t.Fatal("deleted subscription still has nodes")
	}
}
