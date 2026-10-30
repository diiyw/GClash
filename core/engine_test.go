package core

import (
	"fmt"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestBuildConfigIncludesModesAndNodes(t *testing.T) {
	state := State{
		Settings: DefaultSettings(),
		Nodes: []Node{
			{ID: "1", Name: "香港 01", Type: "ss", Server: "1.2.3.4", Port: 8388,
				Config: map[string]any{"cipher": "aes-128-gcm", "password": "x"}},
			{ID: "2", Name: "日本:02", Type: "trojan", Server: "5.6.7.8", Port: 443,
				Config: map[string]any{"password": "y"}},
		},
	}
	config, err := BuildConfig(state)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"mixed-port: 7890", "mode: rule", "external-controller: 127.0.0.1:9090",
		"proxies:", "name: 香港 01", "type: ss", "type: trojan",
		"proxy-groups:", "name: GCLASH", "type: select",
		"MATCH,GCLASH",
	} {
		if !strings.Contains(config, want) {
			t.Fatalf("config is missing %q:\n%s", want, config)
		}
	}
	if !strings.Contains(config, `"日本:02"`) {
		t.Fatalf("node names with YAML syntax must be quoted:\n%s", config)
	}
	var document struct {
		Proxies []map[string]any `yaml:"proxies"`
		Groups  []map[string]any `yaml:"proxy-groups"`
		Rules   []string         `yaml:"rules"`
	}
	if err := yaml.Unmarshal([]byte(config), &document); err != nil {
		t.Fatal(err)
	}
	if len(document.Proxies) != 2 {
		t.Fatalf("parsed %d proxies, want 2", len(document.Proxies))
	}
	if len(document.Groups) != 1 || document.Groups[0]["name"] != GroupName {
		t.Fatalf("unexpected groups %#v", document.Groups)
	}
	names := map[string]bool{}
	for _, proxy := range document.Proxies {
		names[fmt.Sprint(proxy["name"])] = true
	}
	if !names["香港 01"] || !names["日本:02"] {
		t.Fatalf("node names were mangled: %#v", names)
	}
	if len(document.Rules) == 0 || !strings.HasPrefix(document.Rules[len(document.Rules)-1], "MATCH,") {
		t.Fatalf("rules must end with MATCH: %#v", document.Rules)
	}
}

func TestBuildConfigWithoutNodesFallsBackToDirect(t *testing.T) {
	config, err := BuildConfig(State{Settings: DefaultSettings()})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(config, "      - DIRECT") {
		t.Fatalf("empty node list must still yield a usable group:\n%s", config)
	}
	if strings.Contains(config, "\nproxies:") {
		t.Fatalf("no proxies should be emitted without nodes:\n%s", config)
	}
}

func TestRulesForKeepsMatchTerminal(t *testing.T) {
	rules := rulesFor(Settings{RuleSet: []string{"DOMAIN-SUFFIX,a.com,DIRECT", "MATCH,REJECT", " "}})
	if len(rules) != 2 || rules[0] != "DOMAIN-SUFFIX,a.com,DIRECT" || rules[1] != "MATCH,GCLASH" {
		t.Fatalf("unexpected rules %#v", rules)
	}
}

func TestSettingsModesRoundTrip(t *testing.T) {
	settings := DefaultSettings()
	settings.Mode = ModeGlobal
	config, err := BuildConfig(State{Settings: settings})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(config, "mode: global") {
		t.Fatalf("mode was not rendered:\n%s", config)
	}
}

// subscriptionDocument is a cut-down version of a real provider document: a
// node uses dialer-proxy to reach a group that ships with the subscription,
// which must survive into the generated config.
const subscriptionDocument = `
mixed-port: 7890
proxies:
  - name: Forward-香港
    type: ss
    server: 172.18.90.102
    port: 65002
    cipher: aes-128-gcm
    password: "test-password"
    udp: true
  - name: Socks5-OpenAI
    type: socks5
    server: isp.example.com
    port: 10003
    username: user
    password: "p@ss"
    dialer-proxy: 先选前置节点
proxy-groups:
  - name: 先选前置节点
    type: select
    icon: https://example.com/icon.svg
    proxies:
      - Forward-香港
      - DIRECT
  - name: 空组
    type: select
    proxies:
      - 不存在的节点
`

