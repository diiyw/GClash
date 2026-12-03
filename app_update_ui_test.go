package main

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/onix-engine/onix/module"
	htmlui "github.com/onix-engine/onix/ui/html"
)

type updateTransport func(*http.Request) (*http.Response, error)

func (f updateTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAppUpdateUI(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GCLASH_HOME", dir)
	t.Setenv("GCLASH_NO_CORE", "1")
	suffix := map[string]string{"linux/amd64": "amd64.deb", "windows/amd64": "x64.msi", "darwin/arm64": "arm64.pkg", "darwin/amd64": "amd64.pkg"}[runtime.GOOS+"/"+runtime.GOARCH]
	if suffix == "" {
		t.Skip("no release installer for platform")
	}
	name := "GClash_2.10.0_" + suffix
	remainder := make(chan struct{})
	finish := sync.OnceFunc(func() { close(remainder) })
	mux := http.NewServeMux()
	server := httptest.NewServer(mux)
	defer server.Close()
	defer finish()
	mux.HandleFunc("/repos/diiyw/GClash/releases/latest", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"tag_name":"v2.10.0","assets":[{"name":%q,"browser_download_url":%q,"size":8,"digest":"sha256:%x"}]}`, name, server.URL+"/download", sha256.Sum256([]byte("download")))
	})
	mux.HandleFunc("/download", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "down")
		w.(http.Flusher).Flush()
		<-remainder
		fmt.Fprint(w, "load")
	})
	// Keep both the production API path and the streamed asset request in play.
	base, _ := url.Parse(server.URL)
	oldClient := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: updateTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "api.github.com" {
			r = r.Clone(r.Context())
			r.URL.Scheme, r.URL.Host = base.Scheme, base.Host
		}
		return http.DefaultTransport.RoundTrip(r)
	})}
	defer func() { http.DefaultClient = oldClient }()
	closed := false
	world, page, rt := openUIWithHost(t, &module.Host{RequestClose: func() { closed = true }})
	click := func(id string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
	}
	waitFor := func(id, content string) {
		t.Helper()
		for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
			if err := rt.Update(1.0 / 60); err != nil {
				t.Fatal(err)
			}
			if err := htmlui.Sync(world); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(serialize(t, world, page, id), content) {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("%s: wanted %q in %s", id, content, serialize(t, world, page, id))
	}
	waitFor("app-update-message", "v2.10.0")
	click("app-update-later")
	waitFor("app-update-banner", `hidden=""`)
	click("nav-settings")
	click("app-update-check")
	if box, ok := boundsOf(world, page, "app-update-action"); !ok || box.Width == 0 {
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
		if box, ok = boundsOf(world, page, "app-update-action"); !ok || box.Width == 0 {
			t.Fatal("update action is hidden")
		}
	}
	click("app-update-action")
	waitFor("app-update-bar", "width:50%")
	waitFor("app-update-action", `hidden=""`)
	finish()
	waitFor("app-update-action", "立即安装")
	if err := os.WriteFile(filepath.Join(dir, "updates", name), []byte("modified"), 0600); err != nil {
		t.Fatal(err)
	}
	click("app-update-action")
	waitFor("app-update-message", "重新下载")
	if closed {
		t.Fatal("closed the application with an invalid installer")
	}
}
