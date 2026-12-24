package core

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSelectAppRelease(t *testing.T) {
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(nil))
	doc := release{Tag: "v0.10.0"}
	for _, suffix := range []string{"amd64.deb", "x64.msi", "amd64.pkg", "arm64.pkg", "arm64.dmg"} {
		doc.Assets = append(doc.Assets, asset{Name: "GClash_0.10.0_" + suffix, Size: 12, Digest: digest})
	}
	for _, tc := range []struct{ system, arch, suffix string }{
		{"linux", "amd64", "amd64.deb"}, {"windows", "amd64", "x64.msi"},
		{"darwin", "amd64", "amd64.pkg"}, {"darwin", "arm64", "arm64.pkg"},
	} {
		r, err := selectAppRelease(doc, "v0.9.9", tc.system, tc.arch)
		if err != nil || r == nil || !strings.HasSuffix(r.asset.Name, tc.suffix) {
			t.Fatalf("%+v: got %+v, %v", tc, r, err)
		}
	}
	for _, v := range []string{"v0.10.0", "v1.0.0", "v0.10.0+build"} {
		if r, err := selectAppRelease(doc, v, "linux", "amd64"); err != nil || r != nil {
			t.Fatalf("offered older/equal release to %s: %+v, %v", v, r, err)
		}
	}
	if r, err := selectAppRelease(doc, "v0.9.0", "linux", "arm64"); err == nil || r != nil {
		t.Fatal("offered a mismatched architecture")
	}
	for _, hidden := range []release{{Tag: doc.Tag, Draft: true}, {Tag: doc.Tag, Prerelease: true}, {Tag: "v0.10.0-beta.2"}} {
		if r, err := selectAppRelease(hidden, "v0.9.9", "linux", "amd64"); err != nil || r != nil {
			t.Fatal("offered an unpublished or prerelease version")
		}
	}
	doc.Assets[0].Digest = ""
	if r, err := selectAppRelease(doc, "v0.9.0", "linux", "amd64"); err == nil || r != nil {
		t.Fatal("accepted unverified asset")
	}
}

func TestAppDownloadVerificationAndRetry(t *testing.T) {
	payload := strings.Repeat("verified installer\n", 16000)
	dir := t.TempDir()
	handler := http.NewServeMux()
	server := httptest.NewServer(handler)
	defer server.Close()
	handler.HandleFunc("/complete", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, payload) })
	handler.HandleFunc("/short", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, payload[:30]) })
	handler.HandleFunc("/wrong", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, strings.ToUpper(payload)) })

	r := AppRelease{asset: asset{Name: "GClash_1.0.0_amd64.deb", Size: int64(len(payload)), Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(payload)))}}
	for _, endpoint := range []string{"/missing", "/wrong", "/short", "/complete"} {
		r.asset.URL = server.URL + endpoint
		last := -1
		path, err := r.Download(context.Background(), dir, func(percent int) {
			if percent <= last || percent > 100 {
				t.Fatalf("progress %d after %d", percent, last)
			}
			last = percent
		})
		files, readErr := os.ReadDir(dir)
		if readErr != nil {
			t.Fatal(readErr)
		}
		if endpoint != "/complete" {
			if err == nil || path != "" || len(files) != 0 || last == 100 {
				t.Fatalf("%s left an installable file: %s, %v", endpoint, path, err)
			}
			continue
		}
		data, readErr := os.ReadFile(path)
		if err != nil || readErr != nil || path != filepath.Join(dir, r.asset.Name) || string(data) != payload || last != 100 || len(files) != 1 {
			t.Fatalf("retry: %q %v %v %d", path, err, readErr, last)
		}
	}
}

func TestAppUpdateProxyRetry(t *testing.T) {
	suffix := map[string]string{
		"linux/amd64": "amd64.deb", "windows/amd64": "x64.msi",
		"darwin/arm64": "arm64.pkg", "darwin/amd64": "amd64.pkg",
	}[runtime.GOOS+"/"+runtime.GOARCH]
	if suffix == "" {
		t.Skip("no release installer for platform")
	}
	const payload = "verified installer"
	var direct, retries atomic.Int32
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		direct.Add(1)
		if r.URL.Path == "/latest" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Length", fmt.Sprint(len(payload)))
		fmt.Fprint(w, payload[:5])
	}))
	defer origin.Close()
	engine := engineWithProxy(t, func(w http.ResponseWriter, r *http.Request) {
		retries.Add(1)
		switch r.RequestURI {
		case origin.URL + "/latest":
			if r.UserAgent() != "GClash" || r.Header.Get("Accept") != "application/vnd.github+json" {
				t.Errorf("unexpected headers %v", r.Header)
			}
			fmt.Fprintf(w, `{"tag_name":"v999.0.0","assets":[{"name":"GClash_999.0.0_%s","browser_download_url":%q,"size":%d,"digest":"sha256:%x"}]}`,
				suffix, origin.URL+"/installer", len(payload), sha256.Sum256([]byte(payload)))
		case origin.URL + "/installer":
			fmt.Fprint(w, payload)
		default:
			t.Errorf("unexpected proxy request %q", r.RequestURI)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	release, err := checkAppUpdate(t.Context(), engine, origin.URL+"/latest")
	if err != nil || release == nil || release.Version != "v999.0.0" {
		t.Fatalf("check = %+v, %v", release, err)
	}
	dir := t.TempDir()
	var completed int
	var reset bool
	path, err := engine.DownloadAppUpdate(t.Context(), release, dir, func(p int) {
		if p == 0 {
			reset = true
		}
		if p == 100 {
			completed++
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := release.Verify(path); err != nil {
		t.Fatal(err)
	}
	if !reset {
		t.Fatal("proxy retry did not reset the interrupted download's progress")
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 || completed != 1 || direct.Load() != 2 || retries.Load() != 2 {
		t.Fatalf("files=%v err=%v completed=%d direct=%d retries=%d", files, err, completed, direct.Load(), retries.Load())
	}
}

func TestAppDownloadProxyFailure(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "wrong")
	}))
	defer origin.Close()
	var retries atomic.Int32
	engine := engineWithProxy(t, func(w http.ResponseWriter, r *http.Request) {
		retries.Add(1)
		fmt.Fprint(w, "other")
	})
	r := &AppRelease{asset: asset{URL: origin.URL, Name: "installer", Size: 5, Digest: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("right")))}}
	dir := t.TempDir()
	progress := func(p int) {
		if p == 100 {
			t.Fatal("reported completion for an invalid installer")
		}
	}
	path, err := engine.DownloadAppUpdate(t.Context(), r, dir, progress)
	if path != "" || err == nil || strings.Count(err.Error(), "校验失败") != 2 || retries.Load() != 1 {
		t.Fatalf("path=%q err=%v retries=%d", path, err, retries.Load())
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("files=%v err=%v", files, err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := engine.DownloadAppUpdate(ctx, r, dir, progress); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled download: %v", err)
	}
	blocked := filepath.Join(dir, "file")
	if err := os.WriteFile(blocked, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.DownloadAppUpdate(t.Context(), r, blocked, progress); err == nil || retries.Load() != 1 {
		t.Fatalf("local failure: %v, retries=%d", err, retries.Load())
	}
}
