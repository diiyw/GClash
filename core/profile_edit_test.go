package core

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

const localProfile = `proxies:
  - {name: server, type: http, server: localhost, port: 80}
proxy-groups:
  - {name: route, type: select, proxies: [server]}
dns:
  enable: true
  nameserver: [119.29.29.29]
  nameserver-policy: {'+.remote.test': 223.5.5.5}
hosts: {old.test: 127.0.0.1}
rules:
  - DOMAIN,remove.test,route
  - DOMAIN,keep.test,route
  - MATCH,route
`

func editEngine(t *testing.T) *Engine {
	t.Helper()
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e := NewEngine(store)
	e.Enabled = false
	t.Cleanup(func() { _ = e.Shutdown() })
	return e
}
func TestLocalProfileAndOverrides(t *testing.T) {
	e := editEngine(t)
	id, err := e.SaveSubscription(t.Context(), Subscription{LocalYAML: localProfile, Name: "Local"})
	if err != nil {
		t.Fatal(err)
	}
	err = e.SetOverrides(id, `rules:
  prepend: ['DOMAIN,first.test,route']
  append: ['DOMAIN,last.test,DIRECT']
  delete: ['DOMAIN,remove.test,route']
dns:
  nameserver: [1.1.1.1]
  nameserver-policy: {'+.local.test': 1.1.1.1}
hosts:
  old.test: null
  new.test: 127.0.0.2
sniffer:
  enable: true
  sniff:
    TLS: {ports: [443]}
`)
	if err != nil {
		t.Fatal(err)
	}
	if err = e.SetOverrides("", `dns:
  enhanced-mode: redir-host
  nameserver: [223.5.5.5]
sniffer: {enable: false}
`); err != nil {
		t.Fatal(err)
	}
	if _, err = e.RefreshSubscription(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{"dns: {listen: ':53'}", "dns: {ipv6: true}", "sniffer: {enable: xyz}", "dns: []", "mixed-port: 1111", "dns: {}\n---\nhosts: {}", "rules: {prepend: ['MATCH,REJECT']}"} {
		if err = e.SetOverrides("", invalid); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
	}
	if _, err = e.SaveSubscription(t.Context(), Subscription{ID: id, LocalYAML: "proxies: []"}); err == nil {
		t.Fatal("accepted empty profile")
	}
	reopened, err := Open(e.store.Dir())
	if err != nil {
		t.Fatal(err)
	}
	state := reopened.Snapshot()
	sub := state.Subscriptions[0]
	if sub.LocalYAML != localProfile || sub.Rules[0] != "DOMAIN,remove.test,route" || sub.Interval != 0 || reopened.NodeSnapshot().Subscriptions[0].LocalYAML != "" {
		t.Fatal("original data not retained or snapshot leaked YAML")
	}
	cfg, err := BuildConfig(state)
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Rules          []string
		DNS            map[string]any `yaml:"dns"`
		Sniffer, Hosts map[string]any
	}
	if err = yaml.Unmarshal([]byte(cfg), &data); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(data.Rules[:3], []string{"DOMAIN,first.test,route", "DOMAIN,keep.test,route", "DOMAIN,last.test,DIRECT"}) || data.Rules[len(data.Rules)-1] != "MATCH,route" || strings.Contains(cfg, "remove.test") {
		t.Fatal(data.Rules)
	}
	if data.DNS["enhanced-mode"] != "redir-host" || fmt.Sprint(data.DNS["nameserver"]) != "[223.5.5.5]" || len(data.DNS["nameserver-policy"].(map[string]any)) != 2 || data.Sniffer["enable"] != false || data.Sniffer["sniff"] == nil || data.Hosts["new.test"] != "127.0.0.2" || len(data.Hosts) != 1 {
		t.Fatal(cfg)
	}
	sub.Overrides.Rules.Prepend[0] = "changed"
	state.Settings.Overrides.DNS["nameserver"].([]any)[0] = "changed"
	if view := reopened.Snapshot(); view.Subscriptions[0].Overrides.Rules.Prepend[0] == "changed" || strings.Contains(view.Settings.Overrides.YAML(), "changed") {
		t.Fatal("shared snapshot")
	}
	if err := e.SetOverrides(id, ""); err != nil {
		t.Fatal(err)
	}
	if e.store.RuleList().At(0).Rule != "DOMAIN,remove.test,route" {
		t.Fatal("failed to restore original rule")
	}
}

