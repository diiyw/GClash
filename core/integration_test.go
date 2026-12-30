package core

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// coreBinary returns a mihomo executable for the end to end test, or skips.
func coreBinary(t *testing.T) string {
	t.Helper()
	binary, err := ResolveBinary("", t.TempDir())
	if err != nil {
		t.Skipf("no mihomo binary available: %v", err)
	}
	return binary
}

// freePort asks the kernel for an unused TCP port.
func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func TestDownloadsUseRequestedNodes(t *testing.T) {
	if testing.Short() {
		t.Skip("starts mihomo processes")
	}
	t.Setenv(CoreBinaryEnv, coreBinary(t))
	reached := make(chan string, 2)
	nodeServer := func(name string, status string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodConnect {
				t.Errorf("expected upstream CONNECT, got %s", r.Method)
				return
			}
			select {
			case reached <- name:
			default:
				t.Error("unexpected extra connection")
			}
			conn, rw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
			_, _ = rw.WriteString("HTTP/1.1 200 Connection established\r\n\r\n")
			_ = rw.Flush()
			request, err := http.ReadRequest(rw.Reader)
			if err != nil {
				t.Error(err)
				return
			}
			if request.URL.Path != "/download" {
				t.Errorf("download path: %s", request.URL.Path)
			}
			_, _ = fmt.Fprintf(rw, "HTTP/1.1 %s\r\nContent-Length: 1024\r\n\r\n", status)
			_, _ = rw.WriteString(strings.Repeat("x", 1024))
			_ = rw.Flush()
		}))
	}
	good := nodeServer("good", "200 OK")
	defer good.Close()
	bad := nodeServer("bad", "502 Bad Gateway")
	defer bad.Close()

	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(state *State) error {
		state.Settings.MixedPort = freePort(t)
		state.Settings.Controller = "127.0.0.1:" + itoa(freePort(t))
		state.Settings.Mode = ModeDirect
		for _, node := range []struct {
			name   string
			server *httptest.Server
		}{{"good / 节点", good}, {"bad", bad}} {
			port := node.server.Listener.Addr().(*net.TCPAddr).Port
			state.Nodes = append(state.Nodes, Node{
				ID: node.name, Name: node.name, Type: "http", Server: "127.0.0.1", Port: port,
			})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(store)
	t.Cleanup(func() { _ = engine.Shutdown() })
	if err := engine.Apply(); err != nil {
		t.Fatal(err)
	}
	before := engine.GroupName()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	rates, err := engine.testDownloads(ctx, []string{"good / 节点", "bad", "DIRECT"}, "http://example.invalid/download", nil)
	if err != nil {
		t.Fatal(err)
	}
	if rates["good / 节点"] <= 0 || rates["bad"] != -1 || len(rates) != 2 {
		t.Fatalf("unexpected results: %v", rates)
	}
	var requests []string
	for len(reached) > 0 {
		requests = append(requests, <-reached)
	}
	if !slices.Equal(requests, []string{"good", "bad"}) {
		t.Fatalf("unexpected upstream requests: %v", requests)
	}

	if engine.GroupName() != before || engine.Snapshot().Mode != ModeDirect {
		t.Fatal("download test modified the live routing")
	}

	stopped, stop := context.WithCancel(ctx)
	defer stop()
	rates, err = engine.testDownloads(stopped, []string{"good / 节点", "bad"}, "http://example.invalid/download", func(completed, total int) {
		if completed != 1 || total != 2 {
			t.Errorf("unexpected progress: %d/%d", completed, total)
		}
		stop()
	})
	if !errors.Is(err, context.Canceled) || len(rates) != 1 || rates["good / 节点"] <= 0 {
		t.Fatalf("cancelled results = %v, error = %v", rates, err)
	}
}

func TestSubscriptionRuleProvidersReload(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a mihomo process")
	}
	t.Setenv(CoreBinaryEnv, coreBinary(t))
	t.Setenv("GCLASH_HOME", t.TempDir())
	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	settings := DefaultSettings()
	settings.MixedPort = freePort(t)
	settings.Controller = "127.0.0.1:" + itoa(freePort(t))
	if err := store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/claude.yaml" {
			_, _ = fmt.Fprintln(w, "payload:\n  - claude.example")
			return
		}
		_, _ = fmt.Fprintln(w, `proxies:
  - {name: local, type: socks5, server: 127.0.0.1, port: 1080}
proxy-groups:
  - {name: Claude, type: select, proxies: [local, DIRECT]}
rules:
  - RULE-SET,claude,Claude
  - AND,((RULE-SET,claude),(RULE-SET,inline)),Claude
  - RULE-SET,missing,Claude
  - NOT,((RULE-SET,missing)),Claude
rule-providers:
  claude:
    type: http
    behavior: domain
    url: http://`+r.Host+`/claude.yaml
    path: ./subscription-cache/claude.yaml
  inline: {type: inline, behavior: domain, payload: [example.com]}
  missing: {type: file, behavior: domain, path: ./missing.yaml}`)
	}))
	defer server.Close()
	id, err := store.AddSubscription(Subscription{
		URL: server.URL, Enabled: true, Rules: []string{"RULE-SET,claude,Claude"},
	})
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(store)
	t.Cleanup(func() { _ = engine.Shutdown() })
	if err := engine.Apply(); err != nil {
		t.Fatalf("apply legacy cache: %v", err)
	}
	pid, err := os.ReadFile(engine.pidPath())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := engine.RefreshSubscription(context.Background(), id); err != nil {
		t.Fatalf("refresh subscription: %v", err)
	}
	reopened, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	state := reopened.Snapshot()
	sub := state.Subscriptions[0]
	if len(sub.RuleProviders) != 2 {
		t.Fatalf("providers after reopen: %#v", sub.RuleProviders)
	}
	if config, err := BuildConfig(state); err != nil || config != engine.Config() {
		t.Fatalf("routing changed after reopen: %v", err)
	}
	claude := subscriptionRuleProviderName(sub, "claude")
	inline := subscriptionRuleProviderName(sub, "inline")
	if config := engine.Config(); !strings.Contains(config, "RULE-SET,"+claude+",Claude") ||
		!strings.Contains(config, "AND,((RULE-SET,"+claude+"),(RULE-SET,"+inline+")),Claude") ||
		strings.Contains(config, ",missing)") || strings.Contains(config, ",missing,") {
		t.Fatalf("generated rules did not resolve subscription providers:\n%s", config)
	}
	providers := engine.CoreRuleProviders()
	if providers[claude].RuleCount != 1 || providers[inline].RuleCount != 1 {
		log, _ := os.ReadFile(engine.LogPath())
		t.Fatalf("providers were not loaded: %#v\n%s", providers, log)
	}
	if err := store.SetSubscriptionEnabled(id, false); err != nil {
		t.Fatal(err)
	}
	if err := engine.Apply(); err != nil {
		t.Fatalf("disable subscription: %v", err)
	}
	if providers := engine.CoreRuleProviders(); len(providers) != 0 {
		t.Fatalf("disabled subscription still has providers: %#v", providers)
	}
	if after, err := os.ReadFile(engine.pidPath()); err != nil || string(after) != string(pid) {
		t.Fatalf("refresh or disable restarted mihomo: %q -> %q, %v", pid, after, err)
	}
}

