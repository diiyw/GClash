package core

import (
	"context"
	"net"
	"os"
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
