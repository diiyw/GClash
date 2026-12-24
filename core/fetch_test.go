package core

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func engineWithProxy(t *testing.T, handler http.HandlerFunc) *Engine {
	t.Helper()
	proxy := httptest.NewServer(handler)
	t.Cleanup(proxy.Close)
	return &Engine{
		proc:        &process{exited: make(chan struct{})},
		appliedPort: proxy.Listener.Addr().(*net.TCPAddr).Port,
	}
}

func TestSubscriptionProxyRetry(t *testing.T) {
	for _, tc := range []struct {
		name        string
		firstOK     bool
		coreStopped bool
		proxyStatus int // zero means the proxy should receive no request
	}{
		{name: "first request succeeds", firstOK: true},
		{name: "interrupted body", proxyStatus: http.StatusOK},
		{name: "both attempts fail", proxyStatus: http.StatusBadGateway},
		{name: "core stopped", coreStopped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var firstCalls, proxyCalls atomic.Int32
			origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				firstCalls.Add(1)
				if tc.firstOK {
					io.WriteString(w, subscriptionDocument)
					return
				}
				// The headers arrive, but the connection closes partway through the body.
				w.Header().Set("Content-Length", "100")
				io.WriteString(w, "partial")
			}))
			defer origin.Close()
			sub := Subscription{URL: origin.URL + "/sub?token=test"}
			engine := engineWithProxy(t, func(w http.ResponseWriter, r *http.Request) {
				proxyCalls.Add(1)
				if r.RequestURI != sub.URL || r.UserAgent() != "GClash/1.0 (mihomo)" {
					t.Errorf("unexpected proxy request: %s, %q", r.RequestURI, r.UserAgent())
				}
				if tc.proxyStatus != http.StatusOK {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				w.Header().Set("Content-Disposition", "attachment; filename=retry.yaml")
				w.Header().Set("Subscription-Userinfo", "total=1024")
				io.WriteString(w, subscriptionDocument)
			})
			if tc.coreStopped {
				close(engine.proc.exited)
			}
			doc, file, info, err := engine.downloadSubscription(t.Context(), sub)
			var wantProxyCalls int32
			if tc.proxyStatus != 0 {
				wantProxyCalls = 1
			}
			if firstCalls.Load() != 1 || proxyCalls.Load() != wantProxyCalls {
				t.Fatalf("first requests = %d, proxy requests = %d", firstCalls.Load(), proxyCalls.Load())
			}
			switch {
			case tc.firstOK:
				if err != nil || len(doc.nodes) != 2 {
					t.Fatalf("first request: nodes=%d err=%v", len(doc.nodes), err)
				}
			case tc.proxyStatus == http.StatusOK:
				if err != nil || len(doc.nodes) != 2 || file != "retry.yaml" || info.Total != 1024 {
					t.Fatalf("retry: nodes=%d file=%q info=%+v err=%v", len(doc.nodes), file, info, err)
				}
			case tc.coreStopped:
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatalf("first request error = %v", err)
				}
			default:
				if !errors.Is(err, io.ErrUnexpectedEOF) || !strings.Contains(err.Error(), "HTTP 502") {
					t.Fatalf("combined error = %v", err)
				}
			}
		})
	}
}

func TestParseSubscriptionUserinfo(t *testing.T) {
	info := parseSubscriptionUserinfo("upload=1024; download=2048; total=10737418240; expire=1712345678")
	if info.Upload != 1024 || info.Download != 2048 || info.Total != 10737418240 || info.Expire != 1712345678 {
		t.Fatalf("userinfo = %#v", info)
	}
	// Missing or malformed parts must not zero out earlier ones.
	info = parseSubscriptionUserinfo("upload=5; download=; total=abc; expire")
	if info.Upload != 5 || info.Total != 0 || info.Expire != 0 {
		t.Fatalf("partial userinfo = %#v", info)
	}
	if parseSubscriptionUserinfo("") != (SubscriptionUserInfo{}) {
		t.Fatal("an empty header should parse to a zero value")
	}
}
