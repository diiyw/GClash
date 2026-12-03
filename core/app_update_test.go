package core

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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
