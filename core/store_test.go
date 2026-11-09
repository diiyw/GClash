package core

import "testing"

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
