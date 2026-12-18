package core

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeCoreScript answers `-v` the way mihomo does and exits.
const fakeCoreScript = `#!/bin/sh
if [ "$1" = "-v" ]; then
  echo "Mihomo Meta v9.9.9 linux amd64 with go1.24.0"
  exit 0
fi
exit 0
`

// gzippedScript packs the fake core the same way the release assets are packed.
func gzippedScript(t *testing.T) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	if _, err := writer.Write([]byte(fakeCoreScript)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

// zippedExe packs a fake core the way the Windows assets are packed.
func zippedExe(t *testing.T) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	entry, err := writer.Create("mihomo-windows-amd64.exe")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte("binary")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

// releaseServer serves a release document plus one downloadable archive.
func releaseServer(t *testing.T, name string, payload []byte) (*httptest.Server, *int) {
	t.Helper()
	downloads := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api":
			body := `{"tag_name":"v9.9.9","assets":[{"name":"` + name +
				`","browser_download_url":"http://` + r.Host + `/asset","size":` +
				itoa(len(payload)) + `}]}`
			_, _ = w.Write([]byte(body))
		case "/asset":
			downloads++
			_, _ = w.Write(payload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server, &downloads
}

// TestInstallerDownloadsCore walks the whole automatic install: release lookup,
// download, extract, version probe and the resulting ResolveBinary hit.
func TestInstallerDownloadsCore(t *testing.T) {
	home := t.TempDir()
	t.Setenv(CoreBinaryEnv, "")
	server, downloads := releaseServer(t, "mihomo-"+runtime.GOOS+"-"+runtime.GOARCH+"-v9.9.9.gz", gzippedScript(t))
	installer := NewInstaller(home)
	installer.apiURL = server.URL + "/api"

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if !installer.Start(ctx) {
		t.Fatal("install did not start")
	}
	if installer.Start(ctx) {
		t.Fatal("a second start must be refused while running")
	}
	if err := installer.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	state := installer.Status()
	if state.Failed || !state.Finished {
		t.Fatalf("install failed: %#v", state)
	}
	if state.Version != "v9.9.9" {
		t.Fatalf("version = %q", state.Version)
	}
	if state.Percent != 100 {
		t.Fatalf("progress did not finish: %v", state.Percent)
	}
	if *downloads != 1 {
		t.Fatalf("archive was downloaded %d times", *downloads)
	}
	binary := installer.BinaryPath()
	info, err := os.Stat(binary)
	if err != nil {
		t.Fatalf("binary was not installed: %v", err)
	}
	if info.Mode()&0o111 == 0 {
		t.Fatalf("installed binary is not executable: %v", info.Mode())
	}
	// The installed file has to be what ResolveBinary picks up next.
	found, err := ResolveBinary("", home)
	if err != nil {
		t.Fatal(err)
	}
	if found != binary {
		t.Fatalf("ResolveBinary = %q, want %q", found, binary)
	}
	version, err := CoreVersion(ctx, binary)
	if err != nil || version != "v9.9.9" {
		t.Fatalf("CoreVersion = %q, %v", version, err)
	}
	// No temporary files may be left behind.
	entries, err := os.ReadDir(home)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Name() != filepath.Base(binary) {
			t.Fatalf("leftover file after install: %s", entry.Name())
		}
	}
}

// TestInstallerReportsHTTPFailure keeps the UI informed when GitHub is down.
func TestInstallerReportsHTTPFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	installer := NewInstaller(t.TempDir())
	installer.apiURL = server.URL + "/api"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !installer.Start(ctx) {
		t.Fatal("install did not start")
	}
	_ = installer.Wait(ctx)
	state := installer.Status()
	if !state.Failed {
		t.Fatalf("expected a failure, got %#v", state)
	}
	if state.Message == "" {
		t.Fatal("failure carries no message")
	}
	if _, err := os.Stat(installer.BinaryPath()); err == nil {
		t.Fatal("a failed install must not leave a binary behind")
	}
}

// TestInstallerRejectsUnusableArchive covers a corrupt download.
func TestInstallerRejectsUnusableArchive(t *testing.T) {
	server, _ := releaseServer(t, "mihomo-"+runtime.GOOS+"-"+runtime.GOARCH+"-v9.9.9.gz", []byte("not a gzip stream"))
	installer := NewInstaller(t.TempDir())
	installer.apiURL = server.URL + "/api"
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if !installer.Start(ctx) {
		t.Fatal("install did not start")
	}
	_ = installer.Wait(ctx)
	if state := installer.Status(); !state.Failed {
		t.Fatalf("corrupt archive was accepted: %#v", state)
	}
}

