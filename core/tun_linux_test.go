package core

import (
	"bufio"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gclash/internal/tunhelper"
)

// Run inside a disposable network namespace with a dummy default uplink.
// Both the helper and mihomo see real TUN packets, without changing host routes.
func TestTunRoutesSelectedGroup(t *testing.T) {
	if os.Getenv("GCLASH_TUN_NETNS") != "1" {
		t.Skip("requires an isolated test namespace and a built TUN helper")
	}
	ifaces, err := net.Interfaces()
	if err != nil || len(ifaces) != 2 || ifaces[1].Name != "test-uplink" {
		t.Fatal("unexpected test namespace")
	}
	t.Setenv("GCLASH_NO_CORE", "")
	binary := coreBinary(t)
	store, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	// Use httptest's certificate and trust roots on the simulated HTTPS site.
	site := httptest.NewTLSServer(nil)
	defer site.Close()
	var nodes []Node
	for _, name := range []string{"A", "B"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodConnect {
				t.Errorf("expected CONNECT, got %s", r.Method)
				return
			}
			conn, rw, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
			io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
			if strings.HasSuffix(r.Host, ":443") {
				conn = tls.Server(conn, site.TLS)
				rw.Reader = bufio.NewReader(conn)
			}
			for {
				req, err := http.ReadRequest(rw.Reader)
				if err != nil {
					return
				}
				req.Body.Close()
				fmt.Fprintf(conn, "HTTP/1.1 200 OK\r\nContent-Length: 1\r\nX-Target: %s\r\n\r\n%s", r.Host, name)
				if req.Close {
					return
				}
			}
		}))
		defer server.Close()
		nodes = append(nodes, Node{ID: name, Name: name, Type: "http", Server: "127.0.0.1", Port: server.Listener.Addr().(*net.TCPAddr).Port})
	}
	if err := store.Update(func(state *State) error {
		state.Settings.MixedPort = freePort(t)
		state.Settings.CoreBinary = binary
		state.Settings.Controller = fmt.Sprintf("127.0.0.1:%d", freePort(t))
		state.Settings.LogLevel = "info"
		state.Settings.ExtraRules = []string{"DOMAIN,web.example.com,A"}
		state.Nodes = nodes
		state.Groups = []Group{{Type: "select", Name: "节点选择", Proxies: []string{"A", "B"}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(store)
	defer engine.Shutdown()
	useBridge := os.Getenv("GCLASH_TEST_BRIDGE") == "1"
	engine.tunComponent = &tunComponent{bridge: useBridge,
		ready: func() bool { return true }, installed: func() bool { return true },
		open: func(ctx context.Context, request tunhelper.Request) (*os.File, net.Conn, error) {
			path := filepath.Join(store.Dir(), "tun.sock")
			listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
			if err != nil {
				return nil, nil, err
			}
			defer listener.Close()
			go func() {
				conn, err := listener.AcceptUnix()
				if err != nil {
					return
				}
				defer conn.Close()
				fd, err := conn.File()
				if err != nil {
					return
				}
				defer fd.Close()
				helper := exec.Command(os.Getenv("GCLASH_TUN_HELPER"), "serve", "0")
				if useBridge {
					helper = exec.Command(os.Getenv("GCLASH_TUN_HELPER"), "-test.run", "^TestBridgeServer$")
				}
				helper.Stdin, helper.Stderr = fd, os.Stderr
				_ = helper.Run()
			}()
			if useBridge {
				conn, err := net.Dial("unix", path)
				if err != nil {
					return nil, nil, err
				}
				return tunhelper.ConnectBridge(ctx, conn, request)
			}
			return tunhelper.OpenAt(ctx, path, request)
		},
	}
	if os.Getenv("GCLASH_TUN_HELPER") == "" {
		engine.tunComponent = nil
	}
	if err := engine.Apply(); err != nil {
		t.Fatal(err)
	}
	checkSniffer := func(want bool) {
		t.Helper()
		config, err := engine.Client().Configs(t.Context())
		if err != nil || config.Sniffing != want {
			t.Fatalf("sniffing = %v, want %v (%v)", config.Sniffing, want, err)
		}
	}
	checkSniffer(false)
	if err := engine.SelectGroup("节点选择", "B"); err != nil {
		t.Log(engine.Config(), engine.ActiveGroups())
		t.Fatal(err)
	}
	if err := engine.SetTun(true); err != nil {
		t.Fatal(err)
	}
	checkSniffer(true)
	resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, "198.18.0.2:53")
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	ips, err := resolver.LookupNetIP(ctx, "ip4", "tun-test.example.com.")
	if err != nil || len(ips) != 1 || !strings.HasPrefix(ips[0].String(), "198.18.") {
		t.Fatalf("TUN DNS did not return a fake IP: %v, %v", ips, err)
	}
	t.Log("TUN DNS returned", ips[0])
	// Simulate cached DNS. The only source for the domain is Host or SNI.
	transport := &http.Transport{
		TLSClientConfig: site.Client().Transport.(*http.Transport).TLSClientConfig.Clone(),
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			ip := "203.0.113.26"
			if host == "tun-test.example.com" {
				ip = ips[0].String()
			}
			return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort(ip, port))
		},
	}
	browser := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	defer browser.CloseIdleConnections()
	request := func(url, target, want string) string {
		t.Helper()
		resp, err := browser.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil || string(data) != want || resp.Header.Get("X-Target") != target {
			t.Fatalf("%s reached %q via %q, want %s via %s (%v)", url, resp.Header.Get("X-Target"), data, target, want, err)
		}
		stats, err := engine.Client().Stats(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		for _, conn := range stats.Connections {
			if conn.Meta.Address() == target && len(conn.Chains) > 0 && conn.Chains[0] == want {
				return conn.ID
			}
		}
		t.Fatalf("missing %s via %s in connections: %+v", target, want, stats.Connections)
		return ""
	}
	webID := request("http://web.example.com", "web.example.com:80", "A")
	request("https://cache.example.com", "cache.example.com:443", "B")
	request("http://tun-test.example.com", "tun-test.example.com:80", "B")
	check := func(want string) {
		t.Helper()
		client := http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 5 * time.Second}
		resp, err := client.Get("http://203.0.113.25/")
		if err != nil {
			data, _ := os.ReadFile(engine.LogPath())
			t.Fatalf("TUN request: %v\n%s", err, data)
		}
		defer resp.Body.Close()
		data, _ := io.ReadAll(resp.Body)
		if strings.TrimSpace(string(data)) != want {
			t.Fatalf("got %q, want %s", data, want)
		}
		t.Logf("TUN request reached %s", want)
	}
	check("B")
	if err := engine.SelectGroup("节点选择", "A"); err != nil {
		t.Fatal(err)
	}
	request("https://cache.example.com", "cache.example.com:443", "A")
	request("http://tun-test.example.com", "tun-test.example.com:80", "A")
	if request("http://web.example.com", "web.example.com:80", "A") != webID {
		t.Fatal("switch interrupted a connection on an independent domain rule")
	}
	check("A")
	if err := engine.SelectGroup(GroupName, "A"); err != nil {
		t.Fatal(err)
	}
	if err := engine.SelectGroup("节点选择", "B"); err != nil {
		t.Fatal(err)
	}
	check("B")
	if err := engine.Apply(); err != nil {
		t.Fatal(err)
	}
	check("B")
	if err := engine.SetTun(false); err != nil {
		t.Fatal(err)
	}
	checkSniffer(false)
	if got := engine.GroupName(); got != "节点选择" {
		t.Fatalf("ordinary proxy default = %q, want 节点选择", got)
	}
	if err := engine.SetTun(true); err != nil {
		t.Fatal(err)
	}
	check("B")
	if err := engine.SetMode(ModeGlobal); err != nil {
		t.Fatal(err)
	}
	if err := engine.SelectGroup(GlobalModeGroup, "A"); err != nil {
		t.Fatal(err)
	}
	check("A")
	if err := engine.SetMode(ModeRule); err != nil {
		t.Fatal(err)
	}
	check("B")
	if err := engine.SetTun(false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 2*time.Second, func() bool { _, err := net.InterfaceByName("gclash-tun"); return err != nil })
}
