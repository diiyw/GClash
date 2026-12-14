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