// TestInstallerDownloadsWindowsZip exercises format detection on the temporary
// download, even when the download URL has no extension.
func TestInstallerDownloadsWindowsZip(t *testing.T) {
	dir := t.TempDir()
	const name = "mihomo-windows-amd64-v9.9.9.zip"
	server, _ := releaseServer(t, name, zippedExe(t))
	installer := NewInstaller(dir)
	archive, err := installer.download(t.Context(), asset{Name: name, URL: server.URL + "/asset"})
	if err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(dir, "mihomo.exe")
	path, err := extractBinary(archive, dest)
	if err != nil {
		t.Fatal(err)
	}
	if path != dest {
		t.Fatalf("path = %q", path)
	}
	content, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "binary" {
		t.Fatalf("content = %q", content)
	}
}

// TestPickAssetMatchesPlatform locks down the asset naming rules.
func TestPickAssetMatchesPlatform(t *testing.T) {
	assets := []asset{
		{Name: "mihomo-linux-amd64-v1-go120-v1.19.33.gz"},
		{Name: "mihomo-linux-amd64-compatible-v1.19.33.gz"},
		{Name: "mihomo-linux-amd64-v3-v1.19.33.gz"},
		{Name: "mihomo-linux-amd64-v1.19.33.deb"},
		{Name: "mihomo-linux-arm64-v1.19.33.gz"},
		{Name: "mihomo-windows-amd64-v1.19.33.zip"},
		{Name: "mihomo-darwin-arm64-v1.19.33.gz"},
		{Name: "mihomo-linux-armv7-v1.19.33.gz"},
	}
	cases := []struct {
		target platform
		want   string
	}{
		{platform{goos: "linux", goarch: "amd64"}, "mihomo-linux-amd64-compatible-v1.19.33.gz"},
		{platform{goos: "linux", goarch: "arm64"}, "mihomo-linux-arm64-v1.19.33.gz"},
		{platform{goos: "windows", goarch: "amd64"}, "mihomo-windows-amd64-v1.19.33.zip"},
		{platform{goos: "darwin", goarch: "arm64"}, "mihomo-darwin-arm64-v1.19.33.gz"},
		{platform{goos: "linux", goarch: "arm", goarm: "7"}, "mihomo-linux-armv7-v1.19.33.gz"},
	}
	for _, test := range cases {
		choice, err := pickAsset(assets, test.target)
		if err != nil {
			t.Fatalf("%s/%s: %v", test.target.goos, test.target.goarch, err)
		}
		if choice.Name != test.want {
			t.Fatalf("%s/%s picked %q, want %q", test.target.goos, test.target.goarch, choice.Name, test.want)
		}
	}
	if _, err := pickAsset(assets, platform{goos: "plan9", goarch: "mips"}); err == nil {
		t.Fatal("an unsupported platform must report a clear error")
	}
}

// TestEngineInstallsMissingCore covers the path the UI uses on first launch.
func TestEngineInstallsMissingCore(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GCLASH_HOME", home)
	t.Setenv(CoreBinaryEnv, "")
	t.Setenv("PATH", t.TempDir())
	t.Setenv(ReleaseAPIEnv, "")
	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	settings := DefaultSettings()
	settings.Controller = "127.0.0.1:" + itoa(freePort(t))
	if err := store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	server, _ := releaseServer(t, "mihomo-"+runtime.GOOS+"-"+runtime.GOARCH+"-v9.9.9.gz", gzippedScript(t))
	engine := NewEngine(store)
	engine.install = NewInstaller(home)
	engine.install.apiURL = server.URL + "/api"
	if !engine.MissingCore() {
		t.Fatal("the test starts without a core")
	}
	// The fake core cannot serve the API, so Apply must fail after installing;
	// what matters is that the binary landed and the version was detected.
	_ = engine.InstallCore(context.Background())
	if _, err := os.Stat(engine.install.BinaryPath()); err != nil {
		t.Fatalf("core was not installed: %v", err)
	}
	if engine.MissingCore() {
		t.Fatal("MissingCore still reports nothing after the install")
	}
	if version := engine.RuntimeVersion(); version != "v9.9.9" {
		t.Fatalf("RuntimeVersion = %q", version)
	}
	_ = engine.Shutdown()
}

