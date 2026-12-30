package core

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestPACGuardAndOwnership(t *testing.T) {
	store := isolatedProxy(t)
	settings := store.SettingsSnapshot()
	settings.Network = NetworkOptions{Host: "localhost", PAC: true, Guard: true, Script: `function FindProxyForURL(url, host) {return "PROXY {{proxy}}";}`}
	if err := store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	e := NewEngine(store)
	t.Cleanup(func() { _ = e.Shutdown() })
	if !testing.Short() {
		t.Setenv(CoreBinaryEnv, coreBinary(t))
		settings.Controller = "127.0.0.1:" + itoa(freePort(t))
		settings.MixedPort = freePort(t)
		if err := store.SetSettings(settings); err != nil {
			t.Fatal(err)
		}
		if err := e.Apply(); err != nil {
			t.Fatal(err)
		}
	} else if err := e.applySystemProxy(settings); err != nil {
		t.Fatal(err)
	}
	checkProxyMode(t, "auto")
	addr, err := getGSettings(proxySchema, "autoconfig-url")
	if err != nil || !strings.HasPrefix(addr, "http://127.0.0.1:") {
		t.Fatal(addr, err)
	}
	res, err := http.Get(addr)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || !strings.Contains(string(b), "PROXY "+settings.ProxyAddress()) || res.Header.Get("Content-Type") != "application/x-ns-proxy-autoconfig" {
		t.Fatal(string(b), err)
	}
	if !testing.Short() {
		if err := setGNOMEProxyMode("none"); err != nil {
			t.Fatal(err)
		}
		e.GuardSystemProxy()
		checkProxyMode(t, "auto")
	}
	settings.Network.PAC = false
	if err := e.applySystemProxy(settings); err != nil {
		t.Fatal(err)
	}
	checkProxyMode(t, "manual")
	if got, _ := getGSettings(proxySchema, "autoconfig-url"); got != "" {
		t.Fatal(got)
	}
	if got, _ := getGSettings(proxySchemas[0], "host"); got != "localhost" {
		t.Fatal(got)
	}
	settings.Network.PAC = true
	if err := e.applySystemProxy(settings); err != nil {
		t.Fatal(err)
	}
	if err := runGSettings("set", proxySchema, "autoconfig-url", "https://example.test/proxy.pac"); err != nil {
		t.Fatal(err)
	}
	if err := e.Shutdown(); err != nil {
		t.Fatal(err)
	}
	checkProxyMode(t, "auto")
	if got, _ := getGSettings(proxySchema, "autoconfig-url"); got != "https://example.test/proxy.pac" {
		t.Fatal(got)
	}
}
