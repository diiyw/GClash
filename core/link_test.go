package core

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseShadowsocksLink(t *testing.T) {
	payload := base64.StdEncoding.EncodeToString([]byte("aes-256-gcm:pw@example.com:8388"))
	node, err := ParseLink("ss://" + payload + "#%E9%A6%99%E6%B8%AF")
	if err != nil {
		t.Fatal(err)
	}
	if node.Name != "香港" || node.Type != "ss" || node.Server != "example.com" || node.Port != 8388 {
		t.Fatalf("unexpected node %#v", node)
	}
	if node.Config["cipher"] != "aes-256-gcm" || node.Config["password"] != "pw" {
		t.Fatalf("unexpected config %#v", node.Config)
	}
}

func TestParseVmessLinkOffersSubscriptionAdvice(t *testing.T) {
	body := base64.StdEncoding.EncodeToString([]byte(`{"v":"2","ps":"日本","add":"j.example.com","port":"443"}`))
	_, err := ParseLink("vmess://" + body)
	if err == nil {
		t.Fatal("vmess links are not parsed locally yet")
	}
	if !strings.Contains(err.Error(), "subscription") {
		t.Fatalf("unexpected error %v", err)
	}
}

func TestParseTrojanAndSocksLinks(t *testing.T) {
	trojan, err := ParseLink("trojan://secret@t.example.com:443?sni=t.example.com#%E5%8F%B0%E6%B9%BE")
	if err != nil {
		t.Fatal(err)
	}
	if trojan.Type != "trojan" || trojan.Config["password"] != "secret" || trojan.Config["sni"] != "t.example.com" {
		t.Fatalf("unexpected trojan %#v", trojan)
	}
	socks, err := ParseLink("socks5://user:pass@s.example.com:1080")
	if err != nil {
		t.Fatal(err)
	}
	if socks.Type != "socks5" || socks.Config["username"] != "user" || socks.Config["password"] != "pass" {
		t.Fatalf("unexpected socks %#v", socks)
	}
}

func TestParseSubscriptionBase64List(t *testing.T) {
	ss := base64.StdEncoding.EncodeToString([]byte("aes-256-gcm:pw@example.com:8388"))
	list := "ss://" + ss + "#A\n trojan://x@b.example.com:443#B\n\n# comment\n"
	nodes, err := ParseSubscription([]byte(base64.StdEncoding.EncodeToString([]byte(list))))
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 || nodes[0].Name != "A" || nodes[1].Name != "B" {
		t.Fatalf("unexpected nodes %#v", nodes)
	}
}