// writeFakeCore installs a script that answers `-v` with the given version.
func writeFakeCore(t *testing.T, dir, version string) string {
	t.Helper()
	path := filepath.Join(dir, "mihomo")
	script := "#!/bin/sh\necho \"Mihomo Meta " + version + " linux amd64\"\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestInstallerSkipsSameVersion keeps a repeat install from downloading the
// same build again: only the now tiny release lookup is repeated.
func TestInstallerSkipsSameVersion(t *testing.T) {
	home := t.TempDir()
	existing := writeFakeCore(t, home, "v9.9.9")
	before, err := os.Stat(existing)
	if err != nil {
		t.Fatal(err)
	}
	server, downloads := releaseServer(t, "mihomo-"+runtime.GOOS+"-"+runtime.GOARCH+"-v9.9.9.gz", gzippedScript(t))
	installer := NewInstaller(home)
	installer.apiURL = server.URL + "/api"

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if !installer.Start(ctx) {
		t.Fatal("install did not start")
	}
	if err := installer.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	state := installer.Status()
	if state.Failed {
		t.Fatalf("install failed: %#v", state)
	}
	if !state.Reused {
		t.Fatalf("the existing core was not reused: %#v", state)
	}
	if *downloads != 0 {
		t.Fatalf("archive was downloaded %d times, want 0", *downloads)
	}
	after, err := os.Stat(existing)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatal("the existing binary was rewritten")
	}
	if state.Percent != 100 {
		t.Fatalf("reuse should report a finished progress, got %v", state.Percent)
	}
}

// TestInstallerReplacesOlderVersion covers the upgrade path: a different local
// version still triggers a download.
func TestInstallerReplacesOlderVersion(t *testing.T) {
	home := t.TempDir()
	writeFakeCore(t, home, "v0.0.1")
	server, downloads := releaseServer(t, "mihomo-"+runtime.GOOS+"-"+runtime.GOARCH+"-v9.9.9.gz", gzippedScript(t))
	installer := NewInstaller(home)
	installer.apiURL = server.URL + "/api"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if !installer.Start(ctx) {
		t.Fatal("install did not start")
	}
	if err := installer.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	state := installer.Status()
	if state.Failed || state.Reused {
		t.Fatalf("an older core must be replaced: %#v", state)
	}
	if *downloads != 1 {
		t.Fatalf("archive was downloaded %d times, want 1", *downloads)
	}
	version, err := CoreVersion(ctx, installer.BinaryPath())
	if err != nil {
		t.Fatal(err)
	}
	if version != "v9.9.9" {
		t.Fatalf("installed version = %q", version)
	}
}

// TestInstallerReplacesUnusableBinary re-downloads when the file on disk is not
// a working executable.
func TestInstallerReplacesUnusableBinary(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "mihomo"), []byte("garbage"), 0o755); err != nil {
		t.Fatal(err)
	}
	server, downloads := releaseServer(t, "mihomo-"+runtime.GOOS+"-"+runtime.GOARCH+"-v9.9.9.gz", gzippedScript(t))
	installer := NewInstaller(home)
	installer.apiURL = server.URL + "/api"
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if !installer.Start(ctx) {
		t.Fatal("install did not start")
	}
	if err := installer.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	if state := installer.Status(); state.Failed || state.Reused {
		t.Fatalf("a broken core must be replaced: %#v", state)
	}
	if *downloads != 1 {
		t.Fatalf("archive was downloaded %d times, want 1", *downloads)
	}
}

// TestSameVersion tolerates a missing "v" prefix on either side.
func TestSameVersion(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"v1.19.33", "v1.19.33", true},
		{"1.19.33", "v1.19.33", true},
		{"v1.19.33", "1.19.33", true},
		{" v1.19.33 ", "v1.19.33", true},
		{"v1.19.32", "v1.19.33", false},
		{"", "v1.19.33", false},
	}
	for _, test := range cases {
		if got := sameVersion(test.a, test.b); got != test.want {
			t.Fatalf("sameVersion(%q, %q) = %v, want %v", test.a, test.b, got, test.want)
		}
	}
}

// TestClientMemoryStream reads the /memory event stream, skipping the synthetic
// first zero, which is the only place mihomo publishes the figure.
func TestClientMemoryStream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/memory" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		flusher := w.(http.Flusher)
		for _, line := range []string{
			`{"inuse":0,"oslimit":0}`,
			`{"inuse":41320448,"oslimit":0}`,
			`{"inuse":41324544,"oslimit":0}`,
		} {
			_, _ = w.Write([]byte(line + "\n"))
			flusher.Flush()
		}
		<-r.Context().Done()
	}))
	defer server.Close()
	client, err := NewClient(server.URL, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var seen []uint64
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = client.Memory(ctx, func(value MemoryValue) {
			seen = append(seen, value.Inuse)
			if len(seen) == 2 {
				cancel()
			}
		})
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the memory stream never reported")
	}
	if len(seen) != 2 {
		t.Fatalf("reported %d values, want 2: %v", len(seen), seen)
	}
	if seen[0] == 0 {
		t.Fatalf("the synthetic zero leaked through: %v", seen)
	}
	if seen[0] != 41320448 {
		t.Fatalf("unexpected first value %d", seen[0])
	}
}

