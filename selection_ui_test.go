package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gclash/core"
	"github.com/onix-engine/onix/scene"
	htmlui "github.com/onix-engine/onix/ui/html"
)

func TestNestedPathAndModeSpecificGroups(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	store := seedGroupedNodes(t)
	if err := store.Update(func(s *core.State) error {
		s.Subscriptions[0].Groups = []core.Group{
			{Name: "入口|100%", Type: "select", Proxies: []string{"地区", "香港"}},
			{Name: "地区", Type: "select", Proxies: []string{"隐藏自动", "日本"}},
			{Name: "隐藏自动", Type: "url-test", Config: map[string]any{"hidden": true}, Proxies: []string{"美国", "日本"}},
			{Name: "视频", Type: "select", Proxies: []string{"香港", "日本"}},
		}
		s.Subscriptions[0].Rules = []string{"MATCH,入口|100%"}
		s.Settings.GroupSelections = map[string]string{"入口|100%": "地区", "地区": "隐藏自动", "隐藏自动": "美国"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	world, page, rt := openUI(t)
	click := func(id string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		settleUI(t, rt, world, 2)
	}
	for _, width := range []float32{470, 800, 1100} {
		world.InsertResource(scene.ViewportSize{Width: width, Height: 720})
		settleUI(t, rt, world, 2)
		var right float32
		for _, id := range []string{"overview-level-0", "overview-level-1", "overview-level-2"} {
			box, ok := boundsOf(world, page, id)
			if !ok || box.Width < 28 || box.Height < 18 || box.X < right || box.X+box.Width > width+1 {
				t.Fatalf("path %s at width %v bounds %+v", id, width, box)
			}
			right = box.X + box.Width
		}
	}
	if !strings.Contains(serialize(t, world, page, overviewPickID("美国")), "取消固定") {
		t.Fatal("expected the leaf pin")
	}
	click(overviewPickID("美国"))
	if readState(t).Settings.GroupSelections["隐藏自动"] != "" {
		t.Fatal("clearing nested pin failed")
	}
	click("overview-level-1")
	click(overviewPickID("日本"))
	if _, ok := htmlui.NodeByID(world, page, "overview-level-2"); ok {
		t.Error("previously selected child remained mounted")
	}
	click("nav-nodes")
	click("node-toggle-all")
	if _, ok := htmlui.NodeByID(world, page, "group-toggle-隐藏自动"); ok {
		t.Error("hidden group was exposed in rule mode")
	}
	click("pick-入口%7C100%25|n1")
	if readState(t).Settings.GroupSelections["入口|100%"] != "香港" {
		t.Fatal("delimiter corrupted group name")
	}
	click("mode-global")
	if _, ok := htmlui.NodeByID(world, page, "group-toggle-视频"); ok {
		t.Fatal("unrelated rule groups leaked into global mode")
	}
	for _, id := range []string{"pick-GLOBAL|builtin:DIRECT", "pick-GLOBAL|builtin:REJECT", "pick-GLOBAL|group:隐藏自动", "pick-GLOBAL|group:GCLASH"} {
		if _, ok := htmlui.NodeByID(world, page, id); !ok {
			t.Fatalf("missing GLOBAL member %s", id)
		}
	}
	click("pick-GLOBAL|group:隐藏自动")
	if _, ok := htmlui.NodeByID(world, page, "group-toggle-隐藏自动"); !ok {
		t.Fatal("selected GLOBAL subgroup did not open")
	}
	click("pick-隐藏自动|n2")
	s := readState(t).Settings
	if s.GroupSelections[core.GlobalModeGroup] != "隐藏自动" || s.GroupSelections["隐藏自动"] != "日本" || s.GroupSelections["入口|100%"] != "香港" {
		t.Fatalf("cross-mode choices %v", s.GroupSelections)
	}
	click("mode-direct")
	click("pick-GLOBAL|n3")
	if !strings.Contains(serialize(t, world, page, "node-list"), "直连模式") || readState(t).Settings.GroupSelections[core.GlobalModeGroup] != "隐藏自动" {
		t.Fatal("direct mode allowed selection")
	}
}

func TestGroupFilterAndURLSettings(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	seedGroupedNodes(t)
	world, page, rt := openUI(t)
	event := func(id string, kind htmlui.EventKind, value string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: kind, Value: value}); err != nil {
			t.Fatal(err)
		}
		settleUI(t, rt, world, 1)
	}
	click := func(id string) { event(id, htmlui.EventClick, "") }
	change := func(id, v string) { event(id, htmlui.EventChange, v) }
	click("nav-nodes")
	click("node-toggle-all")
	click("group-options-国内网站")
	click("group-regex")
	change("group-filter", "[")
	click("group-tools-save")
	if !strings.Contains(serialize(t, world, page, "group-tools-status"), "正则表达式无效") {
		t.Fatal("invalid expression was accepted")
	}
	change("group-filter", "^香")
	change("group-url", "file:///etc/bad")
	click("group-tools-save")
	if !strings.Contains(serialize(t, world, page, "group-tools-status"), "HTTP") {
		t.Fatal("invalid URL was accepted")
	}
	change("group-url", "https://example.net/204")
	click("group-tools-save")
	if readState(t).Settings.GroupTestURLs["国内网站"] != "https://example.net/204" {
		t.Fatal("missing group URL")
	}
	for id, want := range map[string]bool{"pick-国内网站|n1": true, "pick-国内网站|n2": false, "pick-海外AI|n2": true} {
		if _, ok := htmlui.NodeByID(world, page, id); ok != want {
			t.Errorf("%s visible=%v, want %v", id, ok, want)
		}
	}
	click("group-options-国内网站")
	click("group-tools-reset")
	click("group-tools-save")
	if readState(t).Settings.GroupTestURLs["国内网站"] != "" {
		t.Fatal("group URL did not reset")
	}
	if _, ok := htmlui.NodeByID(world, page, "pick-国内网站|n2"); !ok {
		t.Error("filter did not reset")
	}
	click("nav-settings")
	click("settings-tab-network")
	if !strings.Contains(serialize(t, world, page, "set-auto-delay"), `aria-checked="false"`) {
		t.Fatal("auto delay must be opt-in")
	}
	click("set-auto-delay")
	change("set-auto-delay-minutes", "7")
	click("set-save")
	waitForSettingsSave(t, rt, world, page)
	if s := readState(t).Settings; !s.AutoDelay || s.AutoDelayMinutes != 7 {
		t.Fatalf("unexpected auto-delay settings %t %d", s.AutoDelay, s.AutoDelayMinutes)
	}
}

func TestOverviewAutoDelayUsesLeaf(t *testing.T) {
	if testing.Short() || os.Getenv(core.CoreBinaryEnv) == "" {
		t.Skip("requires a real core")
	}
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "")
	var checks atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/leaf" {
			checks.Add(1)
		}
		w.WriteHeader(204)
	}))
	defer server.Close()
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(s *core.State) error {
		s.Settings.Controller = "127.0.0.1:" + strconv.Itoa(freeTCPPort(t))
		s.Settings.MixedPort = freeTCPPort(t)
		s.Settings.AutoDelay = true
		s.Settings.TestURL = server.URL + "/default"
		s.Settings.GroupTestURLs = map[string]string{"Leaf": server.URL + "/leaf"}
		s.Subscriptions = []core.Subscription{{ID: "s", Enabled: true, Groups: []core.Group{
			{Name: "Main", Type: "select", Proxies: []string{"Leaf", "REJECT"}},
			{Name: "Leaf", Type: "select", Config: map[string]any{"hidden": true}, Proxies: []string{"DIRECT", "REJECT"}},
		}, Rules: []string{"MATCH,Main"}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	world, page, rt := openUI(t)
	deadline := time.Now().Add(6 * time.Second)
	for checks.Load() == 0 && time.Now().Before(deadline) {
		settleUI(t, rt, world, 1)
	}
	if checks.Load() == 0 {
		t.Fatal("no automatic delay request for the active leaf")
	}
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "mode-direct", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	settleUI(t, rt, world, 2)
	before := checks.Load()
	settleUI(t, rt, world, 4)
	if checks.Load() != before {
		t.Error("continued automatic detection in direct mode")
	}
}

func TestGroupPreferencesSurviveReopenAndProfileSwitch(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	seedGroupedNodes(t)
	world, page, rt := openUI(t)
	event := func(id string, kind htmlui.EventKind, value string) {
		t.Helper()
		if _, ok := htmlui.NodeByID(world, page, id); !ok {
			t.Fatalf("missing control %s", id)
		}
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: kind, Value: value}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := rt.Update(1.0 / 60); err != nil {
				t.Fatal(err)
			}
			if err := htmlui.Sync(world); err != nil {
				t.Fatal(err)
			}
		}
	}
	click := func(id string) { t.Helper(); event(id, htmlui.EventClick, "") }
	check := func() {
		t.Helper()
		if _, ok := htmlui.NodeByID(world, page, "pick-国内网站|n1"); !ok {
			t.Fatal("lost open state")
		}
		if _, ok := htmlui.NodeByID(world, page, "pick-国内网站|n2"); ok {
			t.Fatal("lost filter")
		}
		if !strings.Contains(serialize(t, world, page, "group-sort-国内网站"), "group-sort-result.svg") {
			t.Fatal("lost sort")
		}
		if !strings.Contains(serialize(t, world, page, "pick-国内网站|n1"), "hidden") {
			t.Fatal("lost hide type")
		}
		click("group-options-国内网站")
		if !strings.Contains(serialize(t, world, page, "group-filter"), "^香") ||
			!strings.Contains(serialize(t, world, page, "group-regex"), `aria-pressed="true"`) ||
			!strings.Contains(serialize(t, world, page, "group-show-type"), `aria-pressed="false"`) ||
			!strings.Contains(serialize(t, world, page, "group-url"), "example.net") {
			t.Fatal("lost per-group settings")
		}
		click("group-tools-cancel")
	}
	click("nav-nodes")
	event("node-search", htmlui.EventChange, "日本")
	if _, ok := htmlui.NodeByID(world, page, "pick-国内网站|n2"); !ok {
		t.Fatal("search did not reveal matches in closed groups")
	}
	click("group-toggle-国内网站")
	if _, ok := htmlui.NodeByID(world, page, "pick-国内网站|n2"); ok {
		t.Fatal("cannot fold search results")
	}
	event("node-search", htmlui.EventChange, "")
	if _, ok := htmlui.NodeByID(world, page, "pick-海外AI|n2"); ok {
		t.Fatal("search overwrote the original fold state")
	}
	click("group-sort-国内网站")
	if _, ok := htmlui.NodeByID(world, page, "pick-国内网站|n1"); !ok {
		t.Fatal("sort did not expand the group")
	}
	click("group-options-国内网站")
	click("group-regex")
	click("group-show-type")
	event("group-filter", htmlui.EventChange, "^香")
	event("group-url", htmlui.EventChange, "https://example.net/204")
	click("group-tools-save")
	check()
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	world, page, rt = openUI(t)
	click("nav-nodes")
	check()
	click("nav-subs")
	click("sub-toggle-0")
	if s := readState(t).Settings; s.UIState["nodeOptions.国内网站"] != "" || s.UIState["nodeSort.国内网站"] != "" || len(s.GroupTestURLs) != 0 {
		t.Fatalf("profile inherited settings %v", s.UIState)
	}
	click("sub-toggle-0")
	click("nav-nodes")
	check()
	click("group-options-国内网站")
	event("group-filter", htmlui.EventChange, "^does-not-exist$")
	click("group-tools-save")
	for _, id := range []string{"group-ping-国内网站", "group-download-国内网站"} {
		if strings.Contains(serialize(t, world, page, id), "disabled") {
			t.Fatalf("empty search disabled %q", id)
		}
	}
}