func TestParseSubscriptionYAML(t *testing.T) {
	body := `
proxies:
  - name: yaml-one
    type: socks5
    server: y.example.com
    port: 1080
    username: u
    password: p
`
	nodes, err := ParseSubscription([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 1 || nodes[0].Name != "yaml-one" || nodes[0].Port != 1080 {
		t.Fatalf("unexpected nodes %#v", nodes)
	}
	if nodes[0].Config["username"] != "u" {
		t.Fatalf("unexpected config %#v", nodes[0].Config)
	}
}

func TestParseLinkRejectsUnknownScheme(t *testing.T) {
	if _, err := ParseLink("wireguard://whatever"); err == nil {
		t.Fatal("unknown schemes must be rejected")
	}
}

func TestRefreshSubscriptionEndToEnd(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	ss := base64.StdEncoding.EncodeToString([]byte("aes-256-gcm:pw@example.com:8388"))
	body := "ss://" + ss + "#A\nss://" + ss + "#B\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() == "" {
			t.Error("subscription request has no user agent")
		}
		w.Write([]byte(base64.StdEncoding.EncodeToString([]byte(body))))
	}))
	defer server.Close()

	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	id, err := store.AddSubscription(Subscription{Name: "测试", URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(store)
	engine.Enabled = false
	if err := engine.Apply(); err != nil {
		t.Fatal(err)
	}
	nodes, err := engine.RefreshSubscription(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 {
		t.Fatalf("got %d nodes, want 2", len(nodes))
	}
	state := store.Snapshot()
	if len(state.Nodes) != 2 || state.Nodes[0].SubID != id {
		t.Fatalf("nodes were not stored: %#v", state.Nodes)
	}
	if state.Subscriptions[0].NodeCount != 2 || state.Subscriptions[0].UpdatedAt.IsZero() {
		t.Fatalf("subscription was not updated: %#v", state.Subscriptions[0])
	}
	// The provider names are kept verbatim so the UI cards show the real name.
	got := []string{state.Nodes[0].Name, state.Nodes[1].Name}
	sort.Strings(got)
	if got[0] != "A" || got[1] != "B" {
		t.Fatalf("node names were rewritten: %q", got)
	}

	// A failing refresh records the error without dropping the nodes.
	server.Close()
	if _, err := engine.RefreshSubscription(context.Background(), id); err == nil {
		t.Fatal("expected a refresh error")
	}
	state = store.Snapshot()
	if state.Subscriptions[0].LastError == "" || len(state.Nodes) != 2 {
		t.Fatalf("failure handling is wrong: %#v", state.Subscriptions[0])
	}
}

// TestNodeNamesAreNotPrefixed keeps provider names verbatim. Prefixing them
// with the subscription label pushed the real name out of the UI card and made
// the card look like it showed a link.
func TestNodeNamesAreNotPrefixed(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(subscriptionDocument))
	}))
	defer server.Close()
	// The names come from the fetch step; applying the config is exercised
	// elsewhere and would need a core binary.
	nodes, groups, err := FetchSubscriptionDocument(context.Background(),
		Subscription{ID: "s1", Name: "我的机场", URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) == 0 {
		t.Fatal("no nodes")
	}
	names := make(map[string]bool, len(nodes))
	for _, node := range nodes {
		if strings.HasPrefix(node.Name, "我的机场") {
			t.Fatalf("node name carries the subscription label: %q", node.Name)
		}
		names[node.Name] = true
	}
	if !names["Forward-香港"] || !names["Socks5-OpenAI"] {
		t.Fatalf("the provider names were changed: %v", names)
	}
	// Group members still match a real node after the fetch step. The fixture
	// also ships a group with a bogus member; that one is dropped from the
	// config, which is covered by TestSubscriptionKeepsGroups.
	for _, group := range groups {
		if group.Name == "空组" {
			continue
		}
		for _, member := range group.Proxies {
			if member == "DIRECT" {
				continue
			}
			if !names[member] {
				t.Fatalf("group %s points at an unknown %q", group.Name, member)
			}
		}
	}
}