// TestSubscriptionKeepsGroups covers the reported crash: a subscription whose
// nodes reference its own proxy-groups through dialer-proxy.
func TestSubscriptionKeepsGroups(t *testing.T) {
	nodes, groups, _, err := ParseSubscriptionDocument([]byte(subscriptionDocument))
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 2 {
		t.Fatalf("nodes = %d", len(nodes))
	}
	if len(groups) != 2 {
		t.Fatalf("groups = %d", len(groups))
	}
	if groups[0].Name != "先选前置节点" || groups[0].Type != "select" || len(groups[0].Proxies) != 2 {
		t.Fatalf("unexpected group %#v", groups[0])
	}
	if groups[0].Config["icon"] == nil {
		t.Fatalf("group options were dropped: %#v", groups[0].Config)
	}

	sub := Subscription{ID: "s1", Name: "Lan", Enabled: true, Groups: groups}
	state := State{Settings: DefaultSettings(), Nodes: nodes, Subscriptions: []Subscription{sub}}
	config, err := BuildConfig(state)
	if err != nil {
		t.Fatal(err)
	}
	// The group must be emitted with all its members and its options.
	for _, want := range []string{"name: 先选前置节点", `icon: "https://example.com/icon.svg"`, "      - Forward-香港"} {
		if !strings.Contains(config, want) {
			t.Fatalf("config is missing %q:\n%s", want, config)
		}
	}
	// The empty group is dropped instead of being written without members.
	if strings.Contains(config, "空组") {
		t.Fatalf("an empty group reached the config:\n%s", config)
	}
	// dialer-proxy survives because its target is now resolvable.
	if !strings.Contains(config, "dialer-proxy: 先选前置节点") {
		t.Fatalf("dialer-proxy was dropped:\n%s", config)
	}
}

// TestDialerProxyDroppedWhenUnresolved keeps the core startable when the target
// is gone (subscription removed, node filtered out).
func TestDialerProxyDroppedWhenUnresolved(t *testing.T) {
	node := Node{
		Name: "Socks5-OpenAI", Type: "socks5", Server: "isp.example.com", Port: 10003,
		Config: map[string]any{"dialer-proxy": "已删除的组", "username": "user"},
	}
	state := State{Settings: DefaultSettings(), Nodes: []Node{node}}
	config, err := BuildConfig(state)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(config, "dialer-proxy") {
		t.Fatalf("a dangling dialer-proxy was written:\n%s", config)
	}
	if !strings.Contains(config, "username: user") {
		t.Fatalf("the node lost its other options:\n%s", config)
	}
}

// TestBuildConfigWritesEachKeyOnce guards against duplicate mapping keys, which
// make mihomo fail with "mapping key already defined".
func TestBuildConfigWritesEachKeyOnce(t *testing.T) {
	node := Node{
		Name: "节点", Type: "ss", Server: "1.2.3.4", Port: 8388,
		// ParseSubscription stores the raw mapping, so type/server/port are here
		// as well; the writer must not repeat them.
		Config: map[string]any{
			"type": "ss", "server": "1.2.3.4", "port": 8388,
			"cipher": "aes-128-gcm", "password": "x",
		},
	}
	state := State{Settings: DefaultSettings(), Nodes: []Node{node}}
	config, err := BuildConfig(state)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Proxies []map[string]any `yaml:"proxies"`
	}
	if err := yaml.Unmarshal([]byte(config), &document); err != nil {
		t.Fatalf("generated config is not valid yaml: %v\n%s", err, config)
	}
	if len(document.Proxies) != 1 {
		t.Fatalf("proxies = %d", len(document.Proxies))
	}
	proxy := document.Proxies[0]
	for _, key := range []string{"name", "type", "server", "port", "cipher", "password"} {
		if _, ok := proxy[key]; !ok {
			t.Fatalf("proxy is missing %q: %#v", key, proxy)
		}
	}
}