// TestEngineRunsSeparateProcess checks the whole external process flow: the
// generated config is written, mihomo is spawned as a child, and mode, TUN and
// selector changes travel back through the RESTful API.
func TestEngineRunsSeparateProcess(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a mihomo process")
	}
	binary := coreBinary(t)
	t.Setenv("GCLASH_HOME", t.TempDir())
	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	settings := DefaultSettings()
	settings.MixedPort = freePort(t)
	settings.Controller = "127.0.0.1:" + itoa(freePort(t))
	settings.LogLevel = "error"
	if err := store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(state *State) error {
		state.Nodes = []Node{
			{ID: "a", Name: "local-socks", Type: "socks5", Server: "127.0.0.1", Port: 1080},
			{ID: "b", Name: "local-http", Type: "http", Server: "127.0.0.1", Port: 8080},
		}
		state.Groups = []Group{
			{Name: "Streaming", Type: "select", Proxies: []string{"local-socks", "local-http"}},
			{Name: "AI", Type: "select", Proxies: []string{"local-socks", "local-http"}},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	t.Setenv(CoreBinaryEnv, binary)
	engine := NewEngine(store)
	t.Cleanup(func() { _ = engine.Shutdown() })
	if version, err := engine.DetectVersion(); err != nil || version == "" {
		t.Fatalf("DetectVersion = %q, %v", version, err)
	}
	if err := engine.Apply(); err != nil {
		t.Fatal(err)
	}
	if !engine.ProcessAlive() {
		t.Fatal("core process is not running")
	}
	// The generated config and the log live in the core home directory.
	if _, err := os.Stat(engine.ConfigPath()); err != nil {
		t.Fatalf("config file: %v", err)
	}
	if _, err := os.Stat(engine.LogPath()); err != nil {
		t.Fatalf("log file: %v", err)
	}
	status := engine.Snapshot()
	if !status.Running || status.Version == "" {
		t.Fatalf("unexpected status %#v", status)
	}
	if !strings.HasPrefix(status.Version, "v") {
		t.Fatalf("version from the API looks wrong: %q", status.Version)
	}
	// The mixed port has to accept traffic, which proves the child process
	// owns the listener rather than the GUI.
	address := "127.0.0.1:" + itoa(settings.MixedPort)
	waitFor(t, 10*time.Second, func() bool {
		conn, err := net.DialTimeout("tcp", address, time.Second)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	})
	if err := engine.SetMode(ModeDirect); err != nil {
		t.Fatal(err)
	}
	if mode := engine.Snapshot().Mode; mode != ModeDirect {
		t.Fatalf("mode = %q, want direct", mode)
	}
	if err := engine.SelectGroup(GroupName, "local-http"); err != nil {
		t.Fatal(err)
	}
	if got := engine.GroupName(); got != "local-http" {
		t.Fatalf("selector = %q", got)
	}
	if err := engine.SelectGroup("Streaming", "local-socks"); err != nil {
		t.Fatal(err)
	}
	if err := engine.SelectGroup("AI", "local-http"); err != nil {
		t.Fatal(err)
	}
	active := engine.ActiveGroups()
	if active["Streaming"] != "local-socks" || active["AI"] != "local-http" || active[GroupName] != "local-http" {
		t.Fatalf("groups do not select independently: %#v", active)
	}
	// TUN needs root, so it has to fail cleanly instead of reporting success.
	if err := engine.SetTun(true); err == nil {
		t.Log("TUN was enabled, the test likely runs as root")
	} else if !strings.Contains(err.Error(), "TUN") {
		t.Fatalf("unexpected TUN error: %v", err)
	}
	if engine.Snapshot().Tun && os.Geteuid() != 0 {
		t.Fatal("TUN switch lied about its state")
	}
	// A reload must keep the same process alive.
	if err := engine.Apply(); err != nil {
		t.Fatal(err)
	}
	if !engine.ProcessAlive() {
		t.Fatal("reload killed the core process")
	}
	active = engine.ActiveGroups()
	if active["Streaming"] != "local-socks" || active["AI"] != "local-http" {
		t.Fatalf("reload lost independent group selections: %#v", active)
	}
	if err := engine.Shutdown(); err != nil {
		t.Fatal(err)
	}
	if engine.ProcessAlive() {
		t.Fatal("core process survived shutdown")
	}
}

func waitFor(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("condition was not met in time")
}

func TestShutdownCancelsReloadAndPreventsRestart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as the child process")
	}
	t.Setenv("GCLASH_NO_CORE", "")
	t.Setenv("GSETTINGS_BACKEND", "memory")
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(store.Dir(), "fake-core")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\n[ \"$1\" = -t ] && exit 0\nexec sleep 60\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	reloading := make(chan struct{})
	releaseReload := make(chan struct{})
	controller := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/version":
			_, _ = w.Write([]byte(`{"version":"v9.9.9"}`))
		case "/proxies":
			_, _ = w.Write([]byte(`{"proxies":{}}`))
		case "/configs":
			close(reloading)
			<-releaseReload
		default:
			http.NotFound(w, r)
		}
	}))
	defer controller.Close()
	defer close(releaseReload)
	settings := DefaultSettings()
	settings.CoreBinary = binary
	settings.Controller = strings.TrimPrefix(controller.URL, "http://")
	if err := store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(store)
	t.Cleanup(func() { _ = engine.Shutdown() })
	if err := engine.Apply(); err != nil {
		t.Fatal(err)
	}
	pid := engine.proc.command.Process.Pid
	reloadDone := make(chan error, 1)
	go func() { reloadDone <- engine.Apply() }()
	select {
	case <-reloading:
	case <-time.After(5 * time.Second):
		t.Fatal("core reload did not reach the controller")
	}
	shutdownDone := make(chan error, 1)
	go func() { shutdownDone <- engine.Shutdown() }()
	select {
	case err := <-shutdownDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown waited for the blocked reload")
	}
	select {
	case err := <-reloadDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("reload after shutdown started = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reload was not canceled")
	}
	for _, apply := range []func() error{engine.Apply, engine.RestartCore} {
		if err := apply(); !errors.Is(err, context.Canceled) {
			t.Fatalf("restart after shutdown = %v, want context.Canceled", err)
		}
	}
	if engine.ProcessAlive() || pidAlive(pid) {
		t.Fatalf("core process %d survived shutdown", pid)
	}
	if _, err := os.Stat(engine.pidPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("PID file after shutdown = %v, want os.ErrNotExist", err)
	}
}