// TestClientMemoryStreamSendsSecret checks the bearer token is used, since the
// stream is authenticated like every other endpoint.
func TestClientMemoryStreamSendsSecret(t *testing.T) {
	var auth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	client, err := NewClient(server.URL, "s3cret")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = client.Memory(ctx, func(MemoryValue) {})
	if auth != "Bearer s3cret" {
		t.Fatalf("authorization header = %q", auth)
	}
}

// TestProcessResidentMemory reads the RSS of a live process.
func TestProcessResidentMemory(t *testing.T) {
	size, err := processResidentMemory(os.Getpid())
	if err != nil {
		t.Skipf("resident memory is unavailable here: %v", err)
	}
	if size < 1<<20 {
		t.Fatalf("resident memory looks wrong: %d", size)
	}
}

// TestRefreshSubscriptionKeepsGroups loads a provider document over HTTP the
// way the 订阅管理 page does, then starts the core on the generated config.
func TestRefreshSubscriptionKeepsGroups(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a mihomo process")
	}
	binary := coreBinary(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(subscriptionDocument))
	}))
	defer server.Close()

	home := t.TempDir()
	t.Setenv("GCLASH_HOME", home)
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

	id, err := store.AddSubscription(Subscription{Name: "Lan", URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	nodes, err := engine.RefreshSubscription(ctx, id)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if len(nodes) != 2 {
		t.Fatalf("nodes = %d", len(nodes))
	}
	// Names stay exactly as the provider shipped them: the subscription label
	// is metadata, not part of a node name.
	state := store.Snapshot()
	stored := state.Subscriptions[0].Groups
	if len(stored) != 2 {
		t.Fatalf("stored groups = %d", len(stored))
	}
	if stored[0].Name != "先选前置节点" {
		t.Fatalf("group was renamed: %q", stored[0].Name)
	}
	if len(stored[0].Proxies) != 2 {
		t.Fatalf("group members = %v", stored[0].Proxies)
	}
	if stored[0].Proxies[0] != "Forward-香港" {
		t.Fatalf("member was renamed: %q", stored[0].Proxies[0])
	}
	for _, node := range state.Nodes {
		if strings.Contains(node.Name, "Lan · ") {
			t.Fatalf("the node name carries a subscription prefix: %q", node.Name)
		}
	}

	// The core has to stay up on this configuration.
	if err := engine.Apply(); err != nil {
		t.Fatalf("apply: %v", err)
	}
	waitFor(t, 20*time.Second, func() bool { return engine.Snapshot().Running })
	client := engine.Client()
	proxies, err := client.Proxies(ctx)
	if err != nil {
		t.Fatalf("proxies: %v", err)
	}
	group, ok := proxies["先选前置节点"]
	if !ok {
		names := make([]string, 0, len(proxies))
		for name := range proxies {
			names = append(names, name)
		}
		t.Fatalf("the subscription group is missing from the core: %v", names)
	}
	// Preserve the provider's upstream selector. Adding Socks5-OpenAI to the
	// group it dials through would let it select itself.
	if !slices.Equal(group.All, stored[0].Proxies) {
		t.Fatalf("upstream selector = %v, want %v", group.All, stored[0].Proxies)
	}
	for _, want := range []string{"Forward-香港", "Socks5-OpenAI", "DIRECT"} {
		if members := proxies[GroupName].All; !slices.Contains(members, want) {
			t.Fatalf("default group is missing %q: %v", want, members)
		}
	}
	// Every dialer-proxy the core accepted has to resolve, which is exactly
	// what mihomo validates at startup.
	for name, proxy := range proxies {
		if proxy.DialerProxy == "" {
			continue
		}
		if _, ok := proxies[proxy.DialerProxy]; !ok {
			t.Fatalf("%s points at a missing %q", name, proxy.DialerProxy)
		}
	}
}

// TestFetchFailureKeepsCoreRunning makes sure a broken subscription does not
// take the core down.
func TestFetchFailureKeepsCoreRunning(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("proxies: []\n"))
	}))
	defer server.Close()
	t.Setenv("GCLASH_HOME", t.TempDir())
	store, err := Open("")
	if err != nil {
		t.Fatal(err)
	}
	engine := NewEngine(store)
	t.Cleanup(func() { _ = engine.Shutdown() })
	id, err := store.AddSubscription(Subscription{Name: "bad", URL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := engine.RefreshSubscription(ctx, id); err == nil {
		t.Fatal("an empty subscription must fail")
	}
	state := store.Snapshot()
	if state.Subscriptions[0].LastError == "" {
		t.Fatal("the failure was not recorded on the subscription")
	}
	if len(state.Nodes) != 0 {
		t.Fatalf("a failed refresh stored %d nodes", len(state.Nodes))
	}
}