func TestScopedRuleRemoval(t *testing.T) {
	e := editEngine(t)
	for range 2 {
		if _, err := e.SaveSubscription(t.Context(), Subscription{LocalYAML: localProfile}); err != nil {
			t.Fatal(err)
		}
	}
	entry := e.store.RuleList().At(2)
	if entry.Rule != "DOMAIN,remove.test,route 2" {
		t.Fatal(entry)
	}
	patch, err := e.store.SubscriptionRuleDraft(entry)
	if err != nil || !slices.Equal(patch.Rules.Delete, []string{"DOMAIN,remove.test,route"}) {
		t.Fatal(err, patch)
	}
	if err = e.SetOverrides(entry.SubID, patch.YAML()); err != nil {
		t.Fatal(err)
	}
	if err = e.MoveSubscription(entry.SubID, -1); err != nil {
		t.Fatal(err)
	}
	list := e.store.RuleList()
	if list.At(0).Rule != "DOMAIN,keep.test,route" || list.At(1).Rule != "DOMAIN,remove.test,route 2" {
		t.Fatal(list)
	}
}

func TestRemoteProfileEdits(t *testing.T) {
	e := editEngine(t)
	var calls atomic.Int32
	started, resume := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.UserAgent() != "Test/1" {
			t.Error("wrong UA", r.UserAgent())
		}
		if r.URL.Path == "/bad" {
			w.WriteHeader(500)
			return
		}
		if r.URL.Path == "/slow" {
			close(started)
			<-resume
		}
		w.Header().Set("Profile-Update-Interval", "2")
		w.Header().Set("Profile-Web-Page-Url", "https://example.org")
		fmt.Fprint(w, localProfile)
	}))
	defer server.Close()
	edit := Subscription{URL: server.URL, Name: "old", Interval: 24, FollowInterval: true, UserAgent: "Test/1", Timeout: 6, DownloadMode: "direct"}
	id, err := e.SaveSubscription(t.Context(), edit)
	if err != nil {
		t.Fatal(err)
	}
	sub := e.store.SubscriptionSummaries()[0]
	if sub.RefreshInterval() != 2*time.Hour || sub.FetchTimeout() != 6*time.Second || sub.HomePage != "https://example.org" {
		t.Fatal(sub)
	}
	if n, _ := e.RefreshDueSubscriptions(sub.UpdatedAt.Add(time.Hour)); n != 0 {
		t.Fatal("updated early")
	}
	if n, _ := e.RefreshDueSubscriptions(sub.UpdatedAt.Add(2 * time.Hour)); n != 1 {
		t.Fatal("missed server interval")
	}
	edit.ID, edit.Interval, edit.Name = id, 0, "new"
	if _, err = e.SaveSubscription(t.Context(), edit); err != nil || calls.Load() != 2 || e.store.SubscriptionSummaries()[0].RefreshInterval() != 0 {
		t.Fatal(err, calls.Load())
	}
	edit.URL = server.URL + "/bad"
	if _, err = e.SaveSubscription(t.Context(), edit); err == nil || e.store.SubscriptionSummaries()[0].URL != server.URL {
		t.Fatal("failed URL replaced working subscription")
	}
	slow := edit
	slow.URL = server.URL + "/slow"
	done := make(chan error, 1)
	go func() { _, err := e.SaveSubscription(t.Context(), slow); done <- err }()
	<-started
	edit.URL = server.URL + "/new"
	_, err = e.SaveSubscription(t.Context(), edit)
	close(resume)
	if err != nil || <-done == nil || e.store.SubscriptionSummaries()[0].URL != edit.URL {
		t.Fatal("stale download replaced profile", err)
	}
}

func TestShareLinkProfiles(t *testing.T) {
	enc := func(v string) string { return base64.RawURLEncoding.EncodeToString([]byte(v)) }
	key := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("a", 32)))
	const uuid = "f00bbf8d-f85d-4e52-a4b6-144109f75c6b"
	links := []string{
		"vmess://" + enc(`{"ps":"vm","id":"`+uuid+`","add":"vm.test","port":443,"net":"ws","tls":"tls","path":"/web","host":"h.test","sni":"s.test"}`),
		"vless://" + uuid + "@v.test:443?type=grpc&serviceName=test&security=reality&pbk=" + strings.TrimSuffix(key, "=") + "&sid=00112233&fp=chrome&sni=s.test#vl",
		"ssr://" + enc("ssr.test:8388:origin:aes-256-cfb:plain:"+enc("pw")+"/?remarks="+enc("ssr")),
		"hy://hy.test:443?auth=test&upmbps=10&downmbps=20#hy",
		"hy2://p%40ss@hy2.test:443?obfs=salamander&obfs-password=abc#hy2",
		"tuic://" + uuid + ":pw@tuic.test:443?alpn=h3&congestion_control=bbr#tuic",
		"anytls://test@anytls.test:443?sni=abc.test#any",
		"wg://" + url.PathEscape(key) + "@192.0.2.1:51820?publickey=" + url.QueryEscape(key) + "&address=10.2.0.2/32&reserved=1,2,3#wg",
	}
	nodes, err := ParseSubscription([]byte(enc(strings.Join(links, "\n"))))
	if err != nil || len(nodes) != len(links) {
		t.Fatal(err, len(nodes))
	}
	if nodes[0].Config["servername"] != "s.test" || nodes[0].Config["tls"] != true || nodes[1].Config["reality-opts"].(map[string]any)["short-id"] != "00112233" || nodes[2].Config["password"] != "pw" || nodes[4].Config["password"] != "p@ss" || nodes[7].Config["ip"] != "10.2.0.2" {
		t.Fatal(nodes)
	}
	if testing.Short() {
		return
	}
	dir := t.TempDir()
	cfg, err := BuildConfig(State{Settings: DefaultSettings(), Nodes: nodes})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "config.yaml")
	if err = os.WriteFile(path, []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), coreBinary(t), "-t", "-d", dir, "-f", path).CombinedOutput()
	if err != nil {
		t.Fatal(err, string(out))
	}
}