// realProviderDocument mirrors the shape of the subscription that failed: a
// 2022-blake3 ss node set, four select groups, and one socks5 node that dials
// through the last of them.
const realProviderDocument = `
mixed-port: 7890
mode: rule
log-level: info
proxies:
  - name: 香港-直连
    type: ss
    server: 172.18.90.102
    port: 65002
    cipher: 2022-blake3-aes-128-gcm
    password: "SbcbqpffFkpLJdv3AEu6vA==:4TBBKrV7Cz0wdROFqN80AQ=="
    udp: true
  - name: 日本-经香港
    type: ss
    server: 172.18.90.102
    port: 65011
    cipher: 2022-blake3-aes-128-gcm
    password: "SbcbqpffFkpLJdv3AEu6vA==:4TBBKrV7Cz0wdROFqN80AQ=="
    udp: true
  - name: Socks5-OpenAI
    type: socks5
    server: 127.0.0.1
    port: 10003
    username: user
    password: "pass"
    udp: true
    dialer-proxy: Socks5-OpenAI-先选前置节点
proxy-groups:
  - name: 国内网站
    type: select
    icon: https://example.com/cn.svg
    proxies:
      - DIRECT
      - 香港-直连
      - Socks5-OpenAI
  - name: 手动选择
    type: select
    proxies:
      - 香港-直连
      - 日本-经香港
      - DIRECT
  - name: Socks5-OpenAI-先选前置节点
    type: select
    proxies:
      - 香港-直连
      - 日本-经香港
      - DIRECT
rules:
  - MATCH,手动选择
`

// TestRealProviderSubscription loads the failing subscription shape and checks
// the generated config survives mihomo's own validation.
func TestRealProviderSubscription(t *testing.T) {
	nodes, groups, _, err := ParseSubscriptionDocument([]byte(realProviderDocument))
	if err != nil {
		t.Fatal(err)
	}
	if len(nodes) != 3 {
		t.Fatalf("nodes = %d", len(nodes))
	}
	if len(groups) != 3 {
		t.Fatalf("groups = %d", len(groups))
	}
	sub := Subscription{ID: "s1", Name: "Lan", Enabled: true, Groups: groups}
	config, err := BuildConfig(State{Settings: DefaultSettings(), Nodes: nodes, Subscriptions: []Subscription{sub}})
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Proxies     []map[string]any `yaml:"proxies"`
		ProxyGroups []struct {
			Name    string   `yaml:"name"`
			Proxies []string `yaml:"proxies"`
		} `yaml:"proxy-groups"`
	}
	if err := yaml.Unmarshal([]byte(config), &document); err != nil {
		t.Fatalf("config is not valid yaml: %v\n%s", err, config)
	}
	// Every group keeps its full member list, and every dialer-proxy resolves.
	known := map[string]bool{"DIRECT": true, "REJECT": true}
	for _, proxy := range document.Proxies {
		known[proxy["name"].(string)] = true
	}
	for _, group := range document.ProxyGroups {
		known[group.Name] = true
	}
	if len(document.ProxyGroups) != 4 { // three from the subscription plus GCLASH
		t.Fatalf("proxy-groups = %d", len(document.ProxyGroups))
	}
	for _, group := range document.ProxyGroups {
		if len(group.Proxies) == 0 {
			t.Fatalf("group %s has no members", group.Name)
		}
		for _, member := range group.Proxies {
			if !known[member] {
				t.Fatalf("group %s references unknown %q", group.Name, member)
			}
		}
	}
	for _, proxy := range document.Proxies {
		dialer, has := proxy["dialer-proxy"]
		if !has {
			continue
		}
		if !known[dialer.(string)] {
			t.Fatalf("%v dials through unknown %q", proxy["name"], dialer)
		}
	}
	// The passthrough options of the node survive.
	for _, proxy := range document.Proxies {
		if proxy["name"] == "Lan · Socks5-OpenAI" || proxy["name"] == "Socks5-OpenAI" {
			for _, key := range []string{"username", "password", "udp", "type", "server", "port"} {
				if _, ok := proxy[key]; !ok {
					t.Fatalf("node lost %q: %#v", key, proxy)
				}
			}
		}
	}
}