func itoa(value int) string { return strconv.Itoa(value) }

// TestApplySurvivesMissingBinary keeps the GUI usable when the core is absent:
// the error must be reported instead of crashing.
func TestApplySurvivesMissingBinary(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv(CoreBinaryEnv, "")
	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	settings := DefaultSettings()
	settings.CoreBinary = "/nonexistent/mihomo"
	settings.Controller = "127.0.0.1:" + itoa(freePort(t))
	if err := store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "/nonexistent")
	engine := NewEngine(store)
	err = engine.Apply()
	if err == nil {
		t.Skip("a mihomo binary was found anyway")
	}
	if !strings.Contains(err.Error(), "mihomo") {
		t.Fatalf("unhelpful error: %v", err)
	}
	if status := engine.Snapshot(); status.Running {
		t.Fatal("engine claims to run without a binary")
	}
	// The config still has to be written so the user can inspect it.
	if engine.Config() == "" {
		t.Fatal("configuration was not rendered")
	}
}

// TestClientRequiresController rejects a settings value that cannot work.
func TestClientRequiresController(t *testing.T) {
	if _, err := NewClient("", ""); err == nil {
		t.Fatal("empty controller must be rejected")
	}
	client, err := NewClient("127.0.0.1:9090", "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	if client.Address() != "http://127.0.0.1:9090" {
		t.Fatalf("address = %q", client.Address())
	}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if _, err := client.Version(ctx); err == nil {
		t.Skip("something answers on port 9090")
	}
}

