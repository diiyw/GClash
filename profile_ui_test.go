package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/onix-engine/onix/input"
	htmlui "github.com/onix-engine/onix/ui/html"
)

func TestProfileAndRuleEditorsUI(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, rt := openUI(t)
	event := func(ev htmlui.Event) {
		t.Helper()
		ev.Entity = page
		if err := rt.HandleHTMLEvent(ev); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
	}
	click := func(id string) { t.Helper(); event(htmlui.Event{ID: id, Kind: htmlui.EventClick}) }
	change := func(id, v string) { t.Helper(); event(htmlui.Event{ID: id, Kind: htmlui.EventChange, Value: v}) }
	save := func() {
		t.Helper()
		click("profile-save")
		for deadline := time.Now().Add(4 * time.Second); time.Now().Before(deadline); {
			settleUI(t, rt, world, 1)
			if _, ok := boundsOf(world, page, "profile-save"); !ok {
				return
			}
		}
		t.Fatal(serialize(t, world, page, "profile-status"))
	}
	click("nav-subs")
	click("sub-local")
	if rect, ok := boundsOf(world, page, "profile-yaml"); !ok || rect.Height < 120 {
		t.Fatalf("missing local editor %+v", rect)
	}
	change("profile-name", "local")
	change("profile-yaml", "proxies: [{name: demo, type: http, server: localhost, port: 80}]\nrules: ['DOMAIN,original.test,DIRECT']")
	save()
	click("sub-edit-0")
	if !strings.Contains(serialize(t, world, page, "profile-yaml"), "original.test") {
		t.Fatal("local editor missing source")
	}
	change("profile-name", "updated")
	save()
	click("sub-override-0")
	change("profile-yaml", "rules:\n  prepend: ['DOMAIN,override.test,REJECT']\n")
	save()
	click("nav-settings")
	click("settings-tab-network")
	click("network-override")
	click("profile-example")
	if !strings.Contains(serialize(t, world, page, "profile-yaml"), "fake-ip-filter") {
		t.Fatal("missing template")
	}
	click("profile-clear")
	change("profile-yaml", "dns: {enhanced-mode: redir-host}")
	save()
	state := readState(t)
	if state.Subscriptions[0].Name != "updated" || state.Settings.Overrides.DNS["enhanced-mode"] != "redir-host" {
		t.Fatal(state.Subscriptions[0].Name, state.Settings.Overrides)
	}
	click("nav-rules")
	if !strings.Contains(serialize(t, world, page, "rule-list"), "override.test") {
		t.Fatal("missing subscription patch")
	}
	for _, domain := range []string{"first.test", "second.test"} {
		click("rule-add")
		change("rule-content", domain)
		click("rule-dialog-save")
	}
	in, _ := world.GetResource[*input.State]()
	rightClick := func() {
		t.Helper()
		rect, ok := boundsOf(world, page, "extrarule-del-0")
		if !ok {
			t.Fatal("missing manual rule")
		}
		x, y := float64(rect.X-50), float64(rect.Y+rect.Height/2)
		in.PressMouse(input.MouseRight, x, y)
		settleUI(t, rt, world, 1)
		in.EndFrame()
		in.ReleaseMouse(input.MouseRight, x, y)
		in.EndFrame()
		if _, ok := boundsOf(world, page, "rule-menu-edit"); !ok {
			t.Fatal("missing context menu", serialize(t, world, page, "rule-menu"))
		}
	}
	rightClick()
	click("rule-menu-down")
	if !strings.Contains(readState(t).Settings.ExtraRules[0], "second.test") {
		t.Fatal("move failed")
	}
	rightClick()
	click("rule-menu-edit")
	change("rule-content", "edited.test")
	click("rule-dialog-save")
	if got := readState(t).Settings.ExtraRules; len(got) != 2 || got[0] != "DOMAIN-SUFFIX,edited.test,DIRECT" {
		t.Fatal(got)
	}

	from, _ := boundsOf(world, page, "extrarule-del-0")
	to, _ := boundsOf(world, page, "extrarule-del-1")
	in.PressMouse(input.MouseLeft, float64(from.X-50), float64(from.Y+from.Height/2))
	settleUI(t, rt, world, 1)
	in.EndFrame()
	in.ReleaseMouse(input.MouseLeft, float64(to.X-50), float64(to.Y+to.Height/2))
	settleUI(t, rt, world, 1)
	in.EndFrame()
	if got := readState(t).Settings.ExtraRules; got[1] != "DOMAIN-SUFFIX,edited.test,DIRECT" {
		t.Fatal("drag failed", got)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() != "Custom/1" {
			t.Error("custom UA missing")
		}
		fmt.Fprint(w, "proxies: [{name: remote, type: http, server: example.test, port: 80}]")
	}))
	defer server.Close()
	click("nav-subs")
	click("sub-advanced")
	change("profile-url", server.URL)
	change("profile-ua", "Custom/1")
	change("profile-interval", "35")
	change("profile-follow", "server")
	change("profile-route", "direct")
	save()
	sub := readState(t).Subscriptions[1]
	if sub.RefreshInterval() != 35*time.Minute || !sub.FollowInterval || sub.DownloadMode != "direct" {
		t.Fatal(sub)
	}
	click("sub-edit-1")
	change("profile-name", "custom")
	click("profile-up")
	settleUI(t, rt, world, 2)
	save()
	if got := readState(t).Subscriptions[0]; got.ID != sub.ID || got.Name != "custom" {
		t.Fatal("moving subscription lost edit", got)
	}
}