// TestLegacyPrefixedNamesAreMigrated cleans up names written by older builds.
func TestLegacyPrefixedNamesAreMigrated(t *testing.T) {
	dir := t.TempDir()
	body := `{"settings":{"mixedPort":7890,"controller":"127.0.0.1:9090"},"subscriptions":[{"id":"s1","name":"Lan","url":"https://example.com/x.yaml","enabled":true}],"nodes":[{"id":"n1","name":"Lan · 香港-直连","type":"ss","server":"1.2.3.4","port":1,"subId":"s1"},{"id":"n2","name":"其他 · 日本","type":"ss","server":"5.6.7.8","port":2,"subId":"gone"}]}`
	if err := os.WriteFile(filepath.Join(dir, "gclash.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GCLASH_HOME", dir)
	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	state := store.Snapshot()
	if state.Nodes[0].Name != "香港-直连" {
		t.Fatalf("the legacy prefix was not removed: %q", state.Nodes[0].Name)
	}
	// A node whose subscription is gone is left alone: the prefix may be part
	// of the real name.
	if state.Nodes[1].Name != "其他 · 日本" {
		t.Fatalf("an unrelated name was rewritten: %q", state.Nodes[1].Name)
	}
}

// TestDuplicateNodeNamesStayUnique keeps mihomo startable when two
// subscriptions ship the same node name.
func TestDuplicateNodeNamesStayUnique(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	groups := []Group{{Name: "组", Type: "select", Proxies: []string{"香港"}}}
	first := []Node{{Name: "香港", Type: "ss", Server: "1.1.1.1", Port: 1}}
	second := []Node{{Name: "香港", Type: "ss", Server: "2.2.2.2", Port: 2}}
	if err := store.ReplaceSubscriptionNodesWithGroups("a", first, groups, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.ReplaceSubscriptionNodesWithGroups("b", second, nil, nil); err != nil {
		t.Fatal(err)
	}
	state := store.Snapshot()
	seen := map[string]bool{}
	for _, node := range state.Nodes {
		if seen[node.Name] {
			t.Fatalf("duplicate name %q survived", node.Name)
		}
		seen[node.Name] = true
	}
	if !seen["香港"] || !seen["香港 2"] {
		t.Fatalf("unexpected names: %v", seen)
	}
}

// TestDuplicateNameRenamesGroupMember keeps a subscription group pointing at
// the node it actually shipped after the deduplication suffix was applied.
func TestDuplicateNameRenamesGroupMember(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	first := []Node{{Name: "香港", Type: "ss", Server: "1.1.1.1", Port: 1}}
	if err := store.ReplaceSubscriptionNodesWithGroups("a", first, nil, nil); err != nil {
		t.Fatal(err)
	}
	second := []Node{{Name: "香港", Type: "ss", Server: "2.2.2.2", Port: 2}}
	groups := []Group{{Name: "组", Type: "select", Proxies: []string{"香港"}}}
	if err := store.ReplaceSubscriptionNodesWithGroups("b", second, groups, nil); err != nil {
		t.Fatal(err)
	}
	state := store.Snapshot()
	for _, sub := range state.Subscriptions {
		if sub.ID != "b" {
			continue
		}
		if got := sub.Groups[0].Proxies[0]; got != "香港 2" {
			t.Fatalf("the group still points at the first node: %q", got)
		}
	}
}

// TestNodeRenameSurvivesRefresh covers the reported 400: the updated
// subscription replaced its node objects, so a stored selection no longer
// existed and the hot reload failed with "proxy not exist".
func TestRefreshKeepsCoreAliveWhenSelectionDisappears(t *testing.T) {
	if testing.Short() {
		t.Skip("applies the config")
	}
	binary := coreBinary(t)
	bodies := []string{
		"proxies:\n  - name: 旧节点\n    type: ss\n    server: 1.1.1.1\n    port: 1\n    cipher: aes-128-gcm\n    password: pw\n",
		"proxies:\n  - name: 新节点\n    type: ss\n    server: 2.2.2.2\n    port: 2\n    cipher: aes-128-gcm\n    password: pw\n",
	}
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		index := calls
		if index >= len(bodies) {
			index = len(bodies) - 1
		}
		calls++
		_, _ = w.Write([]byte(bodies[index]))
	}))
	defer server.Close()

	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv(CoreBinaryEnv, binary)
	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	settings := DefaultSettings()
	settings.MixedPort = freePort(t)
	settings.Controller = "127.0.0.1:" + strconv.Itoa(freePort(t))
	if err := store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(store)
	t.Cleanup(func() { _ = engine.Shutdown() })
	id, err := store.AddSubscription(Subscription{Name: "sub", URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if _, err := engine.RefreshSubscription(ctx, id); err != nil {
		t.Fatalf("first refresh: %v", err)
	}
	// Selecting a node that the next refresh will replace.
	if err := engine.SelectGroup(GroupName, "旧节点"); err != nil {
		t.Fatalf("select: %v", err)
	}
	// The refresh must succeed instead of failing with a 400 from the core.
	if _, err := engine.RefreshSubscription(ctx, id); err != nil {
		t.Fatalf("the second refresh failed: %v", err)
	}
	if !engine.Snapshot().Running {
		t.Fatalf("the core stopped: %s", engine.Snapshot().Error)
	}
	for _, line := range engine.Logs().Lines("gui") {
		if strings.Contains(line.Message, "Selector update error") {
			t.Fatalf("the selector error reached the log: %s", line.Message)
		}
	}
}

// TestSetNodeRenameAppliesAndRestores keeps a user label through a refresh.
func TestSetNodeRenameAppliesAndRestores(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	id, err := store.AddSubscription(Subscription{Name: "机场", URL: "https://example.com/x.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	nodes := []Node{
		{Name: "香港", Original: "香港", Type: "ss", Server: "1.1.1.1", Port: 1, SubID: id},
		{Name: "日本", Original: "日本", Type: "ss", Server: "2.2.2.2", Port: 2, SubID: id},
	}
	if err := store.ReplaceSubscriptionNodesWithGroups(id, nodes, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.SetNodeRename(id, "香港", "香港优选"); err != nil {
		t.Fatal(err)
	}
	state := store.Snapshot()
	if state.Nodes[0].Name != "香港优选" || state.Nodes[0].Original != "香港" {
		t.Fatalf("rename did not apply: %#v", state.Nodes[0])
	}
	if state.Subscriptions[0].Renames["香港"] != "香港优选" {
		t.Fatalf("the rename was not recorded: %#v", state.Subscriptions[0].Renames)
	}
	config, err := BuildConfig(state)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(config, "香港优选") || strings.Contains(config, "- name: 香港\n") {
		t.Fatalf("the config does not use the label:\n%s", config)
	}
	// Clearing the label restores the provider name instead of falling back to
	// the protocol tag.
	if err := store.SetNodeRename(id, "香港", ""); err != nil {
		t.Fatal(err)
	}
	state = store.Snapshot()
	if state.Nodes[0].Name != "香港" {
		t.Fatalf("restore produced %q", state.Nodes[0].Name)
	}
	if len(state.Subscriptions[0].Renames) != 0 {
		t.Fatalf("the rename was not cleared: %#v", state.Subscriptions[0].Renames)
	}
}

// TestRefreshLabelsSubscriptionWithFileName checks a subscription is named after
// the file it downloaded, so the UI never shows a long URL: the server's
// Content-Disposition wins, and a plain URL falls back to its last segment.
func TestRefreshLabelsSubscriptionWithFileName(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/named" {
			w.Header().Set("Content-Disposition", `attachment; filename="airport-sub.yaml"`)
		}
		_, _ = w.Write([]byte(subscriptionDocument))
	}))
	defer server.Close()
	t.Setenv("GCLASH_HOME", t.TempDir())
	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(store)
	engine.Enabled = false
	host := server.URL[len("http://"):]
	cases := []struct{ url, want string }{
		{server.URL + "/named", "airport-sub.yaml"},
		{server.URL + "/files/abc.yaml", "abc.yaml"},
		// No file name in the URL: the host stands in.
		{server.URL + "/api/v1/subscribe?token=x", host},
	}
	for _, test := range cases {
		id, err := store.AddSubscription(Subscription{URL: test.url})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := engine.RefreshSubscription(context.Background(), id); err != nil {
			t.Fatalf("%s: %v", test.url, err)
		}
		for _, sub := range store.Snapshot().Subscriptions {
			if sub.ID == id && sub.Name != test.want {
				t.Fatalf("%s is labelled %q, want %q", test.url, sub.Name, test.want)
			}
		}
	}
}

