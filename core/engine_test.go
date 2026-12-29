package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
	"golang.org/x/net/websocket"
)

// TestStreamFailureKeepsRESTFallback pins the compatibility rule: a failed
// /traffic subscription must not suppress the legacy /connections poller.
func TestStreamFailureKeepsRESTFallback(t *testing.T) {
	engine := &Engine{Enabled: true}
	engine.mu.Lock()
	engine.trafficStream = true
	engine.connectionStream = true
	engine.memoryStream = true
	engine.mu.Unlock()
	if !engine.streamsActive() {
		t.Fatal("streams should start active")
	}
	engine.mu.Lock()
	engine.trafficStream = false
	engine.mu.Unlock()
	if engine.streamsActive() {
		t.Fatal("a failed traffic stream must re-enable the REST fallback")
	}
}

func TestRefreshStatsAvoidsDuplicateConnectionPoll(t *testing.T) {
	var polls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/configs":
			fmt.Fprint(w, `{"mode":"global"}`)
		case "/connections":
			polls.Add(1)
			fmt.Fprint(w, `{"uploadTotal":200,"connections":[{"id":"polled"}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client, err := NewClient(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	engine := &Engine{
		Enabled: true, client: client, proc: &process{exited: make(chan struct{})},
		traffic: NewTrafficStore(), memoryStream: true,
	}
	engine.applyTrafficSample(TrafficValue{Up: 10})
	engine.applyConnections(CoreStats{UploadTotal: 100, Connections: []Connection{{ID: "live"}}})
	engine.RefreshStats()
	if polls.Load() != 0 || engine.status.Mode != ModeGlobal || engine.status.lastUpload != 100 {
		t.Fatalf("live streams: polls=%d status=%+v", polls.Load(), engine.status)
	}
	engine.connectionStream = false
	engine.RefreshStats()
	stats := engine.Traffic()
	if polls.Load() != 1 || len(stats.Active) != 1 || stats.Active[0].ID != "polled" || len(engine.history) != 1 {
		t.Fatalf("missing connections stream: polls=%d stats=%+v history=%v", polls.Load(), stats, engine.history)
	}
	engine.trafficStream = false
	engine.RefreshStats()
	if polls.Load() != 2 || len(engine.history) != 2 {
		t.Fatal("missing traffic stream did not restore the REST rate samples")
	}
}

// streamTestServer upgrades one WebSocket request, sends the given JSON frames
// and keeps the request open until the client cancels it.
func streamTestServer(t *testing.T, frames []string, check func(*http.Request)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		check(r)
		websocket.Server{
			Handshake: func(_ *websocket.Config, _ *http.Request) error { return nil },
			Handler: func(conn *websocket.Conn) {
				for _, frame := range frames {
					if err := websocket.Message.Send(conn, frame); err != nil {
						return
					}
				}
				var ignored string
				_ = websocket.Message.Receive(conn, &ignored)
			},
		}.ServeHTTP(w, r)
	}))
}

// TestClientCoreWebSockets pins the wire paths, auth query and JSON frames
// zashboard subscribes to. The stream shapes come from mihomo v1.19.33.
func TestClientCoreWebSockets(t *testing.T) {
	t.Run("traffic", func(t *testing.T) {
		var path, token, auth string
		server := streamTestServer(t, []string{`{"up":100,"down":200,"upTotal":1000,"downTotal":2000}`}, func(r *http.Request) {
			path, token, auth = r.URL.Path, r.URL.Query().Get("token"), r.Header.Get("Authorization")
		})
		defer server.CloseClientConnections()
		client, err := NewClient(server.URL, "s3cret")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var got TrafficValue
		done := make(chan error, 1)
		go func() {
			done <- client.Traffic(ctx, func(value TrafficValue) {
				got = value
				cancel()
			})
		}()
		var streamErr error
		select {
		case streamErr = <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("traffic frame never arrived")
		}
		if streamErr != nil && !errors.Is(streamErr, context.Canceled) {
			t.Fatalf("traffic stream: %v", streamErr)
		}
		if path != "/traffic" || token != "s3cret" || auth != "Bearer s3cret" {
			t.Fatalf("handshake path=%q token=%q auth=%q", path, token, auth)
		}
		if got.Up != 100 || got.Down != 200 || got.UpTotal != 1000 || got.DownTotal != 2000 {
			t.Fatalf("traffic = %+v", got)
		}
	})

	t.Run("memory", func(t *testing.T) {
		server := streamTestServer(t, []string{
			`{"inuse":0,"oslimit":0}`,
			`{"inuse":41320448,"oslimit":0}`,
		}, func(*http.Request) {})
		defer server.CloseClientConnections()
		client, err := NewClient(server.URL, "")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var seen []uint64
		done := make(chan error, 1)
		go func() {
			done <- client.MemoryStream(ctx, func(value MemoryValue) {
				seen = append(seen, value.Inuse)
				cancel()
			})
		}()
		var streamErr error
		select {
		case streamErr = <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("memory frame never arrived")
		}
		if streamErr != nil && !errors.Is(streamErr, context.Canceled) {
			t.Fatalf("memory stream: %v", streamErr)
		}
		if len(seen) != 1 || seen[0] != 41320448 {
			t.Fatalf("memory values = %v", seen)
		}
	})

	t.Run("logs", func(t *testing.T) {
		var level string
		server := streamTestServer(t, []string{`{"type":"warning","payload":"dial failed"}`}, func(r *http.Request) {
			level = r.URL.Query().Get("level")
		})
		defer server.CloseClientConnections()
		client, err := NewClient(server.URL, "")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var got string
		done := make(chan error, 1)
		go func() {
			done <- client.LogStream(ctx, "WARN", func(_, message string) {
				got = message
				cancel()
			})
		}()
		var streamErr error
		select {
		case streamErr = <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("log frame never arrived")
		}
		if streamErr != nil && !errors.Is(streamErr, context.Canceled) {
			t.Fatalf("log stream: %v", streamErr)
		}
		if level != "warning" || got != "dial failed" {
			t.Fatalf("log level=%q message=%q", level, got)
		}
	})

	t.Run("connections", func(t *testing.T) {
		var path string
		server := streamTestServer(t, []string{`{"uploadTotal":10,"downloadTotal":20,"connections":[]}`}, func(r *http.Request) {
			path = r.URL.Path
		})
		defer server.CloseClientConnections()
		client, err := NewClient(server.URL, "")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		var got CoreStats
		done := make(chan error, 1)
		go func() {
			done <- client.ConnectionStream(ctx, func(value CoreStats) {
				got = value
				cancel()
			})
		}()
		var streamErr error
		select {
		case streamErr = <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("connections frame never arrived")
		}
		if streamErr != nil && !errors.Is(streamErr, context.Canceled) {
			t.Fatalf("connections stream: %v", streamErr)
		}
		if path != "/connections" || got.UploadTotal != 10 || got.DownloadTotal != 20 {
			t.Fatalf("connections path=%q stats=%+v", path, got)
		}
	})
}

func TestRateHistoryMatchesZashboardWindow(t *testing.T) {
	engine := &Engine{}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for second := -5; second <= 125; second++ {
		stamp := at.Add(time.Duration(second) * time.Second)
		engine.appendRateSample(HistorySample{At: stamp, Up: int64(second * 100), Down: int64(second * 200)})
	}
	engine.mu.RLock()
	history := append([]HistorySample(nil), engine.history...)
	engine.mu.RUnlock()
	if len(history) == 0 {
		t.Fatal("history is empty")
	}
	for _, sample := range history {
		if sample.At.Before(at.Add(63 * time.Second)) {
			t.Fatalf("sample outside the rolling window: %+v", sample)
		}
	}
	if first, last := history[0].At, history[len(history)-1].At; last.Sub(first) > HistorySpan+historyBufferSpan {
		t.Fatalf("history spans %s, want at most %s", last.Sub(first), HistorySpan+historyBufferSpan)
	}
	// The points carry their real timestamps, like zashboard's HistoryPoint.
	points := rateHistory(history, at.Add(125*time.Second))
	if len(points) == 0 || !points[0].At.Equal(history[0].At) {
		t.Fatalf("chart points lost their timestamps: %+v", points)
	}
}

// TestClientDecodesCoreProtocols pins the wire shapes mihomo actually emits.
// DNS answers use lower-case name/type/data, and rule providers carry their
// format and type alongside the rule count.
func TestClientDecodesCoreProtocols(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/dns/query":
			if got := r.URL.Query().Get("name"); got != "example.com" {
				t.Errorf("DNS name = %q", got)
			}
			_, _ = w.Write([]byte(`{"Answer":[{"name":"example.com.","type":1,"TTL":60,"data":"1.2.3.4"}]}`))
		case "/providers/rules":
			_, _ = w.Write([]byte(`{"providers":{"geo":{"name":"geo","type":"Rule","behavior":"domain","format":"mrs","vehicleType":"HTTP","ruleCount":42,"updatedAt":"now"}}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	client, err := NewClient(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	answers, err := client.QueryDNS(context.Background(), "example.com", "A")
	if err != nil {
		t.Fatal(err)
	}
	if len(answers) != 1 {
		t.Fatalf("DNS answers = %#v", answers)
	}
	if got := answers[0]; got.Name != "example.com." || got.Type != 1 || got.TTL != 60 || got.Data != "1.2.3.4" {
		t.Fatalf("DNS answer was not decoded: %#v", got)
	}
	providers, err := client.RuleProviders(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := providers["geo"]; got.Format != "mrs" || got.Type != "Rule" || got.RuleCount != 42 {
		t.Fatalf("rule provider was not decoded: %#v", got)
	}
}

// Changing mode must not replay explicit choices over a running selector.
func TestSetModeSendsOnePatch(t *testing.T) {
	t.Setenv("GCLASH_NO_CORE", "")
	var patches, selections, closed atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPatch && r.URL.Path == "/configs":
			patches.Add(1)
			var patch map[string]any
			if err := json.NewDecoder(r.Body).Decode(&patch); err != nil {
				t.Errorf("patch decode: %v", err)
			}
			if len(patch) != 1 || patch["mode"] != string(ModeGlobal) {
				t.Errorf("unexpected patch %#v", patch)
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/proxies/"):
			selections.Add(1)
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && r.URL.Path == "/connections":
			closed.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	t.Setenv("GCLASH_HOME", t.TempDir())
	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	settings := DefaultSettings()
	settings.Mode = ModeRule
	settings.GroupSelections = map[string]string{GlobalModeGroup: "美国"}
	if err := store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	client, err := NewClient(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(store)
	engine.mu.Lock()
	engine.client = client
	// An unclosed exited channel
	// emulates a live child without spawning a process.
	engine.proc = &process{exited: make(chan struct{})}
	engine.mu.Unlock()
	t.Cleanup(func() {
		engine.mu.Lock()
		engine.proc = nil
		engine.mu.Unlock()
	})
	if err := engine.SetMode(ModeGlobal); err != nil {
		t.Fatal(err)
	}
	if got := patches.Load(); got != 1 {
		t.Fatalf("sent %d patches, want 1", got)
	}
	engine.background.Wait()
	if got := selections.Load(); got != 0 || closed.Load() != 1 {
		t.Fatalf("restored %d selectors, closed connections %d times", got, closed.Load())
	}
	if got := store.Snapshot().Settings.Mode; got != ModeGlobal {
		t.Fatalf("persisted mode = %q", got)
	}
}

// TestReplaceConfigsForcesListenerRecreate pins the zashboard/mihomo protocol:
// a normal reload is a path-only PUT, while a port change needs force=true.
func TestReplaceConfigsForcesListenerRecreate(t *testing.T) {
	var paths []string
	var forces []bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/configs" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode: %v", err)
		}
		paths = append(paths, body["path"])
		forces = append(forces, r.URL.Query().Get("force") == "true")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client, err := NewClient(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.ReplaceConfigs(context.Background(), "/home/gclash/config.yaml", false); err != nil {
		t.Fatal(err)
	}
	if err := client.ReplaceConfigs(context.Background(), "/home/gclash/config.yaml", true); err != nil {
		t.Fatal(err)
	}
	if len(paths) != 2 || paths[0] != "/home/gclash/config.yaml" || paths[1] != paths[0] {
		t.Fatalf("unexpected reload paths %#v", paths)
	}
	if forces[0] || !forces[1] {
		t.Fatalf("unexpected force flags %#v", forces)
	}
}

func TestTunStackSettings(t *testing.T) {
	state := State{Settings: DefaultSettings()}
	if got := state.Settings.TunStackOrDefault(); got != "mixed" {
		t.Fatalf("default stack = %q", got)
	}
	state.Settings.TunStack = "gvisor"
	config, err := BuildConfig(state)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(config, "stack: gvisor") {
		t.Fatalf("config does not use the chosen stack:\n%s", config)
	}
	// An unknown value falls back to mixed instead of reaching the core.
	state.Settings.TunStack = "bogus"
	if got := state.Settings.TunStackOrDefault(); got != "mixed" {
		t.Fatalf("bogus stack = %q", got)
	}
}

func TestBuildConfigPreservesGroupsAndDisabledSubscriptions(t *testing.T) {
	state := State{Settings: DefaultSettings(), Nodes: []Node{
		{ID: "hk", Name: "香港 01", Type: "ss", Server: "1.2.3.4", Port: 443, SubID: "s1"},
		{ID: "jp", Name: "日本 01", Type: "ss", Server: "5.6.7.8", Port: 443, SubID: "s2"},
	}, Subscriptions: []Subscription{
		{ID: "s1", Enabled: true, Groups: []Group{{Name: "香港", Type: "select", Proxies: []string{"香港 01"}}}},
		{ID: "s2", Enabled: false, Groups: []Group{{Name: "日本", Type: "select", Proxies: []string{"日本 01"}}}},
	}}
	config, err := BuildConfig(state)
	if err != nil {
		t.Fatal(err)
	}
	var document struct {
		Proxies []map[string]any `yaml:"proxies"`
		Groups  []struct {
			Name    string   `yaml:"name"`
			Proxies []string `yaml:"proxies"`
		} `yaml:"proxy-groups"`
	}
	if err := yaml.Unmarshal([]byte(config), &document); err != nil {
		t.Fatal(err)
	}
	if len(document.Proxies) != 1 || document.Proxies[0]["name"] != "香港 01" {
		t.Fatalf("disabled subscription leaked into config: %#v", document.Proxies)
	}
	if len(document.Groups) != 2 || document.Groups[0].Name != "香港" || len(document.Groups[0].Proxies) != 1 || document.Groups[0].Proxies[0] != "香港 01" {
		t.Fatalf("provider group was changed: %#v", document.Groups)
	}
}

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
		if group.Name == "香港" && len(group.Proxies) != 1 {
			t.Fatalf("provider group members were rewritten: %v", group.Proxies)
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

func TestRuntimeConfigProxyBatchesAndDownloadPrefix(t *testing.T) {
	state := State{
		Settings:    DefaultSettings(),
		RuleSources: []RuleSubscription{{Enabled: true, Format: "mrs", URL: "https://example.com/geosite-google.mrs"}},
	}
	const count = 67
	for i := count - 1; i >= 0; i-- {
		state.Nodes = append(state.Nodes, Node{
			Name: fmt.Sprintf("节点:%02d", i), Type: "http", Server: "example.com", Port: 8000 + i,
			Config: map[string]any{"password": "line one\nrules:\nline three", "headers": map[string]any{"X-Index": i}},
		})
	}
	config, err := buildConfig(state, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{config.text, config.text[:config.routingStart]} {
		var doc struct {
			Proxies []struct {
				Name, Password string
				Port           int
				Headers        map[string]int
			} `yaml:"proxies"`
			Groups    []Group                 `yaml:"proxy-groups"`
			DNS       map[string]any          `yaml:"dns"`
			Rules     []string                `yaml:"rules"`
			Providers map[string]ruleProvider `yaml:"rule-providers"`
		}
		if err := yaml.Unmarshal([]byte(text), &doc); err != nil {
			t.Fatal(err)
		}
		if len(doc.Proxies) != count || len(doc.Groups) != 1 || len(doc.Groups[0].Proxies) != count+1 || doc.DNS["enable"] != true {
			t.Fatal("incomplete proxy, group or DNS configuration")
		}
		for i, proxy := range doc.Proxies {
			if proxy.Name != fmt.Sprintf("节点:%02d", i) || proxy.Port != 8000+i || proxy.Headers["X-Index"] != i ||
				proxy.Password != "line one\nrules:\nline three" || doc.Groups[0].Proxies[i] != proxy.Name {
				t.Fatalf("proxy %d did not round trip: %+v", i, proxy)
			}
		}
		full := text == config.text
		if (len(doc.Rules) > 0) != full || (len(doc.Providers) > 0) != full {
			t.Fatalf("incorrect routing section in full config=%t", full)
		}
	}
}