func TestProfileEditingLiveCore(t *testing.T) {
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
	settings.MixedPort = freePort(t)
	settings.Controller = fmt.Sprintf("127.0.0.1:%d", freePort(t))
	if err := store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	e := NewEngine(store)
	defer e.Shutdown()
	id, err := e.SaveSubscription(t.Context(), Subscription{LocalYAML: localProfile})
	if err != nil {
		t.Fatal(err)
	}
	if err = e.SetOverrides(id, `dns:
  enhanced-mode: fake-ip
  fake-ip-filter: ['+.lan']
hosts: {demo.test: 127.0.0.2}
sniffer:
  enable: true
  sniff:
    TLS: {ports: [443]}
rules:
  prepend: ['DOMAIN,local.test,route']
  delete: ['DOMAIN,remove.test,route']
`); err != nil {
		t.Fatal(err)
	}
	if err = e.SetOverrides("", "dns: {enhanced-mode: redir-host}\nsniffer: {enable: false}"); err != nil {
		t.Fatal(err)
	}
	cfg := e.Config()
	if !strings.Contains(cfg, "local.test") || strings.Contains(cfg, "remove.test") || !strings.Contains(cfg, "redir-host") {
		t.Fatal(cfg)
	}
	if err = e.SetOverrides(id, "rules: {prepend: ['DOMAIN,broken.test,Missing']}"); err == nil {
		t.Fatal("invalid override applied")
	}
	if cfg != e.Config() || !e.ProcessAlive() || strings.Contains(store.Snapshot().Subscriptions[0].Overrides.YAML(), "broken.test") {
		t.Fatal("failed override affected live profile")
	}
}

func TestAlternateShareLinks(t *testing.T) {
	encoded := base64.RawStdEncoding.EncodeToString([]byte("auto:test-uuid@alternate.test:443"))
	n, err := ParseLink("vmess://" + encoded + "?remarks=Test&obfs=wss&path=%2Ftest")
	if err != nil || n.Name != "Test" || n.Config["network"] != "ws" || n.Config["tls"] != true || n.Config["uuid"] != "test-uuid" {
		t.Fatal(err, n)
	}
	n, err = ParseLink("ss://" + base64.RawURLEncoding.EncodeToString([]byte("aes-128-gcm:secret")) + "@[::1]:80/?plugin=obfs-local%3Bobfs%3Dhttp%3Bobfs-host%3Dx.test")
	if err != nil || n.Server != "::1" || n.Config["plugin"] != "obfs" {
		t.Fatal(err, n)
	}
	for _, link := range []string{"vless://test@server", "vless://user@test:443?security=reality", "hy2://test:443", "tuic://user@test:443", "anytls://pw@test:65536", "ssr://invalid", "wg://key@server:1234?address=invalid"} {
		if _, err := ParseLink(link); err == nil {
			t.Fatal("unexpectedly accepted", link)
		}
	}
}

func TestExplicitDownloadModes(t *testing.T) {
	var requests atomic.Int32
	e := engineWithProxy(t, func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		fmt.Fprint(w, localProfile)
	})
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(403) }))
	defer origin.Close()
	sub := Subscription{URL: origin.URL, DownloadMode: "direct"}
	if _, _, _, err := e.downloadSubscription(t.Context(), sub); err == nil || requests.Load() != 0 {
		t.Fatal("direct mode retried through proxy", err)
	}
	sub.DownloadMode = "proxy"
	if _, _, _, err := e.downloadSubscription(t.Context(), sub); err != nil || requests.Load() != 1 {
		t.Fatal("proxy mode failed", err)
	}
	close(e.proc.exited)
	if _, _, _, err := e.downloadSubscription(t.Context(), sub); err == nil {
		t.Fatal("proxy mode fell back to direct")
	}
}