// TestSubscriptionRenameReachesNextRefresh checks the label is applied when the
// provider sends the node again under its original name.
func TestSubscriptionRenameReachesNextRefresh(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(subscriptionDocument))
	}))
	defer server.Close()
	t.Setenv("GCLASH_HOME", t.TempDir())
	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	sub := Subscription{Name: "机场", URL: server.URL, Renames: map[string]string{"Forward-香港": "香港优选"}}
	id, err := store.AddSubscription(sub)
	if err != nil {
		t.Fatal(err)
	}
	nodes, groups, err := FetchSubscriptionDocument(context.Background(), store.Snapshot().Subscriptions[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ReplaceSubscriptionNodesWithGroups(id, nodes, groups, nil); err != nil {
		t.Fatal(err)
	}
	state := store.Snapshot()
	names := map[string]bool{}
	for _, node := range state.Nodes {
		names[node.Name] = true
		if node.Name == "香港优选" && node.Original != "Forward-香港" {
			t.Fatalf("the original name was lost: %#v", node)
		}
	}
	if !names["香港优选"] {
		t.Fatalf("the label was not applied: %v", names)
	}
	// The group member follows the label, otherwise the group loses the node.
	for _, group := range groups {
		for _, member := range group.Proxies {
			if member == "香港优选" {
				return
			}
		}
	}
	t.Fatalf("no group points at the renamed node: %#v", groups)
}