func TestNodePositionSurvivesNavigationAndReopen(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(s *core.State) error {
		var names []string
		for i := range 300 {
			name := "node" + strconv.Itoa(i)
			names = append(names, name)
			s.Nodes = append(s.Nodes, core.Node{ID: name, Name: name, Type: "http", Server: "127.0.0.1", Port: 1})
		}
		for _, group := range []string{"First", "Next", "Last"} {
			s.Groups = append(s.Groups, core.Group{Name: group, Type: "select", Proxies: names})
		}
		s.Settings.UIState = map[string]string{"collapse.First": "0", "collapse.Next": "0", "collapse.Last": "0"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	world, page, rt := openUI(t)
	update := func() {
		t.Helper()
		for range 4 {
			if err := rt.Dispatch(); err != nil {
				t.Fatal(err)
			}
			if err := rt.Update(1.0 / 60); err != nil {
				t.Fatal(err)
			}
			if err := htmlui.Sync(world); err != nil {
				t.Fatal(err)
			}
		}
	}
	send := func(id, value string) {
		t.Helper()
		kind := htmlui.EventClick
		if id == "node-search" {
			kind = htmlui.EventChange
		}
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: kind, Value: value}); err != nil {
			t.Fatal(err)
		}
		update()
	}
	const outer, inner = "node-groups", "group-scroll-Last-2"
	offset := func(id string, set float32) float32 {
		t.Helper()
		pane, ok := htmlui.NodeByID(world, page, id)
		if !ok {
			t.Fatalf("missing pane %q", id)
		}
		area, ok := pane.ScrollContainer()
		if !ok {
			t.Fatalf("pane %q not scrollable", id)
		}
		if set >= 0 {
			state := world.GetMut[scene.UIScroll](area)
			state.Position[1] = -min(set, state.ContentSize.Y()-state.ViewportSize.Y())
			update()
		}
		return -world.GetRef[scene.UIScroll](area).Position[1]
	}
	send("nav-nodes", "")
	y, x := offset(outer, 10000), offset(inner, 10000)
	if x < 1000 || y < 10 {
		t.Fatalf("test did not overflow both lists: %v %v", y, x)
	}
	check := func(label string) {
		t.Helper()
		if a, b := offset(outer, -1), offset(inner, -1); a != y || b != x {
			t.Errorf("%s offsets %v/%v, want %v/%v", label, a, b, y, x)
		}
		if _, ok := htmlui.NodeByID(world, page, "pick-Last|node299"); !ok {
			t.Errorf("%s last member not mounted", label)
		}
	}
	check("initial")
	send("node-search", "node1")
	send("node-search", "")
	check("search cleared")
	send("nav-overview", "")
	send("mode-global", "")
	send("nav-nodes", "")
	if a := offset("group-scroll-GLOBAL-0", -1); a != 0 {
		t.Errorf("global inherited offset %v", a)
	}
	send("nav-overview", "")
	send("mode-rule", "")
	send("nav-nodes", "")
	check("returned")
	x = offset(inner, x-70)
	if err := rt.Close(); err != nil {
		t.Fatal(err)
	}
	world, page, rt = openUI(t)
	send("nav-nodes", "")
	check("reopened")
}