// Use local CONNECT endpoints to verify the route taken by a new request,
// independently of the controller's saved group names.
func TestSubscriptionMatchRouting(t *testing.T) {
	if testing.Short() {
		t.Skip("starts mihomo")
	}
	t.Setenv(CoreBinaryEnv, coreBinary(t))
	t.Setenv("GCLASH_NO_CORE", "")
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const jp, nl = "Japan 03", "Netherlands 02"
	var nodes []Node
	for _, name := range []string{jp, nl} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, rw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(3 * time.Second))
			fmt.Fprint(rw, "HTTP/1.1 200 Connection established\r\n\r\n")
			_ = rw.Flush()
			if _, err := http.ReadRequest(rw.Reader); err != nil {
				t.Error(err)
				return
			}
			fmt.Fprintf(rw, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(name), name)
			_ = rw.Flush()
		}))
		defer server.Close()
		nodes = append(nodes, Node{ID: name, Name: name, Type: "http", Server: "127.0.0.1", Port: server.Listener.Addr().(*net.TCPAddr).Port})
	}
	port := freePort(t)
	err = store.Update(func(s *State) error {
		s.Settings.Controller = "127.0.0.1:" + itoa(freePort(t))
		s.Settings.MixedPort = port
		s.Settings.Selected = jp
		s.Settings.GroupSelections = map[string]string{"节点选择": nl, "AI": jp}
		s.Nodes = nodes
		s.Subscriptions = []Subscription{{Enabled: true, Name: "profile",
			Groups: []Group{
				{Name: "节点选择", Type: "select", Proxies: []string{jp, nl, "欧洲", "AI"}},
				{Name: "欧洲", Type: "select", Proxies: []string{jp, nl}},
				{Name: "AI", Type: "select", Proxies: []string{jp, nl}},
			},
			Rules: []string{"DOMAIN,ai.example,AI", "MATCH,节点选择"},
		}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(store)
	defer engine.Shutdown()
	apply := func() {
		t.Helper()
		if err := engine.Apply(); err != nil {
			t.Fatal(err)
		}
	}
	pick := func(group, name string) {
		t.Helper()
		if err := engine.SelectGroup(group, name); err != nil {
			t.Fatal(err)
		}
	}
	proxy, err := url.Parse("http://127.0.0.1:" + itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	client := http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(proxy), DisableKeepAlives: true}, Timeout: 5 * time.Second}
	check := func(host, want string) {
		t.Helper()
		resp, err := client.Get("http://" + host + "/")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || string(data) != want {
			t.Fatalf("%s went through %q, want %q: %v, %+v", host, data, want, err, engine.ActiveGroups())
		}
	}
	apply()
	check("web.example", nl)
	check("ai.example", jp)
	pick("AI", nl)
	check("web.example", nl)
	pick("节点选择", jp)
	check("web.example", jp)
	check("ai.example", nl)
	pick("欧洲", nl)
	check("web.example", nl)
	if got := store.SettingsSnapshot(); got.GroupSelections["节点选择"] != "欧洲" || got.Selected != jp {
		t.Fatalf("wrong parent selected: %+v", got)
	}
	apply()
	check("web.example", nl)
	pick("节点选择", jp)
	if err := store.Update(func(s *State) error { s.Settings.DisableAutoFollow = true; return nil }); err != nil {
		t.Fatal(err)
	}
	pick("欧洲", nl)
	check("web.example", jp)
}

// A failed health check changes URLTest.Now without clearing URLTest.Fixed.
// Keep all requests on loopback and use REJECT as the unhealthy member.
func TestAutomaticGroupPinAndRecovery(t *testing.T) {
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
		w.WriteHeader(http.StatusNoContent)
	}))
	defer endpoint.Close()
	const parent, auto = "节点选择", "自动 选择"
	if err := store.Update(func(s *State) error {
		s.Settings.Controller = "127.0.0.1:" + itoa(freePort(t))
		s.Settings.MixedPort = freePort(t)
		s.Subscriptions = []Subscription{{Name: "test", Enabled: true, Groups: []Group{
			{Name: parent, Type: "select", Proxies: []string{"DIRECT", auto}},
			{Name: auto, Type: "url-test", Proxies: []string{"DIRECT", "REJECT"}, URL: endpoint.URL, Interval: 300},
		}, Rules: []string{"MATCH," + parent}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(store)
	defer engine.Shutdown()
	apply := func() {
		t.Helper()
		if err := engine.Apply(); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		if _, err := engine.Client().Delay(ctx, "REJECT", endpoint.URL, time.Second); err == nil {
			t.Fatal("REJECT unexpectedly passed the health check")
		}
	}
	pick := func(name, fixed string) {
		t.Helper()
		got, err := engine.PickGroup(auto, name)
		if err != nil || got.Fixed != fixed || got.Now != "DIRECT" {
			t.Fatalf("pick %q: got %+v, %v, want fixed=%q now=DIRECT", name, got, err, fixed)
		}
		reopened, err := Open(store.Dir())
		if err != nil {
			t.Fatal(err)
		}
		saved := reopened.SettingsSnapshot().GroupSelections
		if v, ok := saved[auto]; v != fixed || ok != (fixed != "") {
			t.Fatalf("saved %v, want pin %q", saved, fixed)
		}
	}
	apply()
	pick("REJECT", "REJECT")
	if groups := engine.ActiveGroups(); groups[parent] != auto || groups[auto] != "DIRECT" {
		t.Fatalf("parent did not follow actual automatic route: %v", groups)
	}
	if err := store.Update(func(s *State) error { s.Settings.TestURL = endpoint.URL; return nil }); err != nil {
		t.Fatal(err)
	}
	if results := engine.MeasureDelays(t.Context(), parent, []string{auto}); results[auto] <= 0 {
		t.Fatalf("nested group delay failed: %v", results)
	}
	if live := engine.LiveGroups()[auto]; live.Fixed != "REJECT" || live.TestURL != endpoint.URL {
		t.Fatalf("testing a nested group changed the pin or lost its URL: %+v", live)
	}
	apply()
	if got := engine.LiveGroups()[auto]; got.Fixed != "REJECT" {
		t.Fatalf("pin lost during reload: %+v", got)
	}
	if err := engine.SelectGroup(parent, "DIRECT"); err != nil {
		t.Fatal(err)
	}
	pick("REJECT", "")
	if got := engine.ActiveGroups()[parent]; got != "DIRECT" {
		t.Fatalf("unpin redirected parent to %s", got)
	}
	apply()
	if got := engine.LiveGroups()[auto]; got.Fixed != "" {
		t.Fatalf("pin restored after clearing it: %+v", got)
	}
	pick("DIRECT", "DIRECT")
	pick("DIRECT", "")
}
