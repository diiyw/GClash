package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestConfigTransactionRollback(t *testing.T) {
	if testing.Short() {
		t.Skip("starts mihomo")
	}
	t.Setenv(CoreBinaryEnv, coreBinary(t))
	t.Setenv("GCLASH_NO_CORE", "")
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	settings := DefaultSettings()
	settings.Controller = fmt.Sprintf("127.0.0.1:%d", freePort(t))
	settings.MixedPort = freePort(t)
	if err := store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	var data atomic.Value
	data.Store("proxies: [{name: old, type: http, server: localhost, port: 80}]\nrules: [\"MATCH,REJECT\"]")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, data.Load())
	}))
	defer server.Close()
	id, err := store.AddSubscription(Subscription{URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	e := NewEngine(store)
	defer e.Shutdown()
	refresh := func() error {
		_, err := e.RefreshSubscription(context.Background(), id)
		return err
	}
	if err := refresh(); err != nil {
		t.Fatal(err)
	}
	old, revision, proc, client := e.Config(), e.ConfigRevision(), e.proc, e.Client()
	before := store.Snapshot().Subscriptions[0]
	check := func() {
		t.Helper()
		onDisk, err := Open(store.Dir())
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range []*Store{store, onDisk} {
			state := s.Snapshot()
			if state.Nodes[0].Name != "old" || !state.Subscriptions[0].UpdatedAt.Equal(before.UpdatedAt) || len(state.Settings.ExtraRules) != 0 {
				t.Fatal("failed update replaced committed profile")
			}
		}
		if e.Config() != old || e.ConfigRevision() != revision || e.proc != proc || e.Client() != client || !e.ProcessAlive() {
			t.Fatal("failed update disturbed serving process or configuration")
		}
		proxies, err := client.Proxies(t.Context())
		if err != nil || proxies["old"].Name != "old" || proxies["new"].Name != "" {
			t.Fatalf("wrong running profile: %v %v", proxies, err)
		}
		if files, _ := filepath.Glob(filepath.Join(store.Dir(), ".config-*.tmp")); len(files) > 0 {
			t.Fatalf("stale candidates: %v", files)
		}
	}
	for _, rule := range []string{"DOMAIN,a.test,Missing", "INVALID"} {
		data.Store("proxies: [{name: new, type: http, server: localhost, port: 80}]\nrules: [\"" + rule + "\"]")
		if err := refresh(); err == nil || store.Snapshot().Subscriptions[0].LastError == "" {
			t.Fatalf("rejected %s not reported", rule)
		}
		check()
	}
	if err := e.SetExtraRules([]string{"DOMAIN,example.test,Missing"}); err == nil {
		t.Fatal("accepted unknown outbound")
	}
	check()
	// Make the JSON commit fail after the controller accepted a valid reload.
	data.Store("proxies: [{name: new, type: http, server: localhost, port: 80}]\nrules: [\"MATCH,new\"]")
	if err := os.Mkdir(store.Path()+".tmp", 0700); err != nil {
		t.Fatal(err)
	}
	if err := refresh(); err == nil {
		t.Fatal("expected persistence failure")
	}
	check()
	if err := os.Remove(store.Path() + ".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := refresh(); err != nil {
		t.Fatal(err)
	}
	if store.Snapshot().Nodes[0].Name != "new" || store.Snapshot().Subscriptions[0].LastError != "" || e.proc != proc {
		t.Fatal("valid refresh did not recover in place")
	}
}

func TestRejectedReloadKeepsStoreAndController(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GCLASH_NO_CORE", "")
	t.Setenv(CoreBinaryEnv, coreBinary(t))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && r.URL.Path == "/configs" {
			http.Error(w, "rejected", 400)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	s := DefaultSettings()
	s.Controller = server.URL
	if err := store.SetSettings(s); err != nil {
		t.Fatal(err)
	}
	e := NewEngine(store)
	defer e.cancelLifecycle()
	defer e.logs.Close()
	e.client, err = NewClient(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	e.proc = &process{exited: make(chan struct{})}
	if _, err := e.writeConfig(); err != nil {
		t.Fatal(err)
	}
	prev := e.Config()
	err = e.SetExtraRules([]string{"DOMAIN,example.test,REJECT"})
	var api *APIError
	if !errors.As(err, &api) || api.Status != 400 || e.Config() != prev || !e.ProcessAlive() || len(store.SettingsSnapshot().ExtraRules) > 0 {
		t.Fatalf("rejected PUT modified current config: %v", err)
	}
}

const scopedDocument = `
mixed-port: 7777
external-controller: 0.0.0.0:9876
listeners: [{name: unchecked}]
dns:
  listen: 0.0.0.0:53
  enable: true
  enhanced-mode: redir-host
  nameserver: [9.9.9.9]
hosts: {box.test: 192.0.2.25}
sniffer: {enable: true, sniff: {HTTP: {ports: [80]}}}
tcp-concurrent: true
proxies:
  - {name: origin, type: http, server: 127.0.0.1, port: 80}
  - {name: exit, type: http, server: 127.0.0.1, port: 81, dialer-proxy: Select}
proxy-groups:
  - {name: Select, type: select, proxies: [origin]}
  - {name: GCLASH, type: select, proxies: [Select]}
rule-providers:
  remote: {type: inline, behavior: domain, payload: ['+.example.test']}
sub-rules:
  inner:
    - RULE-SET,remote,Select
    - MATCH,exit
rules:
  - DOMAIN,example.test,GCLASH
  - SUB-RULE,(NETWORK,TCP),inner
  - DOMAIN,origin.test,origin
  - MATCH,Select
`

func TestScopedProfileRoundTrip(t *testing.T) {
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		doc, err := parseSubscriptionDocument([]byte(strings.ReplaceAll(scopedDocument, "9.9.9.9", map[string]string{"a": "9.9.9.9", "b": "1.1.1.1"}[id])))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.AddSubscription(Subscription{ID: id}); err != nil {
			t.Fatal(err)
		}
		if err := store.replaceSubscriptionDocument(id, doc, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	store, err = Open(store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	state := store.Snapshot()
	out, err := BuildConfig(state)
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		DNS      map[string]any
		Proxies  []map[string]any
		SubRules map[string][]string `yaml:"sub-rules"`
		Rules    []string
	}
	if err := yaml.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "unchecked") || strings.Contains(out, "0.0.0.0:") || !strings.Contains(out, "mixed-port: 7890") || got.DNS["enhanced-mode"] != "redir-host" || !strings.Contains(out, "9.9.9.9") || strings.Contains(out, "1.1.1.1") || !strings.Contains(out, "box.test") || !strings.Contains(out, "sniffer:") || !strings.Contains(out, "tcp-concurrent: true") {
		t.Fatal(out)
	}
	if !slices.Contains(got.Rules, "DOMAIN,example.test,GCLASH 3") || !slices.Contains(got.Rules, "DOMAIN,origin.test,origin 2") || !slices.Contains(got.Rules, "SUB-RULE,(NETWORK,TCP),inner 2") || got.Proxies[3]["dialer-proxy"] != "Select 2" {
		t.Fatal(out)
	}
	want := []string{"RULE-SET," + subscriptionRuleProviderName(state.Subscriptions[1], "remote") + ",Select 2", "MATCH,exit 2"}
	if !slices.Equal(got.SubRules["inner 2"], want) {
		t.Fatal(out)
	}
	groups := store.NodeSnapshot().ProxyGroups()
	if len(groups) != 4 || groups[2].Name != "Select 2" || groups[2].Proxies[0] != "origin 2" || groups[3].Proxies[0] != "Select 2" {
		t.Fatalf("picker groups %v", groups)
	}
	for i, entry := range store.RuleEntries() {
		if got.Rules[i] != entry.Rule {
			t.Fatal("picker and runtime rule mismatch")
		}
	}
	if state.Subscriptions[1].Groups[0].Name != "Select" || state.Nodes[3].Config["dialer-proxy"] != "Select" {
		t.Fatal("render mutated source")
	}
	if !testing.Short() {
		t.Setenv(CoreBinaryEnv, coreBinary(t))
		t.Setenv("GCLASH_NO_CORE", "")
		e := NewEngine(store)
		defer e.Shutdown()
		_, file, err := e.stageConfig(state)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.validateConfig(state.Settings, file); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
	}
}

func TestShortIDAndSizeBound(t *testing.T) {
	for _, value := range []string{"1234e123", "00001234", "0e5", "abcdef12"} {
		doc, err := parseSubscriptionDocument([]byte("proxies: [{name: a, type: vless, server: localhost, port: 443, reality-opts: {short-id: " + value + "}}]"))
		if err != nil {
			t.Fatal(err)
		}
		if v := doc.nodes[0].Config["reality-opts"].(map[string]any)["short-id"]; v != value {
			t.Fatalf("short-id %q became %#v", value, v)
		}
	}
	if _, err := readDocument(strings.NewReader("1234"), 4); err != nil {
		t.Fatal(err)
	}
	if _, err := readDocument(strings.NewReader("12345"), 4); err == nil {
		t.Fatal("truncated a document")
	}
}

func TestProfileDNSAndProviderOnly(t *testing.T) {
	doc, err := parseSubscriptionDocument([]byte(`
proxy-providers:
  dynamic: {type: inline, payload: [{name: Remote, type: direct}]}
rule-providers:
  domestic: {type: inline, behavior: domain, payload: [home.test]}
dns:
  enable: true
  nameserver: [9.9.9.9]
  nameserver-policy:
    "rule-set:domestic": [223.5.5.5]
  fake-ip-filter: ["rule-set:domestic"]
`))
	if err != nil {
		t.Fatal(err)
	}
	sub := Subscription{ID: "test", Enabled: true, Options: doc.options, ProxyProviders: doc.proxyProviders, RuleProviders: doc.ruleProviders}
	output, err := BuildConfig(State{Settings: DefaultSettings(), Subscriptions: []Subscription{sub}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(output, "rule-set:"+subscriptionRuleProviderName(sub, "domestic")) != 2 || !strings.Contains(output, `use: ["`+subscriptionRuleProviderName(sub, "dynamic")+`"]`) {
		t.Fatalf("references not scoped:\n%s", output)
	}
}

func TestOversizedProfileCannotReplaceCache(t *testing.T) {
	t.Setenv("GCLASH_NO_CORE", "1")
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := NewEngine(store)
	defer e.Shutdown()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "proxies: [{name: truncated, type: http, server: localhost, port: 80}]\n#", strings.Repeat("a", 4<<20), "\nrules: [\"MATCH,REJECT\"]")
	}))
	defer server.Close()
	id, err := store.AddSubscription(Subscription{URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ReplaceSubscriptionNodes(id, []Node{{Name: "good", Type: "http", Server: "localhost", Port: 80}}); err != nil {
		t.Fatal(err)
	}
	_, err = e.RefreshSubscription(t.Context(), id)
	if err == nil || !strings.Contains(err.Error(), "4 MiB") || store.Snapshot().Nodes[0].Name != "good" {
		t.Fatalf("oversized profile: %v", err)
	}
}

func TestProfileInvalidDefinitions(t *testing.T) {
	for _, entry := range []string{
		"proxy-groups: [{name: dup, type: select, proxies: [DIRECT]}, {name: dup, type: select, proxies: [REJECT]}]",
		"sub-rules: {bad: [invalid]}",
		"dns: broken",
	} {
		if _, err := parseSubscriptionDocument([]byte("proxies: [{name: node, type: http, server: localhost, port: 80}]\n" + entry)); err == nil {
			t.Errorf("accepted %s", entry)
		}
	}
}
