package core

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

const chainProfile = `proxies:
 - {name: entry, type: http, server: localhost, port: 8081, dialer-proxy: DIRECT}
 - {name: exit, type: socks5, server: localhost, port: 8082, password: test-secret-value, username: test-login}
rules: ["MATCH,exit"]
`

func TestChainAndPreview(t *testing.T) {
	e := editEngine(t)
	id, err := e.SaveSubscription(t.Context(), Subscription{Name: "chain", LocalYAML: chainProfile})
	if err != nil {
		t.Fatal(err)
	}
	nodes := e.store.NodeSnapshot().Nodes
	chain := ProxyChain{Enabled: true, Hops: []ChainHop{nodes[0].ChainHop(), nodes[1].ChainHop()}}
	if err = e.SetChain(chain); err != nil {
		t.Fatal(err)
	}
	if _, err = e.RefreshSubscription(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	check := func(wantEntry, wantExit any) {
		t.Helper()
		var config struct{ Proxies []map[string]any }
		if err := yaml.Unmarshal([]byte(e.Config()), &config); err != nil {
			t.Fatal(err)
		}
		if len(config.Proxies) < 2 || config.Proxies[0]["dialer-proxy"] != wantEntry || config.Proxies[1]["dialer-proxy"] != wantExit {
			t.Fatal(config.Proxies)
		}
	}
	check(nil, "entry")
	if e.store.Snapshot().Nodes[0].Config["dialer-proxy"] != "DIRECT" {
		t.Fatal("original dialer overwritten")
	}
	preview, err := e.ConfigPreview()
	if err != nil || !strings.Contains(e.Config(), "test-secret-value") || strings.Contains(preview, "test-secret-value") || strings.Contains(preview, "test-login") || !strings.Contains(preview, "dialer-proxy") {
		t.Fatal("preview redaction", err)
	}
	for _, invalid := range [][]ChainHop{chain.Hops[:1], {chain.Hops[0], chain.Hops[0]}, {chain.Hops[0], {Key: "missing"}}} {
		if err := e.SetChain(ProxyChain{true, invalid}); err == nil {
			t.Fatal("accepted invalid route")
		}
	}
	check(nil, "entry")
	chain.Enabled = false
	if err := e.SetChain(chain); err != nil {
		t.Fatal(err)
	}
	check("DIRECT", nil)
}

func TestNetworkOptions(t *testing.T) {
	e := editEngine(t)
	s := e.store.Snapshot()
	for _, n := range []NetworkOptions{{HTTP: s.Settings.MixedPort}, {SOCKS: 8888, HTTP: 8888}, {SOCKS: 65536}, {Host: "invalid:host"}, {PAC: true, Script: "bad"}, {Interface: "gclash/nonexistent"}} {
		s.Settings.Network = n
		if _, err := BuildConfig(s); err == nil {
			t.Fatal(n)
		}
	}
	list, err := net.Interfaces()
	if err != nil || len(list) == 0 {
		t.Skip("no interfaces")
	}
	s.Settings.Network = NetworkOptions{Interface: list[0].Name}
	cfg, err := BuildConfig(s)
	if err != nil || !strings.Contains(cfg, "interface-name: ") {
		t.Fatal("interface", err)
	}
}

func TestAdvancedLiveCore(t *testing.T) {
	if testing.Short() {
		t.Skip("starts mihomo")
	}
	t.Setenv(CoreBinaryEnv, coreBinary(t))
	t.Setenv("GCLASH_NO_CORE", "")
	e := editEngine(t)
	if err := e.EditSettings(func(s *Settings) {
		s.Controller = fmt.Sprintf("127.0.0.1:%d", freePort(t))
		s.MixedPort = freePort(t)
		s.Network.HTTP = freePort(t)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SaveSubscription(t.Context(), Subscription{Name: "chain", LocalYAML: chainProfile}); err != nil {
		t.Fatal(err)
	}
	e.Enabled = true
	if err := e.Apply(); err != nil {
		t.Fatal(err)
	}
	nodes := e.store.NodeSnapshot().Nodes
	if err := e.SetChain(ProxyChain{true, []ChainHop{nodes[0].ChainHop(), nodes[1].ChainHop()}}); err != nil {
		t.Fatal(err)
	}
	for _, port := range []int{freePort(t), 0} {
		if err := e.EditSettings(func(s *Settings) { s.Network.HTTP = 0; s.Network.SOCKS = port }); err != nil {
			t.Fatal(err)
		}
		cfg, err := e.Client().Configs(t.Context())
		if err != nil || cfg.HTTP != 0 || cfg.SOCKS != port {
			t.Fatal(cfg, err)
		}
	}
}

type checkTransport struct{}

func (checkTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	body := "ok"
	switch r.URL.Host {
	case "api.ipquery.io":
		if r.URL.Query().Get("format") == "json" {
			body = `{"ip":"192.0.2.9","location":{"country_code":"SG","state":"Singapore","city":"Singapore"},"isp":{"asn":"AS64496","org":"Example Networks"}}`
		}
	case "www.netflix.com":
		body = "80018499 og:title"
	case "www.youtube.com":
		body = "premium is not available"
	case "chatgpt.com":
		body = "challenge-platform"
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
}

func TestServiceChecks(t *testing.T) {
	got := runChecks(t.Context(), &http.Client{Transport: checkTransport{}})
	if len(got) != 6 || got[0].IP != "192.0.2.9" || got[0].Location != "SG · Singapore" || got[0].Org != "AS64496 Example Networks" {
		t.Fatalf("unexpected exit information: %+v", got)
	}
	for i, want := range []string{"可访问", "可访问", "可访问", "地区受限", "片目可访问", "解锁状态未知"} {
		if got[i].Summary != want || got[i].Accessible != (i != 3 && i != 5) || got[i].StatusCode != 200 || got[i].Err != nil {
			t.Errorf("check %d = %+v, want %s", i, got[i], want)
		}
	}
}

func TestIPQueryResponses(t *testing.T) {
	r := ExitCheck{Service: "IP", StatusCode: http.StatusOK}
	if _, ok := r.classify([]byte(`{"ip":"2001:db8::1","location":{"country":"Japan","city":"Tokyo"},"isp":{"isp":"Example ISP"}}`)); !ok ||
		r.IP != "2001:db8::1" || r.Location != "Japan · Tokyo" || r.Org != "Example ISP" {
		t.Fatalf("unexpected IPv6 result: %+v", r)
	}
	for _, tc := range []struct {
		code       int
		body, want string
	}{
		{http.StatusTooManyRequests, "Too Many Requests", "请求过多"},
		{http.StatusOK, `{"ip":"invalid"}`, "出口信息不可用"},
		{http.StatusOK, "<html>error</html>", "出口信息不可用"},
	} {
		r := ExitCheck{Service: "IP", StatusCode: tc.code}
		if summary, ok := r.classify([]byte(tc.body)); ok || summary != tc.want || r.IP != "" {
			t.Errorf("status %d: got %q, accessible=%v, IP=%q", tc.code, summary, ok, r.IP)
		}
	}
}

func TestWebDAVLifecycle(t *testing.T) {
	e := editEngine(t)
	store := e.store
	var mu sync.Mutex
	files := map[string][]byte{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if u, p, ok := r.BasicAuth(); !ok || u != "u" || p != "dav-password" {
			w.WriteHeader(401)
			return
		}
		name := path.Base(r.URL.Path)
		switch r.Method {
		case "PROPFIND":
			if r.Header.Get("Depth") != "1" {
				t.Error("missing Depth")
			}
			w.WriteHeader(207)
			fmt.Fprint(w, `<d:multistatus xmlns:d="DAV:"><d:response><d:href>/other.txt</d:href></d:response>`)
			for key := range files {
				fmt.Fprintf(w, "<d:response><d:href>/backups/%s</d:href></d:response>", key)
			}
			fmt.Fprint(w, "</d:multistatus>")
		case "PUT":
			b, _ := io.ReadAll(r.Body)
			if !bytes.HasPrefix(b, []byte(backupMagic)) || bytes.Contains(b, []byte("private-value")) {
				t.Error("expected encrypted upload")
			}
			files[name] = b
		case "GET":
			w.Write(files[name])
		default:
			w.WriteHeader(405)
		}
	}))
	defer server.Close()
	dav := WebDAV{URL: server.URL + "/backups", User: "u", Password: "dav-password", Passphrase: "not-in-export", Hours: 1}
	if err := store.SaveWebDAV(dav); err != nil || store.WebDAV() != dav {
		t.Fatal(err)
	}
	if err := e.EditSettings(func(s *Settings) { s.Secret = "private-value" }); err != nil {
		t.Fatal(err)
	}
	b, _ := store.ExportJSON()
	if bytes.Contains(b, []byte(dav.Password)) || bytes.Contains(b, []byte(dav.Passphrase)) {
		t.Fatal("leaked credentials")
	}
	name, err := dav.Upload(t.Context(), store)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := dav.List(t.Context()); err != nil || !slices.Equal(got, []string{name}) {
		t.Fatal(got, err)
	}
	if err := e.EditSettings(func(s *Settings) { s.Secret = "other"; s.CoreBinary = "local-only" }); err != nil {
		t.Fatal(err)
	}
	wrong := dav
	wrong.Passphrase = "wrong-password"
	if wrong.Restore(t.Context(), name, e) == nil || store.SettingsSnapshot().Secret != "other" {
		t.Fatal("wrong key accepted")
	}
	if err := dav.Restore(t.Context(), name, e); err != nil {
		t.Fatal(err)
	}
	if s := store.SettingsSnapshot(); s.Secret != "private-value" || s.CoreBinary != "local-only" {
		t.Fatal("restore lost local settings")
	}
	if b, err := os.ReadFile(store.BackupPath()); err != nil || !bytes.Contains(b, []byte("other")) {
		t.Fatal("missing backup", err)
	}
	e.BackupIfDue(t.Context(), time.Now())
	e.BackupIfDue(t.Context(), time.Now())
	if got, err := dav.List(t.Context()); len(got) != 2 || err != nil {
		t.Fatal(got, err)
	}
	if err := store.SaveWebDAV(WebDAV{}); err != nil || store.WebDAV().URL != "" {
		t.Fatal("credentials retained")
	}
}

// Both CONNECT proxies are loopback fixtures. Check the actual dial order
// at the TCP boundary, including clearing the override on disconnect.
func TestLiveChainRequests(t *testing.T) {
	if testing.Short() {
		t.Skip("starts mihomo")
	}
	t.Setenv(CoreBinaryEnv, coreBinary(t))
	t.Setenv("GCLASH_NO_CORE", "")
	var entries, exits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "arrived") }))
	defer target.Close()
	proxy := func(next string, counter *atomic.Int32) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != "CONNECT" || r.Host != next {
				http.Error(w, "unexpected target", 400)
				return
			}
			remote, err := net.DialTimeout("tcp", next, time.Second)
			if err != nil {
				http.Error(w, err.Error(), 502)
				return
			}
			defer remote.Close()
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer conn.Close()
			counter.Add(1)
			fmt.Fprint(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
			go func() { io.Copy(remote, conn); remote.Close() }()
			io.Copy(conn, remote)
		}))
	}
	exit := proxy(target.Listener.Addr().String(), &exits)
	defer exit.Close()
	entry := proxy(exit.Listener.Addr().String(), &entries)
	defer entry.Close()
	e := editEngine(t)
	settings := e.store.SettingsSnapshot()
	settings.MixedPort = freePort(t)
	settings.Controller = "127.0.0.1:" + itoa(freePort(t))
	if err := e.ApplySettings(settings); err != nil {
		t.Fatal(err)
	}
	doc := fmt.Sprintf(`proxies:
 - {name: entry, type: http, server: 127.0.0.1, port: %d}
 - {name: exit, type: http, server: 127.0.0.1, port: %d}
rules: ["IP-CIDR,127.0.0.1/32,exit,no-resolve","MATCH,exit"]
`, entry.Listener.Addr().(*net.TCPAddr).Port, exit.Listener.Addr().(*net.TCPAddr).Port)
	if _, err := e.SaveSubscription(t.Context(), Subscription{Name: "loopback", LocalYAML: doc}); err != nil {
		t.Fatal(err)
	}
	nodes := e.store.NodeSnapshot().Nodes
	chain := ProxyChain{Enabled: true, Hops: []ChainHop{nodes[0].ChainHop(), nodes[1].ChainHop()}}
	e.Enabled = true
	client := http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: settings.ProxyAddress()}), DisableKeepAlives: true}}
	for i := range 2 {
		if err := e.SetChain(chain); err != nil {
			t.Fatal(err)
		}
		res, err := client.Get(target.URL)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || string(b) != "arrived" || entries.Load() != 1 || exits.Load() != int32(i+1) {
			t.Fatalf("response %q, %v, entry=%d exit=%d", b, err, entries.Load(), exits.Load())
		}
		chain.Enabled = false
	}
}
