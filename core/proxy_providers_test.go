package core

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestDynamicProxyGroupsAndProviderDelays(t *testing.T) {
	if testing.Short() {
		t.Skip("starts mihomo")
	}
	t.Setenv(CoreBinaryEnv, coreBinary(t))
	t.Setenv("GCLASH_NO_CORE", "")
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/nodes" {
			fmt.Fprintln(w, "proxies:\n  - {name: Remote, type: direct}")
			return
		}
		w.WriteHeader(204)
	}))
	defer endpoint.Close()
	if err := store.Update(func(s *State) error {
		s.Settings.Controller = "127.0.0.1:" + itoa(freePort(t))
		s.Settings.MixedPort = freePort(t)
		s.Settings.TestURL = endpoint.URL + "/204"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	sub := Subscription{ID: "profile", Name: "providers"}
	if _, err := store.AddSubscription(sub); err != nil {
		t.Fatal(err)
	}
	doc, err := parseSubscriptionDocument([]byte(fmt.Sprintf(`
proxy-providers:
  Foreign:
    type: http
    url: %s/nodes
    path: ./config.yaml
  Imported:
    type: file
    path: ./settings.json
  Local:
    type: inline
    payload:
      - {name: "A | local", type: direct}
      - {name: B, type: reject}
proxy-groups:
  - name: Main
    type: select
    proxies: [DIRECT, Nested, All]
  - name: Nested
    type: select
    use: [Local, Foreign]
  - name: All
    type: select
    include-all-providers: true
rules:
  - MATCH,Main
`, endpoint.URL)))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.replaceSubscriptionDocument(sub.ID, doc, "", nil); err != nil {
		t.Fatal(err)
	}
	store, err = Open(store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := BuildConfig(store.Snapshot())
	if err != nil || strings.Contains(cfg, "./config.yaml") || strings.Contains(cfg, "settings.json") || !strings.Contains(cfg, "MATCH,Main") {
		t.Fatalf("invalid provider config: %v\n%s", err, cfg)
	}
	if got := store.NodeSnapshot().ProxyGroups(); len(got) != 3 {
		t.Fatalf("snapshot lost provider-only groups %v", got)
	}
	engine := NewEngine(store)
	defer engine.Shutdown()
	if err := engine.Apply(); err != nil {
		t.Fatalf("start: %v\n%s", err, cfg)
	}
	providers, err := engine.ProxyProviders(t.Context())
	if err != nil || len(providers) != 2 {
		t.Fatalf("providers: %+v %v", providers, err)
	}
	foreign := subscriptionRuleProviderName(sub, "Foreign")
	found := false
	for _, p := range providers {
		if p.ID == foreign && p.Name == "Foreign" && p.Nodes == 1 && !p.Updated.IsZero() {
			found = true
		}
	}
	if !found {
		t.Fatalf("missing provider metadata %+v", providers)
	}
	for _, id := range []string{foreign, ""} {
		if err := engine.UpdateProxyProviders(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	views := engine.LiveProxies()
	nested := views["Nested"]
	if !slices.Equal(nested.All, []string{"A | local", "B", "Remote"}) || len(views["All"].All) != 3 {
		t.Fatalf("unexpected provider order: %+v, all=%v", nested, views["All"].All)
	}
	if member, ok := nested.ProviderMember("A | local", 0); !ok || member.Provider != subscriptionRuleProviderName(sub, "Local") {
		t.Fatalf("provider record not linked: %+v", nested)
	}
	if err := engine.SelectGroup("Nested", "Remote"); err != nil {
		t.Fatal(err)
	}
	if groups := engine.ActiveGroups(); groups["Main"] != "Nested" || groups["Nested"] != "Remote" {
		t.Fatalf("provider choice not followed: %v", groups)
	}
	selected := engine.LiveProxies()["Nested"]
	if member, ok := selected.ProviderMember(selected.Now, 0); !ok || store.NodeSnapshot().ProviderSubscription(member.Provider) != sub.ID {
		t.Fatalf("active provider lost its subscription: %+v", member)
	}
	if results := engine.TestGroup("Nested"); results["A | local"] <= 0 || results["B"] != DelayError || results["Remote"] <= 0 {
		t.Fatalf("provider delay results: %v", results)
	}
	if err := engine.Apply(); err != nil {
		t.Fatal(err)
	}
	if groups := engine.ActiveGroups(); groups["Main"] != "Nested" || groups["Nested"] != "Remote" {
		t.Fatalf("provider choice lost on reload: %v", groups)
	}
}

func TestProviderMemberOrderAndAmbiguity(t *testing.T) {
	proxies := map[string]CoreProxy{
		"A": {All: []string{"N", "N"}},
		"B": {All: []string{"N"}},
		"C": {All: []string{"N"}},
	}
	providers := map[string]providerInfo{
		"east": {Proxies: []ProviderMember{{Name: "N", Type: "Http"}}},
		"west": {Proxies: []ProviderMember{{Name: "N", Type: "Socks5"}}},
	}
	resolveProviderMembers(proxies, providers, []Group{
		{Name: "A", Config: map[string]any{"use": []string{"west", "east"}}},
		{Name: "B", Config: map[string]any{"use": []string{"west", "east"}, "exclude-type": "socks5"}},
	})
	for _, tc := range []struct {
		group string
		index int
		want  string
	}{{"A", 0, "west"}, {"A", 1, "east"}, {"B", 0, "east"}, {"C", 0, ""}} {
		node, ok := proxies[tc.group].ProviderMember("N", tc.index)
		if node.Provider != tc.want || ok != (tc.want != "") {
			t.Errorf("group %s occurrence %d returned %v, %v", tc.group, tc.index, node, ok)
		}
	}
}
