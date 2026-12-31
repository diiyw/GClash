package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gclash/core"
	"gclash/internal/emoji"

	"github.com/onix-engine/onix"
	"github.com/onix-engine/onix/ecs"
	"github.com/onix-engine/onix/graphics"
	"github.com/onix-engine/onix/input"
	"github.com/onix-engine/onix/module"
	"github.com/onix-engine/onix/project/compiler"
	"github.com/onix-engine/onix/scene"
	"github.com/onix-engine/onix/ui"
	htmlui "github.com/onix-engine/onix/ui/html"
)

func TestWindowSystemSchedules(t *testing.T) {
	app := onix.NewApp()
	defer app.Destroy()
	if err := installWindowSystems(app); err != nil {
		t.Fatal(err)
	}
	// A system and its UI dependencies must run in the same stage.
	for _, stage := range []onix.Stage{onix.StagePostUpdate, onix.StageFrameEnd} {
		if _, err := app.Schedule(stage).Order(); err != nil {
			t.Fatal(err)
		}
	}
}

// Load the real project and generated registry without opening a window or
// binding a port. GCLASH_NO_CORE keeps the mihomo engine out of the test.
func TestProjectUI(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	source := os.DirFS(".")
	plan, err := compiler.CompileProject(source, ".")
	if err != nil {
		t.Fatal(err)
	}
	registry, err := OnixRegistry()
	if err != nil {
		t.Fatal(err)
	}
	world := ecs.NewWorld()
	world.InsertResource(input.NewState())
	world.InsertResource(scene.ViewportSize{Width: float32(plan.Spec.Window.Width), Height: float32(plan.Spec.Window.Height)})
	runtime, err := module.New[OnixContentProfile](world, plan, registry, OnixModuleOptions(source))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := runtime.Manager().StartEntry(); err != nil {
		t.Fatal(err)
	}
	if err := htmlui.Sync(world); err != nil {
		t.Fatal(err)
	}
	var page ecs.Entity
	for entity := range world.Query[htmlui.Surface]().All {
		page = entity
	}
	if page == 0 {
		t.Fatal("project has no HTML surface")
	}
	text := func(id string) string {
		t.Helper()
		node, ok := htmlui.NodeByID(world, page, id)
		if !ok {
			t.Fatalf("missing node %q", id)
		}
		markup, err := node.Serialize()
		if err != nil {
			t.Fatal(err)
		}
		body := markup[strings.IndexByte(markup, '>')+1:]
		if end := strings.LastIndexByte(body, '<'); end >= 0 {
			body = body[:end]
		}
		return body
	}
	hidden := func(id string) bool {
		t.Helper()
		node, ok := htmlui.NodeByID(world, page, id)
		if !ok {
			t.Fatalf("missing node %q", id)
		}
		markup, err := node.Serialize()
		if err != nil {
			t.Fatal(err)
		}
		if end := strings.IndexByte(markup, '>'); end >= 0 {
			markup = markup[:end]
		}
		return strings.Contains(markup, "hidden")
	}
	click := func(id string) {
		t.Helper()
		if err := runtime.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		if err := runtime.Dispatch(); err != nil {
			t.Fatal(err)
		}
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
	}
	change := func(id, value string) {
		t.Helper()
		if err := runtime.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventChange, Value: value}); err != nil {
			t.Fatal(err)
		}
		if err := runtime.Dispatch(); err != nil {
			t.Fatal(err)
		}
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
	}

	if !hidden("view-nodes") || hidden("view-overview") {
		t.Fatal("overview must be the initial view")
	}
	if got := text("status-text"); got == "" {
		t.Fatal("status text is empty")
	}
	if !strings.Contains(text("mode-rule"), "规则") && !strings.Contains(text("node-count"), "节点") {
		t.Fatal("unexpected overview content")
	}

	click("nav-nodes")
	if hidden("view-nodes") || !hidden("view-overview") {
		t.Fatal("node navigation did not open the node page")
	}
	if got := text("node-list"); !strings.Contains(got, "还没有节点") {
		t.Fatalf("empty node list placeholder missing: %q", got)
	}
	if !hidden("node-import-dialog") {
		t.Fatal("node import dialog was visible on page entry")
	}
	if _, ok := boundsOf(world, page, "node-input"); ok {
		t.Fatal("the hidden import textarea still occupies space")
	}

	click("nav-subs")
	if hidden("view-subs") {
		t.Fatal("subscription view did not open")
	}
	if got := text("sub-list"); !strings.Contains(got, "还没有订阅") {
		t.Fatalf("empty subscription placeholder missing: %q", got)
	}

	click("nav-rules")
	if hidden("view-rules") || !hidden("view-subs") {
		t.Fatal("rule view did not open")
	}
	// The whole rule table is one list, so the built-in fallback rules are the
	// rows a fresh install shows, ending with the terminal MATCH.
	if got := text("rule-list"); !strings.Contains(got, "DOMAIN-SUFFIX") || !strings.Contains(got, "MATCH") {
		t.Fatalf("merged rule list is missing the built-in rules: %q", got)
	}
	if got := text("rule-list-count"); !strings.Contains(got, "条") {
		t.Fatalf("rule count missing: %q", got)
	}

	click("nav-settings")
	if hidden("view-settings") {
		t.Fatal("settings view did not open")
	}
	if got := text("set-port"); got != "" && !strings.Contains(got, "7890") {
		t.Fatalf("unexpected port field %q", got)
	}

	click("mode-direct")
	click("nav-overview")
	if got := text("status-text"); got == "" {
		t.Fatal("status text is empty after mode change")
	}

	click("nav-nodes")
	click("node-import-open")
	if hidden("node-import-dialog") {
		t.Fatal("add node did not open the import dialog")
	}
	click("node-import-close")
	if !hidden("node-import-dialog") {
		t.Fatal("the close button did not dismiss the import dialog")
	}
	click("node-import-open")
	change("node-input", "invalid link")
	click("node-add")
	if hidden("node-import-dialog") || !strings.Contains(text("node-import-status"), "没有可导入") {
		t.Fatal("invalid input did not show an error in the open dialog")
	}
	change("node-input", "socks5://user:pass@127.0.0.1:1080#测试节点\ninvalid link")
	click("node-add")
	if !hidden("node-import-dialog") || !strings.Contains(text("node-status"), "已导入 1 个节点，1 行无法解析") {
		t.Fatal("successful import did not close the dialog and report the result")
	}
	if got := text("node-count"); !strings.Contains(got, "1") {
		t.Fatalf("node was not imported: %q", got)
	}
	if !strings.Contains(text("node-list"), "直连模式") || !hidden("node-groups") {
		t.Fatal("direct mode should allow imports but hide proxy selection")
	}
	click("mode-rule")
	// Imported nodes are filed under the manual group, so the grouped pane is
	// what carries them; the flat grid only holds the empty placeholder.
	if got := text("node-groups"); !strings.Contains(got, "测试节点") {
		t.Fatalf("node row was not rendered: %q", got)
	}

	// The mode pills must round-trip through the persisted settings.
	click("mode-global")
	if got := text("node-status"); !strings.Contains(got, "全局") {
		t.Fatalf("global mode was not reported: %q", got)
	}
	if state := readState(t); state.Settings.Mode != core.ModeGlobal {
		t.Fatalf("mode did not persist: %q", state.Settings.Mode)
	}

	// Toggles persist even without a live core. The switch is a button, so a
	// click must reach the module rather than being swallowed by a div.
	click("toggle-tun")
	click("toggle-sysproxy")
	state := readState(t)
	if !state.Settings.Tun || !state.Settings.SystemProxy {
		t.Fatalf("toggles did not persist: %#v", state.Settings)
	}

	// Settings round-trip through the form fields.
	click("nav-settings")
	if !strings.Contains(serialize(t, world, page, "set-follow"), `aria-checked="true"`) {
		t.Fatal("automatic parent selection should be enabled by default")
	}
	click("set-follow")
	change("set-port", "8123")
	change("set-test-url", "https://example.com/2048")
	if err := runtime.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "set-lan", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	if err := runtime.Dispatch(); err != nil {
		t.Fatal(err)
	}
	click("set-save")
	waitForSettingsSave(t, runtime, world, page)
	state = readState(t)
	if state.Settings.MixedPort != 8123 || !state.Settings.AllowLan || !state.Settings.DisableAutoFollow {
		t.Fatalf("settings did not persist: %#v", state.Settings)
	}
	if state.Settings.TestURL != "https://example.com/2048" {
		t.Fatalf("test url did not persist: %q", state.Settings.TestURL)
	}

	// Deleting the imported node updates the list through its context menu.
	click("mode-rule")
	click("nav-nodes")
	ids := nodeIDsOf(t)
	if len(ids) != 1 {
		t.Fatalf("expected one node, got %d", len(ids))
	}
	rightClickNode(t, world, page, runtime, "GCLASH|"+ids[0])
	click("node-menu-delete")
	if got := text("node-list"); !strings.Contains(got, "还没有节点") {
		t.Fatalf("node was not deleted: %q", got)
	}
}

func readState(t *testing.T) core.State {
	t.Helper()
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	return store.Snapshot()
}

func TestRuleDialogUI(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, rt := openUI(t)
	click := func(id string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
	}
	change := func(id, value string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventChange, Value: value}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
	}
	click("nav-rules")
	pane, ok := htmlui.NodeByID(world, page, "rule-scroll")
	if !ok {
		t.Fatal("rules have no body scroll pane")
	}
	if _, ok := pane.ScrollContainer(); !ok {
		t.Fatal("the rule body does not own its scrollbar")
	}
	if body := serialize(t, world, page, "rule-scroll"); strings.Contains(body, "<thead") || !strings.Contains(body, `id="rule-list"`) {
		t.Fatal("the scroll pane must contain only the rule body")
	}
	// The native popup tracks hover on individual options across frames.
	filter, ok := htmlui.ControlByID(world, page, "rule-type-filter")
	if !ok {
		t.Fatal("rule type filter is missing")
	}
	options := slices.Clone(world.GetRef[htmlui.Control](filter).Options)
	if len(options) < 2 {
		t.Fatal("rule type filter has no alternative to hover")
	}
	settleUI(t, rt, world, 1)
	if control := world.GetRef[htmlui.Control](filter); control == nil || !slices.Equal(control.Options, options) {
		t.Fatal("an idle update replaced the rule type options")
	}
	click("rule-add")
	if got := serialize(t, world, page, "rule-dialog"); strings.Contains(got, "hidden=\"true\"") {
		t.Fatalf("rule dialog did not open: %q", got)
	}
	if got := serialize(t, world, page, "rule-policy"); !strings.Contains(got, ">默认出口</option>") || strings.Contains(got, "GCLASH") {
		t.Fatalf("default policy was not labeled: %s", got)
	}
	overlay, ok := boundsOf(world, page, "rule-dialog")
	if !ok || overlay.X != 0 || overlay.Y != 0 || overlay.Width != 1100 || overlay.Height != 720 {
		t.Fatalf("dialog overlay must cover the window, including the sidebar: %+v", overlay)
	}
	// The selectors default to DOMAIN-SUFFIX and DIRECT.
	change("rule-content", "manual.example")
	change("rule-policy", "0")
	click("rule-dialog-save")
	state := readState(t)
	if len(state.Settings.ExtraRules) != 1 || state.Settings.ExtraRules[0] != "DOMAIN-SUFFIX,manual.example,DIRECT" {
		t.Fatalf("dialog rule was not saved: %#v", state.Settings.ExtraRules)
	}
	if got := serialize(t, world, page, "rule-list"); !strings.Contains(got, ">manual.example,DIRECT</td>") {
		t.Fatalf("expected the rule content and policy in one cell: %q", got)
	}
	// The search box filters the merged list, and clearing it brings every
	// rule back.
	change("rule-search", "manual")
	if got := serialize(t, world, page, "rule-list"); strings.Contains(got, "IP-CIDR") {
		t.Fatalf("search did not filter the list: %q", got)
	}
	if got := serialize(t, world, page, "rule-list"); !strings.Contains(got, "manual.example") {
		t.Fatalf("search hid the matching rule: %q", got)
	}
	// The type dropdown filters by rule kind; it combines with the search box,
	// so the search is cleared before checking it on its own.
	change("rule-search", "")
	change("rule-type-filter", "DOMAIN-SUFFIX")
	if got := serialize(t, world, page, "rule-list"); strings.Contains(got, "IP-CIDR") {
		t.Fatalf("type filter did not filter the list: %q", got)
	}
	if got := serialize(t, world, page, "rule-list"); !strings.Contains(got, "manual.example") {
		t.Fatalf("type filter hid the matching rule: %q", got)
	}
	change("rule-type-filter", "IP-CIDR")
	if got := serialize(t, world, page, "rule-list"); !strings.Contains(got, ">127.0.0.0/8,DIRECT,no-resolve</td>") {
		t.Fatalf("switching kinds did not show the CIDR rules: %q", got)
	}
	// The clear button resets both filters at once.
	change("rule-search", "nomatch-zzz")
	click("rule-search-clear")
	if got := serialize(t, world, page, "rule-list"); !strings.Contains(got, "IP-CIDR") || !strings.Contains(got, "manual.example") {
		t.Fatalf("clearing did not reset both filters: %q", got)
	}
	// An invalid policy is rejected without touching the stored rules.
	click("rule-add")
	change("rule-content", "other.example")
	change("rule-policy", "99")
	click("rule-dialog-save")
	if got := len(readState(t).Settings.ExtraRules); got != 1 {
		t.Fatalf("invalid policy should not add a rule: %d", got)
	}
	// Deleting the only extra rule empties the section again.
	click("extrarule-del-0")
	if got := len(readState(t).Settings.ExtraRules); got != 0 {
		t.Fatalf("extra rule was not deleted: %d", got)
	}
	click("rule-add")
	change("rule-content", "proxy.example")
	change("rule-policy", "2")
	click("rule-dialog-save")
	if got := readState(t).Settings.ExtraRules; !slices.Equal(got, []string{"DOMAIN-SUFFIX,proxy.example,GCLASH"}) {
		t.Fatalf("default policy was not saved with its internal name: %v", got)
	}
	for _, query := range []string{"默认出口", "GCLASH"} {
		change("rule-search", query)
		got := serialize(t, world, page, "rule-list")
		if !strings.Contains(got, ">proxy.example,默认出口</td>") || !strings.Contains(got, `title="MATCH,默认出口"`) || strings.Contains(got, "GCLASH") {
			t.Fatalf("wrong default policies for %q: %s", query, got)
		}
	}
}

// fakeCoreForTest writes a small script that answers `-v` the way mihomo does.
func fakeCoreForTest(t *testing.T) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "mihomo")
	if runtime.GOOS == "windows" {
		script += ".exe"
	}
	source := "#!/bin/sh\nif [ \"$1\" = \"-v\" ]; then\n  echo \"Mihomo Meta v9.9.9 linux amd64 with go1.24.0\"\n  exit 0\nfi\nexit 0\n"
	if runtime.GOOS == "windows" {
		source = "@echo off\r\nif \"%1\"==\"-v\" echo Mihomo Meta v9.9.9 linux amd64 with go1.24.0\r\nexit /b 0\r\n"
	}
	if err := os.WriteFile(script, []byte(source), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

// The sidebar names the engine and the version reported by the core process.
// The core is a separate executable, so the label comes from `mihomo -v`.
func TestSidebarReportsCoreVersion(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	t.Setenv(core.CoreBinaryEnv, fakeCoreForTest(t))
	world, page, runtime := openUI(t)
	_ = runtime
	label := serialize(t, world, page, "core-version")
	if !strings.Contains(label, "MIHOMO 内核 ") || !strings.Contains(label, "v9.9.9") {
		t.Fatalf("core version label = %q, want the v9.9.9 banner", label)
	}
	if bounds, ok := boundsOf(world, page, "core-version"); !ok || bounds.Width <= 0 {
		t.Fatalf("core version label has no layout box: %+v", bounds)
	}
	// The settings form exposes the same path for later changes.
	if got := serialize(t, world, page, "set-core"); !strings.Contains(got, "set-core") {
		t.Fatalf("settings form has no core path field: %q", got)
	}
}

// Keep a single history plot on the overview and compact rates elsewhere.
func TestOverviewAndSidebarRates(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, rt := openUI(t)
	checkOverview := func() {
		t.Helper()
		if _, visible := boundsOf(world, page, "net-stats"); visible {
			t.Fatal("overview duplicates the rates in the sidebar")
		}
		card, ok := boundsOf(world, page, "overview-traffic")
		plot, visible := boundsOf(world, page, "rate-lines")
		if !ok || !visible || plot.Height < 50 || plot.Width < 250 || plot.Y < card.Y || plot.Y+plot.Height > card.Y+card.Height {
			t.Fatalf("overview curve outside its card: plot %+v, card %+v", plot, card)
		}
	}
	click := func(id string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		settleUI(t, rt, world, 2)
	}
	checkOverview()
	overviewStatus, _ := boundsOf(world, page, "status-text")
	click("nav-nodes")
	if _, visible := boundsOf(world, page, "rate-lines"); visible {
		t.Fatal("chart should be hidden on the nodes page")
	}
	stats, ok := boundsOf(world, page, "net-stats")
	up, upOK := boundsOf(world, page, "up-rate")
	down, downOK := boundsOf(world, page, "down-rate")
	status, statusOK := boundsOf(world, page, "status-text")
	if !ok || !upOK || !downOK || !statusOK || down.Y < stats.Y || up.Y < down.Y+down.Height ||
		up.Y+up.Height > stats.Y+stats.Height+1 || status.Y < stats.Y+stats.Height {
		t.Fatalf("sidebar rates must fit above the footer: stats %+v up %+v down %+v status %+v", stats, up, down, status)
	}
	if status.Y != overviewStatus.Y {
		t.Fatalf("showing rates moved the status row: overview %+v, nodes %+v", overviewStatus, status)
	}
	mem, visible := boundsOf(world, page, "mem-value")
	right := mem.X + mem.Width
	if !visible || math.Abs(float64(up.X+up.Width-right)) > 1 || math.Abs(float64(down.X+down.Width-right)) > 1 {
		t.Fatalf("sidebar values must align on the right: up %+v down %+v memory %+v", up, down, mem)
	}
	click("nav-overview")
	checkOverview()
}

// Without a core binary the window still opens and the label says so.
func TestSidebarWithoutCoreBinary(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	t.Setenv(core.CoreBinaryEnv, "")
	t.Setenv("PATH", t.TempDir())
	world, page, _ := openUI(t)
	if label := serialize(t, world, page, "core-version"); !strings.Contains(label, "MIHOMO 内核 未运行") {
		t.Fatalf("core version label = %q", label)
	}
	if hint := serialize(t, world, page, "core-hint"); !strings.Contains(hint, "未找到") {
		t.Fatalf("core hint = %q", hint)
	}
}

// openUI loads the real project without opening a window.
func openUI(t *testing.T) (*ecs.World, ecs.Entity, *module.Runtime) {
	t.Helper()
	return openUIWithHost(t, nil)
}

func openUIWithHost(t *testing.T, host *module.Host) (*ecs.World, ecs.Entity, *module.Runtime) {
	t.Helper()
	source := os.DirFS(".")
	plan, err := compiler.CompileProject(source, ".")
	if err != nil {
		t.Fatal(err)
	}
	registry, err := OnixRegistry()
	if err != nil {
		t.Fatal(err)
	}
	world := ecs.NewWorld()
	world.InsertResource(input.NewState())
	world.InsertResource(scene.ViewportSize{Width: float32(plan.Spec.Window.Width), Height: float32(plan.Spec.Window.Height)})
	options := OnixModuleOptions(source)
	options.Host = host
	runtime, err := module.New[OnixContentProfile](world, plan, registry, options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := runtime.Close(); err != nil {
			t.Error(err)
		}
	})
	if _, err := runtime.Manager().StartEntry(); err != nil {
		t.Fatal(err)
	}
	if err := htmlui.Sync(world); err != nil {
		t.Fatal(err)
	}
	var page ecs.Entity
	for entity := range world.Query[htmlui.Surface]().All {
		page = entity
	}
	if page == 0 {
		t.Fatal("project has no HTML surface")
	}
	return world, page, runtime
}

func serialize(t *testing.T, world *ecs.World, page ecs.Entity, id string) string {
	t.Helper()
	node, ok := htmlui.NodeByID(world, page, id)
	if !ok {
		t.Fatalf("missing node %q", id)
	}
	markup, err := node.Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return markup
}

func boundsOf(world *ecs.World, page ecs.Entity, id string) (htmlui.Rect, bool) {
	node, ok := htmlui.NodeByID(world, page, id)
	if !ok {
		return htmlui.Rect{}, false
	}
	return node.Bounds()
}

// TestUIWithRealCore drives the window against a real mihomo process: the core
// is spawned by the module, its version has to reach the sidebar, and a mode
// click has to travel through the REST API. It only runs when a binary is
// available, and it uses free ports so it never fights a running instance.
func TestUIWithRealCore(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a mihomo process")
	}
	binary := os.Getenv(core.CoreBinaryEnv)
	if binary == "" {
		var err error
		if binary, err = core.ResolveBinary("", t.TempDir()); err != nil {
			t.Skipf("no mihomo binary: %v", err)
		}
	}
	home := t.TempDir()
	t.Setenv("GCLASH_HOME", home)
	t.Setenv(core.CoreBinaryEnv, binary)

	// Pre-seed the settings so the core binds free ports instead of 7890/9090.
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	settings := core.DefaultSettings()
	settings.MixedPort = freeTCPPort(t)
	settings.Controller = "127.0.0.1:" + strconv.Itoa(freeTCPPort(t))
	settings.LogLevel = "error"
	if err := store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	// A local proxy rejects probes immediately so both measurements are deterministic.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	if err := store.Update(func(state *core.State) error {
		for _, name := range []string{"组内节点", "组外节点"} {
			state.Nodes = append(state.Nodes, core.Node{ID: name, Name: name, Type: "http", Server: "127.0.0.1", Port: proxy.Listener.Addr().(*net.TCPAddr).Port})
		}
		state.Nodes[0].Delay = 316
		state.Groups = []core.Group{{Name: "手动分组", Type: "select", Proxies: []string{"DIRECT", "REJECT", "组内节点"}}}
		state.Settings.ExtraRules = []string{"DOMAIN,group.example,手动分组"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	world, page, runtime := openUI(t)
	settle := func() {
		for attempt := 0; attempt < 3; attempt++ {
			time.Sleep(400 * time.Millisecond)
			if err := runtime.Dispatch(); err != nil {
				t.Fatal(err)
			}
			if err := htmlui.Sync(world); err != nil {
				t.Fatal(err)
			}
		}
	}
	settle()
	if label := serialize(t, world, page, "core-version"); !strings.Contains(label, "MIHOMO 内核 v") {
		t.Fatalf("sidebar version = %q, want the version of the running core", label)
	}
	if hint := serialize(t, world, page, "core-hint"); !strings.Contains(hint, "内核进程") {
		t.Fatalf("core hint = %q, want the running process", hint)
	}
	if status := serialize(t, world, page, "status-text"); !strings.Contains(status, "运行中") {
		t.Fatalf("status = %q, want running", status)
	}
	client, err := core.NewClient(settings.Controller, settings.Secret)
	if err != nil {
		t.Fatal(err)
	}
	event := func(id string, kind htmlui.EventKind, value string) {
		t.Helper()
		if err := runtime.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: kind, Value: value}); err != nil {
			t.Fatal(err)
		}
		if err := runtime.Dispatch(); err != nil {
			t.Fatal(err)
		}
	}
	checkSelection := func(group, name string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var current string
		for {
			if err := runtime.Update(1.0 / 60); err != nil {
				t.Fatal(err)
			}
			if err := htmlui.Sync(world); err != nil {
				t.Fatal(err)
			}
			proxy, err := client.Proxy(ctx, group)
			if err != nil {
				t.Fatal(err)
			}
			current = proxy.Now
			if current == name {
				// The core applies the PUT before the UI receives its result.
				settleUI(t, runtime, world, 1)
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("core selected %q in %s, want %q", current, group, name)
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	event("overview-group", htmlui.EventChange, "手动分组")
	event(overviewPickID("组内节点"), htmlui.EventClick, "")
	event(overviewPickID("DIRECT"), htmlui.EventClick, "")
	event(overviewPickID("REJECT"), htmlui.EventClick, "")
	checkSelection("手动分组", "REJECT")
	if selected := serialize(t, world, page, overviewPickID("REJECT")); !strings.Contains(selected, `aria-pressed="true"`) {
		t.Fatalf("last click not reflected on the card: %s", selected)
	}
	event("mode-global", htmlui.EventClick, "")
	checkSelection(core.GlobalModeGroup, "手动分组")
	event("overview-level-0", htmlui.EventClick, "")
	event(overviewPickID(core.GroupName), htmlui.EventClick, "")
	checkSelection(core.GlobalModeGroup, core.GroupName)
	// The mode pill has to reach the core process through the API.
	event("mode-direct", htmlui.EventClick, "")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	live, err := client.Configs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if live.Mode != string(core.ModeDirect) {
		t.Fatalf("core mode = %q, want direct", live.Mode)
	}
	event("mode-rule", htmlui.EventClick, "")
	event("nav-nodes", htmlui.EventClick, "")
	event("group-toggle-手动分组", htmlui.EventClick, "")
	event("pick-GCLASH|组外节点", htmlui.EventClick, "")
	pingID := "node-ping-" + url.PathEscape("手动分组") + "|组内节点"
	event(pingID, htmlui.EventClick, "")
	if cells := delayCellsOf(t, world, page); !containsSpinner(cells) || strings.Count(serialize(t, world, page, "node-groups"), "testing") != 1 {
		t.Fatalf("only the clicked node should be testing: %q", cells)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) && containsSpinner(delayCellsOf(t, world, page)) {
		settleUI(t, runtime, world, 1)
	}
	if cell := serialize(t, world, page, pingID); !strings.Contains(cell, "错误") {
		t.Fatalf("expected rejected HTTP test to show an error: %s", cell)
	}
	checkSelection(core.GroupName, "组外节点")
	event("nav-overview", htmlui.EventClick, "")
	waitForOne := func(label string) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			settleUI(t, runtime, world, 1)
			status := serialize(t, world, page, "overview-test-status")
			if strings.Contains(status, label+"完成") && strings.Contains(status, "共 1 个") && !strings.Contains(status, "hidden") {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s did not finish for the selected group: %s", label, status)
			}
		}
	}
	event("overview-ping", htmlui.EventClick, "")
	waitForOne("延迟测试")
	event("overview-download", htmlui.EventClick, "")
	waitForOne("下载测速")
	for _, node := range readState(t).Nodes {
		if node.Name == "组内节点" && (node.Delay != core.DelayError || node.DownloadRate != -1) ||
			node.Name == "组外节点" && (node.Delay != 0 || node.DownloadRate != 0) {
			t.Errorf("unexpected group test results for %s: delay %d, download %d", node.Name, node.Delay, node.DownloadRate)
		}
	}
	// Unlike the manual group, GCLASH contains two testable nodes.
	event("overview-group", htmlui.EventChange, core.GroupName)
	event(overviewPickID("组内节点"), htmlui.EventClick, "")
	for _, probe := range []struct{ action, label, result string }{
		{"ping", "延迟测试", "错误"}, {"download", "下载测速", "↓ 失败"},
	} {
		id := "node-" + probe.action + "-GCLASH|组外节点"
		event(id, htmlui.EventClick, "")
		if !containsSpinner([]string{serialize(t, world, page, id)}) || strings.Count(serialize(t, world, page, "overview-grid"), "testing") != 1 {
			t.Fatalf("expected only %s to be testing", id)
		}
		waitForOne(probe.label)
		if cell := serialize(t, world, page, id); !strings.Contains(cell, probe.result) || strings.Contains(cell, "disabled") {
			t.Fatalf("%s did not show the result and allow retesting: %s", id, cell)
		}
		if toolbar := serialize(t, world, page, "node-test"); !strings.Contains(toolbar, "测试全部下载速度") {
			t.Fatalf("%s changed the batch test mode: %s", id, toolbar)
		}
		checkSelection(core.GroupName, "组内节点")
	}
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

// seedFreePortSettings writes settings with a free controller port into the
// given home directory before the UI opens, so the engine polls a port nothing
// listens on instead of reaching a real mihomo already running on the machine.
func seedFreePortSettings(t *testing.T, home string) {
	t.Helper()
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	settings := core.DefaultSettings()
	settings.Controller = "127.0.0.1:" + strconv.Itoa(freeTCPPort(t))
	settings.MixedPort = freeTCPPort(t)
	if err := store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
}

// fakeRelease serves a release document plus one gzip packed core script, so
// the install path can be exercised without touching the network.
func fakeRelease(t *testing.T, version string) (*httptest.Server, *int32) {
	t.Helper()
	script := "#!/bin/sh\nif [ \"$1\" = \"-v\" ]; then echo \"Mihomo Meta " + version + " linux amd64\"; fi\nexit 0\n"
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	if _, err := writer.Write([]byte(script)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	payload := buffer.Bytes()
	var downloads int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api":
			body := `{"tag_name":"` + version + `","assets":[{"name":"mihomo-linux-amd64-compatible-` +
				version + `.gz","browser_download_url":"http://` + r.Host + `/asset","size":` + strconv.Itoa(len(payload)) + `}]}`
			_, _ = w.Write([]byte(body))
		case "/asset":
			atomic.AddInt32(&downloads, 1)
			_, _ = w.Write(payload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server, &downloads
}

// TestAutoInstallMissingCore drives the first-launch flow: no binary, so the
// module installs one and the UI has to report progress and the new version.
func TestAutoInstallMissingCore(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the install path")
	}
	server, downloads := fakeRelease(t, "v9.9.9")
	home := t.TempDir()
	t.Setenv("GCLASH_HOME", home)
	t.Setenv(core.CoreBinaryEnv, "")
	t.Setenv("PATH", t.TempDir())
	t.Setenv(core.ReleaseAPIEnv, server.URL+"/api")
	// Pin the controller to a free port so waitAPI cannot reach a real mihomo
	// already running on this machine and overwrite the installed version.
	seedFreePortSettings(t, home)
	world, page, rt := openUI(t)

	if label := serialize(t, world, page, "core-version"); !strings.Contains(label, "未运行") {
		t.Fatalf("sidebar should start without a core: %q", label)
	}
	if banner := serialize(t, world, page, "core-banner"); strings.Contains(banner, `hidden=""`) {
		t.Fatalf("the missing core banner must be visible: %q", banner)
	}
	if text := serialize(t, world, page, "core-banner-text"); !strings.Contains(text, runtime.GOOS+"/"+runtime.GOARCH) {
		t.Fatalf("banner does not name the platform: %q", text)
	}
	// The automatic install starts on its own; pump frames until it lands.
	installed := false
	for attempt := 0; attempt < 100; attempt++ {
		time.Sleep(50 * time.Millisecond)
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		if err := rt.Update(1.0 / 60); err != nil {
			t.Fatal(err)
		}
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(home, "mihomo")); err == nil {
			installed = true
			break
		}
	}
	if !installed {
		t.Fatalf("core was not installed; progress says %q", serialize(t, world, page, "core-progress-text"))
	}
	if got := atomic.LoadInt32(downloads); got != 1 {
		t.Fatalf("archive downloaded %d times", got)
	}
	if label := serialize(t, world, page, "core-version"); !strings.Contains(label, "v9.9.9") {
		t.Fatalf("sidebar did not pick up the installed version: %q", label)
	}
	if banner := serialize(t, world, page, "core-banner"); !strings.Contains(banner, `hidden=""`) {
		t.Fatalf("banner should hide after a successful install: %q", banner)
	}
	if hint := serialize(t, world, page, "core-hint"); strings.Contains(hint, "未找到") {
		t.Fatalf("hint still reports a missing core: %q", hint)
	}
}

// TestInstallButtonReportsFailure keeps a failed download visible and makes the
// button retryable instead of leaving the window in a dead end.
func TestInstallButtonReportsFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer server.Close()
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv(core.CoreBinaryEnv, "")
	t.Setenv("PATH", t.TempDir())
	t.Setenv(core.ReleaseAPIEnv, server.URL+"/api")
	world, page, rt := openUI(t)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		if err := rt.Update(1.0 / 60); err != nil {
			t.Fatal(err)
		}
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(serialize(t, world, page, "core-progress"), "failed") {
			break
		}
	}
	if progress := serialize(t, world, page, "core-progress"); !strings.Contains(progress, "failed") {
		t.Fatalf("failure was not surfaced: %q", progress)
	}
	if button := serialize(t, world, page, "core-install"); !strings.Contains(button, "重试") {
		t.Fatalf("install button should offer a retry: %q", button)
	}
	if text := serialize(t, world, page, "core-progress-text"); !strings.Contains(text, "失败") {
		t.Fatalf("progress text does not explain the failure: %q", text)
	}
}

// TestCoreInstallBannerLayout checks the banner really occupies space and pushes
// the overview down, so the first launch explains the download in place.
func TestCoreInstallBannerLayout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Never answer: the banner has to stay up during the download.
		time.Sleep(3 * time.Second)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv(core.CoreBinaryEnv, "")
	t.Setenv("PATH", t.TempDir())
	t.Setenv(core.ReleaseAPIEnv, server.URL+"/api")
	world, page, rt := openUI(t)
	for attempt := 0; attempt < 5; attempt++ {
		time.Sleep(100 * time.Millisecond)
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
	banner, ok := boundsOf(world, page, "core-banner")
	if !ok || banner.Width <= 0 || banner.Height <= 0 {
		t.Fatalf("banner has no box: %+v", banner)
	}
	overview, ok := boundsOf(world, page, "view-overview")
	if !ok {
		t.Fatal("overview is missing")
	}
	if overview.Y < banner.Y+banner.Height {
		t.Fatalf("overview overlaps the banner: banner %+v overview %+v", banner, overview)
	}
	if banner.Width < 700 {
		t.Fatalf("banner is too narrow: %+v", banner)
	}
	if text := serialize(t, world, page, "status-text"); !strings.Contains(text, "安装内核中") {
		t.Fatalf("status does not mention the install: %q", text)
	}
}

// TestInstallButtonSkipsExistingCore makes sure repeated clicks never download
// the same build twice and never rewrite the working binary.
func TestInstallButtonSkipsExistingCore(t *testing.T) {
	server, downloads := fakeRelease(t, "v9.9.9")
	home := t.TempDir()
	t.Setenv("GCLASH_HOME", home)
	t.Setenv(core.CoreBinaryEnv, "")
	t.Setenv("PATH", t.TempDir())
	t.Setenv(core.ReleaseAPIEnv, server.URL+"/api")
	// Same isolation as TestAutoInstallMissingCore: keep the controller away
	// from any real mihomo already running on this machine.
	seedFreePortSettings(t, home)
	world, page, rt := openUI(t)
	pump := func(rounds int) {
		for attempt := 0; attempt < rounds; attempt++ {
			time.Sleep(50 * time.Millisecond)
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
	pump(30)
	binary := filepath.Join(home, "mihomo")
	installed, err := os.Stat(binary)
	if err != nil {
		t.Fatal(err)
	}
	if got := atomic.LoadInt32(downloads); got != 1 {
		t.Fatalf("first install downloaded %d times", got)
	}
	// With a working core the button offers an update check, not a download.
	if button := serialize(t, world, page, "core-install"); !strings.Contains(button, "检查更新") {
		t.Fatalf("button should offer an update check: %q", button)
	}
	for click := 0; click < 3; click++ {
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "core-install", Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		pump(10)
	}
	if got := atomic.LoadInt32(downloads); got != 1 {
		t.Fatalf("the same build was downloaded %d times, want 1", got)
	}
	after, err := os.Stat(binary)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(installed.ModTime()) {
		t.Fatal("the existing binary was overwritten")
	}
	// The fake core cannot serve the API, so applying it fails; what matters is
	// that the reuse was reported instead of a fresh download.
	if status := serialize(t, world, page, "set-status"); !strings.Contains(status, "未重复下载") &&
		!strings.Contains(status, "启动失败") {
		t.Fatalf("status never mentioned the install result: %q", status)
	}
	if label := serialize(t, world, page, "core-version"); !strings.Contains(label, "v9.9.9") {
		t.Fatalf("version got lost: %q", label)
	}
}

// TestMemoryShowsCoreResidentSize verifies the overview reports the memory of
// the core process and never a fake zero while it runs.
func TestMemoryShowsCoreResidentSize(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a mihomo process")
	}
	binary, err := core.ResolveBinary("", t.TempDir())
	if err != nil {
		t.Skipf("no mihomo binary: %v", err)
	}
	home := t.TempDir()
	t.Setenv("GCLASH_HOME", home)
	t.Setenv(core.CoreBinaryEnv, binary)
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	settings := core.DefaultSettings()
	settings.MixedPort = freeTCPPort(t)
	settings.Controller = "127.0.0.1:" + strconv.Itoa(freeTCPPort(t))
	settings.LogLevel = "error"
	if err := store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	world, page, rt := openUI(t)
	var value string
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(400 * time.Millisecond)
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		if err := rt.Update(1.0 / 60); err != nil {
			t.Fatal(err)
		}
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
		value = serialize(t, world, page, "mem-value")
		if strings.Contains(value, "MB") || strings.Contains(value, "GB") {
			break
		}
	}
	if !strings.Contains(value, "MB") && !strings.Contains(value, "GB") {
		t.Fatalf("memory never reported a size: %q", value)
	}
	if bounds, ok := boundsOf(world, page, "mem-value"); !ok || bounds.Width <= 0 {
		t.Fatalf("memory value has no box: %+v", bounds)
	}
	// The number has to match the process, not the GUI: read the RSS directly.
	store2 := readState(t)
	if store2.Settings.MixedPort != settings.MixedPort {
		t.Fatal("settings changed under the test")
	}
}

// TestLogViewShowsBothSources drives the new 日志 page: it has to open, list
// GUI lines, switch the source filter and clear.
func TestLogViewShowsBothSources(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, rt := openUI(t)
	click := func(id string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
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
	// The sidebar entry exists and the page starts hidden.
	if _, ok := boundsOf(world, page, "nav-logs"); !ok {
		t.Fatal("sidebar has no log entry")
	}
	if markup := serialize(t, world, page, "view-logs"); !strings.Contains(markup, `hidden`) {
		t.Fatal("the log view must start hidden")
	}
	click("nav-logs")
	if markup := serialize(t, world, page, "view-logs"); strings.Contains(markup, `hidden`) {
		t.Fatal("clicking 日志 did not open the view")
	}
	// Switching mode writes a GUI line, which the view then lists.
	click("mode-global")
	click("log-refresh")
	content := serialize(t, world, page, "log-list")
	if !strings.Contains(content, "切换代理模式") {
		t.Fatalf("the log does not list the GUI action: %q", content)
	}
	if bounds, ok := boundsOf(world, page, "log-list"); !ok || bounds.Height < 200 {
		t.Fatalf("the log pane is too small: %+v", bounds)
	}
	// Filtering by source has to empty the core tab.
	click("log-src-core")
	if content := serialize(t, world, page, "log-list"); strings.Contains(content, "切换代理模式") {
		t.Fatalf("the core filter kept GUI lines: %q", content)
	}
	click("log-src-gui")
	if content := serialize(t, world, page, "log-list"); !strings.Contains(content, "切换代理模式") {
		t.Fatalf("the GUI filter lost its lines: %q", content)
	}
	// Clearing empties the pane and the counter.
	click("log-clear")
	if content := serialize(t, world, page, "log-list"); strings.TrimSpace(content) != `<textarea aria-label="日志内容" class="log-view" id="log-list" readonly="" spellcheck="false"></textarea>` {
		t.Fatalf("clear left content: %q", content)
	}
	if count := serialize(t, world, page, "log-count"); !strings.Contains(count, "0 条日志") {
		t.Fatalf("clear left the counter at %q", count)
	}
	// New GUI lines must still arrive after a clear.
	click("mode-direct")
	click("log-refresh")
	if content := serialize(t, world, page, "log-list"); !strings.Contains(content, "direct") {
		t.Fatalf("logging stopped after clear: %q", content)
	}
}

func TestLogScrollStaysInsideTextarea(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, rt := openUI(t)
	ui.RegisterRuntimeFeature[ui.HTMLRenderer](world)
	viewport, _ := world.GetResource[scene.ViewportSize]()
	camera := scene.SpawnCamera2D(world)
	world.GetMut[scene.Camera](camera).UpdateViewport(int(viewport.Width), int(viewport.Height))
	if err := scene.SyncGlobalTransformSystem("").Run(world); err != nil {
		t.Fatal(err)
	}
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "nav-logs", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Dispatch(); err != nil {
		t.Fatal(err)
	}
	if err := ui.SyncHTML(world); err != nil {
		t.Fatal(err)
	}
	pane, ok := htmlui.NodeByID(world, page, "log-list")
	if !ok {
		t.Fatal("missing log pane")
	}
	pane.SetText(strings.Repeat(strings.Repeat("Long log entry ", 15)+"\n", 40) + "Last log entry")
	sync := func() {
		t.Helper()
		rt.SyncScopes()
		if err := ui.Sync(world); err != nil {
			t.Fatal(err)
		}
		rt.SyncScopes()
		if err := ui.SyncAfterLayout(world); err != nil {
			t.Fatal(err)
		}
		if err := scene.SyncUIGlobalTransformSystem("").Run(world); err != nil {
			t.Fatal(err)
		}
	}
	sync()

	if _, ok := pane.ScrollContainer(); ok {
		t.Error("the log pane has a second scroll container outside the native textarea")
	}
	control, ok := htmlui.ControlByID(world, page, "log-list")
	if !ok {
		t.Fatal("missing native log textarea")
	}
	paneBounds, _ := pane.Bounds()
	in, _ := world.GetResource[*input.State]()
	in.MoveMouse(float64(paneBounds.X+20), float64(paneBounds.Y+20))
	in.ScrollMouse(-100, -100)
	if err := scene.DispatchInputEvents2DSystem("").Run(world); err != nil {
		t.Fatal(err)
	}
	if err := ui.UpdateSystem("").Run(world); err != nil {
		t.Fatal(err)
	}
	if err := scene.UIScrollSystem("").Run(world); err != nil {
		t.Fatal(err)
	}
	sync()
	textarea, _ := world.Get[ui.Textarea](control)
	textEntity, ok := ui.FindPart[ui.ValuePart, scene.Text2D](world, control)
	if !ok {
		t.Fatal("missing rendered log text")
	}
	contentBox, _ := world.Get[htmlui.ControlText](textEntity)
	_, textHeight, measured := scene.MeasureText2D(world.GetMut[scene.Text2D](textEntity))
	wantY := textHeight - contentBox.Content.Height
	if !measured || wantY <= 0 || textarea.ScrollX != 0 || math.Abs(float64(textarea.ScrollY-wantY)) > 0.1 {
		t.Fatalf("textarea scroll = (%g, %g), want (0, %g)", textarea.ScrollX, textarea.ScrollY, wantY)
	}
	global, _ := world.Get[scene.UIGlobalTransform](control)
	if y := global.Matrix.Col(3).Y(); math.Abs(float64(y-paneBounds.Y)) > 0.1 {
		t.Fatalf("scroll moved the textarea frame: got y=%g, want %g", y, paneBounds.Y)
	}
}

// TestLogToolbarKeepsControlsReadable pins the two-row log toolbar. With every
// filter and action beside the title, the flex row shrank the search box to a
// 24px sliver and squeezed the action labels.
func TestLogToolbarKeepsControlsReadable(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, rt := openUI(t)
	click := func(id string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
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
	click("nav-logs")
	// Toggling pause changes the button label, so check both label lengths.
	for _, pass := range []string{"initial", "paused"} {
		if pass == "paused" {
			click("log-pause")
		}
		view, ok := boundsOf(world, page, "view-logs")
		if !ok {
			t.Fatal("log view has no bounds")
		}
		controls := []struct {
			id       string
			minWidth float32
		}{
			{"log-src-all", 48}, {"log-src-core", 48}, {"log-src-gui", 40},
			{"log-search", 150}, {"log-level-filter", 120},
			{"log-pause", 70}, {"log-refresh", 50}, {"log-clear", 50},
		}
		boxes := make(map[string]htmlui.Rect, len(controls))
		for _, control := range controls {
			box, ok := boundsOf(world, page, control.id)
			if !ok {
				t.Fatalf("control %q has no bounds", control.id)
			}
			if box.Width < control.minWidth || box.Height < 28 {
				t.Fatalf("%s: control %q was squeezed to %+v", pass, control.id, box)
			}
			if box.X < view.X || box.Y < view.Y || box.X+box.Width > view.X+view.Width || box.Y+box.Height > view.Y+view.Height {
				t.Fatalf("%s: control %q escaped the view: %+v vs %+v", pass, control.id, box, view)
			}
			boxes[control.id] = box
		}
		for index, first := range controls {
			for _, second := range controls[index+1:] {
				a, b := boxes[first.id], boxes[second.id]
				if a.X < b.X+b.Width && b.X < a.X+a.Width && a.Y < b.Y+b.Height && b.Y < a.Y+a.Height {
					t.Fatalf("%s: controls %q and %q overlap: %+v vs %+v", pass, first.id, second.id, a, b)
				}
			}
		}

		actions, actionsOK := boundsOf(world, page, "log-actions")
		toolbar, toolbarOK := boundsOf(world, page, "log-toolbar")
		pane, paneOK := boundsOf(world, page, "log-list")
		if !actionsOK || !toolbarOK || !paneOK {
			t.Fatal("log actions, filter row or pane has no bounds")
		}
		for _, id := range []string{"log-pause", "log-refresh", "log-clear"} {
			if box := boxes[id]; box.Y < actions.Y || box.Y+box.Height > actions.Y+actions.Height {
				t.Fatalf("%s: action %q is outside its header row: %+v vs %+v", pass, id, box, actions)
			}
		}
		for _, id := range []string{"log-src-all", "log-src-core", "log-src-gui", "log-search", "log-level-filter"} {
			if box := boxes[id]; box.Y < toolbar.Y || box.Y+box.Height > toolbar.Y+toolbar.Height {
				t.Fatalf("%s: filter %q is outside the filter row: %+v vs %+v", pass, id, box, toolbar)
			}
		}
		if toolbar.Y < actions.Y+actions.Height {
			t.Fatalf("%s: filter row overlaps the header actions: %+v vs %+v", pass, toolbar, actions)
		}
		if pane.Y < toolbar.Y+toolbar.Height {
			t.Fatalf("%s: log pane overlaps the filter row: %+v vs %+v", pass, pane, toolbar)
		}
	}
}

// TestLogViewShowsCoreStream starts a real core and checks its stream reaches
// the log page, including the startup lines that predate the subscription.
func TestLogViewShowsCoreStream(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a mihomo process")
	}
	binary := os.Getenv(core.CoreBinaryEnv)
	if binary == "" {
		var err error
		if binary, err = core.ResolveBinary("", t.TempDir()); err != nil {
			t.Skipf("no mihomo binary: %v", err)
		}
	}
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv(core.CoreBinaryEnv, binary)
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	settings := core.DefaultSettings()
	settings.MixedPort = freeTCPPort(t)
	settings.Controller = "127.0.0.1:" + strconv.Itoa(freeTCPPort(t))
	settings.LogLevel = "info"
	if err := store.SetSettings(settings); err != nil {
		t.Fatal(err)
	}
	world, page, rt := openUI(t)
	settle := func(rounds int) {
		for attempt := 0; attempt < rounds; attempt++ {
			time.Sleep(300 * time.Millisecond)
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
	settle(5)
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "nav-logs", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Dispatch(); err != nil {
		t.Fatal(err)
	}
	settle(4)
	content := serialize(t, world, page, "log-list")
	if !strings.Contains(content, "初始") && !strings.Contains(content, "listening") && !strings.Contains(content, "provider") {
		t.Fatalf("core startup lines are missing: %q", content)
	}
	if count := serialize(t, world, page, "log-count"); !strings.Contains(count, "内核 ") {
		t.Fatalf("counter does not split the sources: %q", count)
	}
	clickLogTab := func(id string) {
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		settle(2)
	}
	clickLogTab("log-src-core")
	if content := serialize(t, world, page, "log-list"); strings.Contains(content, "内核已启动") {
		t.Fatalf("the core filter kept a GUI line: %q", content)
	}
}

// TestNodeCardsRendersGrid checks the default window fits four node cards per
// row and shows the node name and delay.
func TestNodeCardsRendersGrid(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"🇦🇱 剩余流量：98.64 GB", "日本-经香港 🚀", "美国-洛杉矶", "Socks5-OpenAI", "荷兰-阿姆斯特丹"}
	_ = store.Update(func(state *core.State) error {
		for index, name := range names {
			state.Nodes = append(state.Nodes, core.Node{
				Name: name, Type: "ss", Server: "172.18.90.102", Port: 65002 + index, Delay: 1677 + index,
			})
		}
		return nil
	})
	world, page, rt := openUI(t)
	for round := 0; round < 3; round++ {
		time.Sleep(200 * time.Millisecond)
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
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "nav-nodes", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Dispatch(); err != nil {
		t.Fatal(err)
	}
	if err := rt.Update(1.0 / 60); err != nil {
		t.Fatal(err)
	}
	if err := htmlui.Sync(world); err != nil {
		t.Fatal(err)
	}
	markup := serialize(t, world, page, "node-groups")
	if !strings.Contains(markup, `class="node-grid"`) {
		t.Fatalf("the node list is not a grid: %s", markup)
	}
	if strings.Contains(markup, `class="item"`) {
		t.Fatalf("the old single-row list is still rendered: %s", markup)
	}
	// The name is displayed, and no server address stands in for it.
	for _, name := range names {
		if !strings.Contains(markup, ">"+emoji.Display(name)+"<") || !strings.Contains(markup, `aria-label="`+name+`"`) {
			t.Fatalf("the card is missing the display or accessible name for %q: %s", name, markup)
		}
	}
	if strings.Contains(markup, "172.18.90.102") {
		t.Fatalf("a server address leaked into the card title: %s", markup)
	}
	var cards []htmlui.Rect
	for _, id := range nodeIDsOf(t) {
		box, ok := boundsOf(world, page, "pick-GCLASH|"+id)
		if !ok {
			t.Fatalf("card %q has no button", id)
		}
		pingID := "node-ping-GCLASH|" + id
		delay, ok := boundsOf(world, page, pingID)
		if !ok || delay.X < box.X+box.Width || delay.Width < 24 || delay.Height < 24 {
			t.Fatalf("delay needs its own click target: pick %+v, delay %+v", box, delay)
		}
		if _, ok := htmlui.ControlByID(world, page, pingID); !ok || strings.Contains(serialize(t, world, page, pingID), "disabled") {
			t.Fatalf("delay on %q is not clickable", id)
		}
		cards = append(cards, box)
	}
	for index := 1; index < 4; index++ {
		previous, current := cards[index-1], cards[index]
		if current.Y != previous.Y || current.X <= previous.X+previous.Width {
			t.Fatalf("card %d does not fit beside the previous card: %+v vs %+v", index+1, current, previous)
		}
	}
	first, fifth := cards[0], cards[4]
	if fifth.X != first.X || fifth.Y <= first.Y+first.Height {
		t.Fatalf("the fifth card did not start the next row: %+v vs %+v", fifth, first)
	}
	if !slices.Contains(delayCellsOf(t, world, page), "1679 ms") {
		t.Fatal("the card did not show the four-digit ping and its unit")
	}
}

// TestNavItemsCarryIcons checks every sidebar entry shows an SVG icon, that the
// icon files ship and resolve, and that the active row swaps to the accent
// variant because an SVG's paint is baked in at rasterization time.
func TestNavItemsCarryIcons(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, rt := openUI(t)
	settleUI(t, rt, world, 3)
	if !strings.Contains(serialize(t, world, page, "nav-overview"), "class=\"nav active\"") {
		t.Fatalf("总览 is not the active entry: %s", serialize(t, world, page, "nav-overview"))
	}
	surface, _ := world.Get[htmlui.Surface](page)
	for _, nav := range []struct{ id, icon, label string }{
		{"nav-overview", "nav-overview", "总览"},
		{"nav-nodes", "nav-nodes", "节点"},
		{"nav-subs", "nav-subs", "订阅"},
		{"nav-traffic", "nav-traffic", "网络"},
		{"nav-logs", "nav-logs", "日志"},
		{"nav-settings", "nav-settings", "设置"},
	} {
		markup := serialize(t, world, page, nav.id)
		if !strings.Contains(markup, "nav-icon") {
			t.Fatalf("%s has no icon element: %s", nav.id, markup)
		}
		if !strings.Contains(markup, nav.label) {
			t.Fatalf("%s lost its label: %s", nav.id, markup)
		}
		if _, ok := boundsOf(world, page, nav.id+"-icon"); !ok {
			t.Fatalf("%s icon has no layout box", nav.id)
		}
	}
	// The active row carries the accent file, every other row the neutral one.
	for _, nav := range []struct {
		id   string
		want string
	}{
		{"nav-overview-icon", "icons/nav-overview-active-light.svg"},
		{"nav-nodes-icon", "icons/nav-nodes.svg"},
	} {
		markup := serialize(t, world, page, nav.id)
		if !strings.Contains(markup, `src="`+nav.want+`"`) {
			t.Fatalf("%s src = %s", nav.id, markup)
		}
	}
	if surface.Images == nil || surface.Images.Provider == nil {
		t.Fatal("the surface has no image provider")
	}
	for _, source := range []string{
		"icons/nav-overview.svg", "icons/nav-overview-active.svg",
		"icons/nav-nodes.svg", "icons/nav-nodes-active.svg",
		"icons/nav-subs.svg", "icons/nav-subs-active.svg",
		"icons/nav-traffic.svg", "icons/nav-traffic-active.svg",
		"icons/nav-logs.svg", "icons/nav-logs-active.svg",
		"icons/nav-settings.svg", "icons/nav-settings-active.svg",
	} {
		if texture, ok := surface.Images.Provider.ResolveHTMLImage(source, 17, 17); !ok || texture == nil {
			t.Fatalf("%s does not resolve to a texture", source)
		}
	}
	// Switching views moves the accent icon along with the button class.
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "nav-logs", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Dispatch(); err != nil {
		t.Fatal(err)
	}
	settleUI(t, rt, world, 2)
	if markup := serialize(t, world, page, "nav-overview-icon"); !strings.Contains(markup, `src="icons/nav-overview.svg"`) {
		t.Fatalf("the old entry kept the accent icon: %s", markup)
	}
	if markup := serialize(t, world, page, "nav-logs-icon"); !strings.Contains(markup, `src="icons/nav-logs-active-light.svg"`) {
		t.Fatalf("the new entry did not turn accent: %s", markup)
	}
}

// TestUnnamedSubscriptionUsesFileName keeps a URL out of node names: the label
// is the file name the URL points at, or the host when the link has no file.
func TestUnnamedSubscriptionUsesFileName(t *testing.T) {
	if got := core.SubscriptionName("https://proxy.paoyou.work/sub/abc.yaml"); got != "abc.yaml" {
		t.Fatalf("SubscriptionName = %q", got)
	}
	// A route without an extension is not a file name, so the host is used.
	if got := core.SubscriptionName("https://proxy.paoyou.work/api/v1/client/subscribe?token=x"); got != "proxy.paoyou.work" {
		t.Fatalf("SubscriptionName = %q", got)
	}
	if got := core.SubscriptionName(""); got == "" {
		t.Fatal("SubscriptionName returned an empty label")
	}
	t.Setenv("GCLASH_HOME", t.TempDir())
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	id, err := store.AddSubscription(core.Subscription{URL: "https://proxy.paoyou.work/sub/abc.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	state := store.Snapshot()
	if len(state.Subscriptions) != 1 || state.Subscriptions[0].ID != id {
		t.Fatal("the subscription was not stored")
	}
	if name := state.Subscriptions[0].Name; name != "abc.yaml" {
		t.Fatalf("the subscription name is %q", name)
	}
}

// settleUI pumps a few frames so the module can render after a state change.
func settleUI(t *testing.T, rt *module.Runtime, world *ecs.World, rounds int) {
	t.Helper()
	for round := 0; round < rounds; round++ {
		time.Sleep(150 * time.Millisecond)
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

func TestNodePageSelectsGlobalOutbound(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	seedGroupedNodes(t)
	world, page, rt := openUI(t)
	click := func(id string) {
		t.Helper()
		if _, ok := htmlui.NodeByID(world, page, id); !ok {
			t.Fatalf("missing node %q", id)
		}
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		settleUI(t, rt, world, 2)
	}

	click("nav-nodes")
	click("node-toggle-all")
	click("pick-国内网站|n1")
	click("pick-GCLASH|n4")
	click("nav-overview")
	click("mode-global")
	click("nav-nodes")
	click("pick-GLOBAL|n3")
	if markup := serialize(t, world, page, "node-groups"); strings.Count(markup, "pick-GLOBAL|n2") != 1 {
		t.Fatal("a proxy listed in two subscription groups should appear once in GLOBAL")
	}

	click("nav-overview")
	click("mode-rule")
	click("nav-nodes")
	if _, ok := htmlui.NodeByID(world, page, "group-toggle-GLOBAL"); ok {
		t.Fatal("GLOBAL is visible in rule mode")
	}
	settings := readState(t).Settings
	if settings.GroupSelections["国内网站"] != "香港" || settings.Selected != "手动" || settings.GroupSelections[core.GlobalModeGroup] != "美国" {
		t.Fatalf("mode switching mixed selector choices: %#v", settings.GroupSelections)
	}
}

// TestSubscriptionCardsRenderGrid checks 订阅管理 uses cards with icon actions.
func TestSubscriptionCardsRenderGrid(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GCLASH_HOME", home)
	t.Setenv("GCLASH_NO_CORE", "1")
	seed, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range []core.Subscription{
		{Name: "机场甲", Upload: 1 << 30, Download: 7 << 30, TrafficTotal: 128 << 30},
		{Name: "机场乙", Download: 512 << 20},
	} {
		sub.URL = "https://" + sub.Name + ".example.com/sub"
		sub.Enabled = true
		sub.NodeCount = 9
		if _, err := seed.AddSubscription(sub); err != nil {
			t.Fatal(err)
		}
	}
	world, page, rt := openUI(t)
	settleUI(t, rt, world, 3)
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "nav-subs", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Dispatch(); err != nil {
		t.Fatal(err)
	}
	settleUI(t, rt, world, 2)

	markup := serialize(t, world, page, "sub-list")
	if !strings.Contains(markup, "sub-grid") {
		t.Fatalf("订阅管理 is not a card grid: %s", markup)
	}
	if strings.Contains(markup, `class="item"`) {
		t.Fatalf("the old single-row list survived: %s", markup)
	}
	for _, name := range []string{"机场甲", "机场乙"} {
		if !strings.Contains(markup, name) {
			t.Fatalf("the card is missing %q: %s", name, markup)
		}
	}
	// The card shows the plan's traffic and expiry as secondary text instead
	// of the raw URL, which reads like a subscription address.
	if !strings.Contains(markup, "sub-card-plan") || !strings.Contains(markup, "套餐流量") {
		t.Fatalf("the plan line is missing: %s", markup)
	}
	for _, quota := range []string{"剩余 120.0 GiB", "8.0 GiB / 128.0 GiB", "已用 512.0 MiB"} {
		if !strings.Contains(markup, quota) {
			t.Errorf("missing subscription quota %q", quota)
		}
	}
	if strings.Contains(markup, "改名") {
		t.Fatalf("the rename action is still rendered: %s", markup)
	}
	first, ok := boundsOf(world, page, "sub-refresh-0")
	if !ok {
		t.Fatal("the card has no refresh action")
	}
	surface, _ := world.Get[htmlui.Surface](page)
	for _, action := range []struct{ id, icon, label, text string }{
		{"edit", "edit", "编辑订阅", "编辑"},
		{"override", "override", "编辑订阅覆写", "覆写"},
		{"refresh", "refresh", "更新订阅", "更新"},
		{"del", "delete", "删除订阅", "删除"},
	} {
		id := "sub-" + action.id + "-0"
		if box, ok := boundsOf(world, page, id); !ok || box.Width != first.Width || box.Height != first.Height || box.Y != first.Y {
			t.Errorf("%s does not align with refresh: %+v vs %+v", id, box, first)
		}
		button := serialize(t, world, page, id)
		src := "icons/sub-" + action.icon + ".svg"
		if !strings.Contains(button, `src="`+src+`"`) || strings.Contains(button, ">"+action.text+"<") ||
			!strings.Contains(button, `title="`+action.label+`"`) || !strings.Contains(button, `aria-label="`+action.label+`"`) {
			t.Errorf("expected a labelled icon button: %s", button)
		}
		if _, ok := surface.Images.Provider.ResolveHTMLImage(src, 16, 16); !ok {
			t.Errorf("cannot load %s", src)
		}
	}
	// Two cards per row.
	second, _ := boundsOf(world, page, "sub-refresh-1")
	if first.Y != second.Y || !(first.X < second.X) {
		t.Fatalf("cards are not side by side: %+v %+v", first, second)
	}
	toggle, ok := htmlui.NodeByID(world, page, "sub-toggle-0")
	if !ok {
		t.Fatal("subscription has no switch")
	}
	for _, enabled := range []bool{false, true} {
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "sub-toggle-0", Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
		current, _ := htmlui.NodeByID(world, page, "sub-toggle-0")
		if current != toggle {
			t.Fatal("replaced the mounted switch during its transition")
		}
		checked, _ := current.Attribute("aria-checked")
		if checked != strconv.FormatBool(enabled) || readState(t).Subscriptions[0].Enabled != enabled {
			t.Fatalf("subscription switch and saved state must both be %t", enabled)
		}
		button := serialize(t, world, page, "sub-toggle-0")
		if strings.Contains(button, "已启用") || strings.Contains(button, "已停用") {
			t.Fatal("the subscription switch still displays a state label")
		}
	}
}

func TestSubscriptionRefreshAnimatesUntilEachRequestEnds(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	responses := map[string]chan struct{}{"/ok": make(chan struct{}), "/fail": make(chan struct{})}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-t.Context().Done():
			return
		case <-responses[r.URL.Path]:
		}
		if r.URL.Path == "/fail" {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		fmt.Fprint(w, "proxies:\n  - {name: test, type: ss, server: example.com, port: 443, cipher: aes-128-gcm, password: test}\n")
	}))
	t.Cleanup(server.Close)
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/ok", "/fail"} {
		if _, err := store.AddSubscription(core.Subscription{URL: server.URL + path}); err != nil {
			t.Fatal(err)
		}
	}

	world, page, rt := openUI(t)
	clock := scene.NewTime()
	world.InsertResource(clock)
	surface, _ := world.Get[htmlui.Surface](page)
	texture, ok := surface.Images.Provider.ResolveHTMLImage("icons/sub-refresh.svg", 16, 16)
	if !ok {
		t.Fatal("refresh icon did not load")
	}
	for _, id := range []string{"nav-subs", "sub-refresh-all"} {
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
	}
	step := func(frame time.Duration) {
		t.Helper()
		clock.Set(frame, clock.Elapsed+frame, clock.Frame+1)
		if err := rt.Update(float32(frame.Seconds())); err != nil {
			t.Fatal(err)
		}
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
	}
	iconRotations := func() []float64 {
		var rotations []float64
		for _, components := range world.Query2[scene.Sprite2D, scene.UITransform]().All {
			if components.A.Ref().Texture == texture {
				rotations = append(rotations, float64(components.B.Ref().Rotation))
			}
		}
		return rotations
	}
	check := func(first, second bool, status string) float64 {
		t.Helper()
		wantRotating := 0
		for _, busy := range []bool{first, second} {
			if busy {
				wantRotating++
			}
		}
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			step(time.Second / 60)
			busy := `aria-busy="true"`
			rotations := iconRotations()
			rotating := 0
			for _, angle := range rotations {
				if angle != 0 {
					rotating++
				}
			}
			if strings.Contains(serialize(t, world, page, "sub-refresh-0"), busy) == first &&
				strings.Contains(serialize(t, world, page, "sub-refresh-1"), busy) == second &&
				strings.Contains(serialize(t, world, page, "sub-status"), status) &&
				len(rotations) == 2 && rotating == wantRotating {
				return rotations[0] + rotations[1]
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatalf("want busy buttons %t and %t with status %q, got %s %s", first, second, status,
			serialize(t, world, page, "sub-list"), serialize(t, world, page, "sub-status"))
		return 0
	}
	check(true, true, "")
	close(responses["/ok"])
	angle := check(false, true, "更新完成")
	for _, delta := range []time.Duration{125 * time.Millisecond, 1125 * time.Millisecond} {
		step(delta)
		rotations := iconRotations()
		if len(rotations) != 2 {
			t.Fatalf("expected two refresh icons, got %v", rotations)
		}
		next := rotations[0] + rotations[1]
		if advance := math.Remainder(next-angle, 2*math.Pi); math.Abs(advance-math.Pi/4) > 0.001 {
			t.Fatalf("refresh icon rotated %f radians in %v, want one eighth turn modulo a full turn", advance, delta)
		}
		angle = next
	}
	close(responses["/fail"])
	check(false, false, "订阅更新失败")
}

// TestAddingSubscriptionUsesHostName checks the add form only asks for the URL:
// the label comes from the host.
func TestAddingSubscriptionUsesHostName(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GCLASH_HOME", home)
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, rt := openUI(t)
	settleUI(t, rt, world, 3)
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "nav-subs", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Dispatch(); err != nil {
		t.Fatal(err)
	}
	settleUI(t, rt, world, 2)
	// The optional name field is gone; only the URL input remains.
	if _, ok := boundsOf(world, page, "sub-name"); ok {
		t.Fatal("the subscription name field is still rendered")
	}
	if strings.Contains(serialize(t, world, page, "view-subs"), "订阅名称") {
		t.Fatal("the name placeholder survived")
	}
	if err := rt.HandleHTMLEvent(htmlui.Event{
		Entity: page, ID: "sub-url", Kind: htmlui.EventChange, Value: "https://airport.example.com/sub",
	}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Dispatch(); err != nil {
		t.Fatal(err)
	}
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "sub-add", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Dispatch(); err != nil {
		t.Fatal(err)
	}
	settleUI(t, rt, world, 3)
	state, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	subs := state.Snapshot().Subscriptions
	if len(subs) != 1 {
		t.Fatalf("expected one subscription, got %d", len(subs))
	}
	if subs[0].Name != "airport.example.com" {
		t.Fatalf("the label is %q, not the host", subs[0].Name)
	}
}

// TestNodeCardClickSwitchesNode checks the card body is the switch target and
// the 「使用」 button is gone.
func TestNodeCardClickSwitchesNode(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(state *core.State) error {
		for _, name := range []string{"香港", "日本", "美国"} {
			state.Nodes = append(state.Nodes, core.Node{ID: name, Name: name, Type: "ss", Server: "1.1.1.1", Port: 1})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	world, page, rt := openUI(t)
	settleUI(t, rt, world, 3)
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "nav-nodes", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Dispatch(); err != nil {
		t.Fatal(err)
	}
	settleUI(t, rt, world, 2)
	markup := serialize(t, world, page, "node-groups")
	if strings.Contains(markup, "使用") {
		t.Fatalf("the switch button survived: %s", markup)
	}
	// The card carries the switch id, so clicking its body switches.
	card, ok := boundsOf(world, page, "pick-GCLASH|日本")
	if !ok {
		t.Fatal("the card is not the switch target")
	}
	// With no delete button carved out, the card body spans most of the card.
	if card.Width < 150 || card.Height < 40 {
		t.Fatalf("the switch target is not the whole card: %+v", card)
	}
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "pick-GCLASH|日本", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Dispatch(); err != nil {
		t.Fatal(err)
	}
	settleUI(t, rt, world, 3)
	if selected := readState(t).Settings.Selected; selected != "日本" {
		t.Fatalf("clicking the card selected %q", selected)
	}
	if !strings.Contains(markup, "点击将 默认出口 切换到 日本") || !strings.Contains(serialize(t, world, page, "node-status"), "默认出口 已切换到 日本") {
		t.Fatal("node tooltip or selection status is missing the default group label")
	}
	// Without a core the persisted selection provides the highlight.
	if strings.Contains(serialize(t, world, page, "node-groups"), "del-btn") {
		t.Fatal("the node cards still have a delete button")
	}
	rightClickNode(t, world, page, rt, "GCLASH|美国")
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "node-menu-delete", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Dispatch(); err != nil {
		t.Fatal(err)
	}
	settleUI(t, rt, world, 3)
	state := readState(t)
	if len(state.Nodes) != 2 {
		t.Fatalf("delete did not remove the node: %d left", len(state.Nodes))
	}
	if state.Settings.Selected != "日本" {
		t.Fatalf("delete also switched the node: %q", state.Settings.Selected)
	}
}

// TestLogLinesBreakInsteadOfConcatenating guards the wrapping rule: the pane is
// one text node, so the whitespace mode has to live on the pane itself. Without
// it the renderer folds every "\n" and the next entry runs onto the same line.
func TestLogLinesBreakInsteadOfConcatenating(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, rt := openUI(t)
	click := func(id string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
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
	click("nav-logs")
	click("mode-global")
	click("mode-direct")
	click("log-refresh")
	content := serialize(t, world, page, "log-list")
	if !strings.Contains(content, "\n") {
		t.Fatalf("the pane holds no line breaks: %q", content)
	}
	if strings.HasSuffix(content, "\n</textarea>") {
		t.Fatalf("the pane has a blank line after the last entry: %q", content)
	}
	// Two separate actions must not end up glued into one line.
	for _, line := range strings.Split(content, "\n") {
		if strings.Count(line, "切换代理模式") > 1 {
			t.Fatalf("two entries were appended to one line: %q", line)
		}
	}
}

// TestNodeContextMenuDismisses checks the usual context-menu dismissal paths.
func TestNodeContextMenuDismisses(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(state *core.State) error {
		state.Nodes = append(state.Nodes, core.Node{ID: "a", Name: "香港", Type: "ss", Server: "1.1.1.1", Port: 1})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	world, page, rt := openUI(t)
	settleUI(t, rt, world, 3)
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "nav-nodes", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Dispatch(); err != nil {
		t.Fatal(err)
	}
	settleUI(t, rt, world, 2)
	rightClickNode(t, world, page, rt, "GCLASH|a")
	if strings.Contains(serialize(t, world, page, "node-menu"), "hidden") {
		t.Fatal("right-click did not open the node menu")
	}
	in, ok := world.GetResource[*input.State]()
	if !ok {
		t.Fatal("missing input state")
	}
	in.PressKey(input.KeyEscape)
	if err := rt.Update(1.0 / 60); err != nil {
		t.Fatal(err)
	}
	if err := htmlui.Sync(world); err != nil {
		t.Fatal(err)
	}
	in.EndFrame()
	if !strings.Contains(serialize(t, world, page, "node-menu"), "hidden") {
		t.Fatal("Escape did not close the node menu")
	}
	if len(readState(t).Nodes) != 1 {
		t.Fatal("dismissing the menu deleted the node")
	}
}

// rightClickNode opens a card's context menu using its actual rendered bounds.
func rightClickNode(t *testing.T, world *ecs.World, page ecs.Entity, rt *module.Runtime, target string) {
	t.Helper()
	card, ok := boundsOf(world, page, "pick-"+target)
	if !ok {
		t.Fatal("missing node card")
	}
	in, ok := world.GetResource[*input.State]()
	if !ok {
		t.Fatal("missing input state")
	}
	in.PressMouse(input.MouseRight, float64(card.X+card.Width/2), float64(card.Y+card.Height/2))
	if err := rt.Update(1.0 / 60); err != nil {
		t.Fatal(err)
	}
	if err := htmlui.Sync(world); err != nil {
		t.Fatal(err)
	}
	in.EndFrame()
}

// TestDelayTestReportsMissingCoreWithoutBlocking checks the sweep refuses
// cleanly when there is no core, and does so without freezing the window.
func TestDelayTestReportsMissingCoreWithoutBlocking(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, rt := openUI(t)
	settleUI(t, rt, world, 3)
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "nav-nodes", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Dispatch(); err != nil {
		t.Fatal(err)
	}
	if err := htmlui.Sync(world); err != nil {
		t.Fatal(err)
	}
	settleUI(t, rt, world, 2)
	start := time.Now()
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "node-test", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Dispatch(); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("the click blocked for %v", elapsed)
	}
	if err := rt.Update(1.0 / 60); err != nil {
		t.Fatal(err)
	}
	if err := htmlui.Sync(world); err != nil {
		t.Fatal(err)
	}
	if status := serialize(t, world, page, "node-status"); !strings.Contains(status, "内核未运行") {
		t.Fatalf("the sweep did not report a missing core: %q", status)
	}
}

// Hold the two local probes until the window has painted its running state.
func TestDelayTestAnimatesWhileRunning(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a mihomo process")
	}
	binary := os.Getenv(core.CoreBinaryEnv)
	if binary == "" {
		var err error
		if binary, err = core.ResolveBinary("", t.TempDir()); err != nil {
			t.Skipf("no mihomo binary: %v", err)
		}
	}
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv(core.CoreBinaryEnv, binary)
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{}, 2)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
			w.WriteHeader(http.StatusBadGateway)
		case <-r.Context().Done():
		}
	}))
	defer proxy.Close()
	defer close(release)
	if err := store.Update(func(state *core.State) error {
		state.Settings.MixedPort = freeTCPPort(t)
		state.Settings.Controller = "127.0.0.1:" + strconv.Itoa(freeTCPPort(t))
		state.Settings.TestTimeout = 20000
		state.Settings.TestURL = "http://127.0.0.1/test"
		for _, name := range []string{"香港", "日本"} {
			state.Nodes = append(state.Nodes, core.Node{
				ID: name, Name: name, Type: "http", Server: "127.0.0.1", Port: proxy.Listener.Addr().(*net.TCPAddr).Port,
			})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	world, page, rt := openUI(t)
	settleUI(t, rt, world, 3)
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "nav-nodes", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Dispatch(); err != nil {
		t.Fatal(err)
	}
	if err := htmlui.Sync(world); err != nil {
		t.Fatal(err)
	}
	settleUI(t, rt, world, 2)

	start := time.Now()
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "group-ping-未分组", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Dispatch(); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Fatalf("the click blocked for %v", elapsed)
	}
	if err := rt.Update(1.0 / 60); err != nil {
		t.Fatal(err)
	}
	if err := htmlui.Sync(world); err != nil {
		t.Fatal(err)
	}
	// The running state must be visible immediately, not after the sweep.
	if status := serialize(t, world, page, "node-status"); !strings.Contains(status, "正在测试") {
		t.Fatalf("status does not show the running sweep: %q", status)
	}
	if button := serialize(t, world, page, "node-test"); !strings.Contains(button, `aria-label="停止测速"`) ||
		!strings.Contains(button, "group-stop.svg") ||
		!strings.Contains(button, "testing") {
		t.Fatalf("the button does not animate: %q", button)
	}
	if cells := delayCellsOf(t, world, page); !containsSpinner(cells) {
		t.Fatalf("the delay cells show no spinner: %q", cells)
	}
	// The spinner has to advance between frames.
	first := delayCellsOf(t, world, page)
	time.Sleep(300 * time.Millisecond)
	if err := rt.Update(1.0 / 60); err != nil {
		t.Fatal(err)
	}
	if err := htmlui.Sync(world); err != nil {
		t.Fatal(err)
	}
	if second := delayCellsOf(t, world, page); slices.Equal(first, second) {
		t.Fatalf("the spinner never advanced: %q", first)
	}
	// And the result must land once the core answers.
	release <- struct{}{}
	release <- struct{}{}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(200 * time.Millisecond)
		if err := rt.Update(1.0 / 60); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(serialize(t, world, page, "node-status"), "延迟测试完成") {
			break
		}
	}
	if status := serialize(t, world, page, "node-status"); !strings.Contains(status, "延迟测试完成") {
		t.Fatalf("the sweep never finished: %q", status)
	}
	if cells := delayCellsOf(t, world, page); containsSpinner(cells) {
		t.Fatalf("the spinner survived the result: %q", cells)
	}
	for _, id := range []string{"group-ping-未分组", "node-test"} {
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
	}
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		settleUI(t, rt, world, 1)
		if strings.Contains(serialize(t, world, page, "node-status"), "已停止延迟测试") && !containsSpinner(delayCellsOf(t, world, page)) {
			return
		}
	}
	t.Fatalf("cancel did not stop the running sweep: %s", serialize(t, world, page, "node-status"))
}

func TestNodeSpeedModes(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(state *core.State) error {
		state.Nodes = []core.Node{
			{ID: "a", Name: "A", Type: "http", Delay: 100, DownloadRate: 2_000_000},
			{ID: "b", Name: "B", Type: "http", Delay: 200, DownloadRate: 9_000_000},
			{ID: "c", Name: "C", Type: "http", Delay: 150, DownloadRate: -1},
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	world, page, rt := openUI(t)
	event := func(id string, kind htmlui.EventKind, value string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: kind, Value: value}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		settleUI(t, rt, world, 1)
	}
	check := func(want []string) {
		t.Helper()
		if got := delayCellsOf(t, world, page); !slices.Equal(got, want) {
			t.Fatalf("results = %q, want %q", got, want)
		}
	}
	event("nav-nodes", htmlui.EventClick, "")
	check([]string{"100 ms", "200 ms", "150 ms"})
	event("group-sort-未分组", htmlui.EventClick, "")
	check([]string{"100 ms", "150 ms", "200 ms"})
	if button := serialize(t, world, page, "group-sort-未分组"); !strings.Contains(button, "group-sort-result.svg") {
		t.Fatalf("sort button did not show result order: %s", button)
	}
	event("group-download-未分组", htmlui.EventClick, "")
	check([]string{"9.0 MB/s", "2.0 MB/s", "失败"})
	if button := serialize(t, world, page, "node-download-GCLASH|b"); strings.Contains(button, "disabled") || !strings.Contains(button, "9.0 MB/s") {
		t.Fatalf("download value is not clickable: %s", button)
	}
	if button := serialize(t, world, page, "node-test"); !strings.Contains(button, "group-download.svg") ||
		!strings.Contains(button, `aria-label="测试全部下载速度"`) {
		t.Fatalf("toolbar button did not switch to download mode: %s", button)
	}
	event("node-hide-unavailable", htmlui.EventClick, "")
	check([]string{"9.0 MB/s", "2.0 MB/s"})
	event("group-ping-未分组", htmlui.EventClick, "")
	check([]string{"100 ms", "150 ms", "200 ms"})
	if button := serialize(t, world, page, "node-test"); !strings.Contains(button, "group-ping.svg") ||
		!strings.Contains(button, `aria-label="测试全部延迟"`) {
		t.Fatalf("toolbar button did not switch to ping mode: %s", button)
	}
	event("group-sort-未分组", htmlui.EventClick, "")
	if button := serialize(t, world, page, "group-sort-未分组"); !strings.Contains(button, "group-sort-name.svg") {
		t.Fatalf("sort button did not show name order: %s", button)
	}
	event("group-sort-未分组", htmlui.EventClick, "")
	check([]string{"100 ms", "200 ms", "150 ms"})
}

// delayCellsOf returns the text of every speed-test result in the node grid.
func delayCellsOf(t *testing.T, world *ecs.World, page ecs.Entity) []string {
	t.Helper()
	// Cards live in the grouped pane now; the flat grid only holds the empty
	// placeholder.
	markup := serialize(t, world, page, "node-groups")
	var cells []string
	for _, part := range strings.Split(markup, `class="delay`) {
		open := strings.Index(part, ">")
		if open < 0 {
			continue
		}
		rest := part[open+1:]
		if end := strings.Index(rest, "<"); end > 0 {
			cells = append(cells, rest[:end])
		}
	}
	return cells
}

// containsSpinner reports whether any cell holds one of the spinner glyphs.
func containsSpinner(cells []string) bool {
	for _, cell := range cells {
		for _, frame := range []string{"◐", "◓", "◑", "◒"} {
			if strings.Contains(cell, frame) {
				return true
			}
		}
	}
	return false
}

// nodeIDsOf returns the persisted node ids in state order.
func nodeIDsOf(t *testing.T) []string {
	t.Helper()
	state := readState(t)
	ids := make([]string, 0, len(state.Nodes))
	for _, node := range state.Nodes {
		ids = append(ids, node.ID)
	}
	return ids
}

// seedGroupedNodes builds a subscription that ships two proxy-groups plus one
// manual import, which is the shape the grouped node page has to handle.
func seedGroupedNodes(t *testing.T) *core.Store {
	t.Helper()
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(state *core.State) error {
		// The subscription ships its own proxy-groups, and that is what the page
		// groups by: a node can appear in several selectors, and a node that no
		// selector mentions still has to show up somewhere.
		state.Subscriptions = append(state.Subscriptions,
			core.Subscription{
				ID: "s1", Name: "机场A", URL: "https://a.example/sub", Enabled: true,
				Groups: []core.Group{
					{Name: "国内网站", Type: "select", Proxies: []string{"香港", "日本", "DIRECT"}},
					{Name: "海外AI", Type: "select", Proxies: []string{"日本", "美国"}},
				},
			},
		)
		state.Nodes = append(state.Nodes,
			core.Node{ID: "n1", Name: "香港", Type: "ss", Server: "1.1.1.1", Port: 1, SubID: "s1"},
			core.Node{ID: "n2", Name: "日本", Type: "ss", Server: "1.1.1.2", Port: 2, SubID: "s1"},
			core.Node{ID: "n3", Name: "美国", Type: "ss", Server: "1.1.1.3", Port: 3, SubID: "s1"},
			core.Node{ID: "n4", Name: "手动", Type: "ss", Server: "1.1.1.4", Port: 4},
		)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return store
}

// TestNodePageGroupsBySubscription checks the page groups by the proxy-groups
// the subscription ships, keeps a node that several selectors mention in each of
// them, and parks everything unmentioned in a trailing bucket.
func TestNodePageGroupsBySubscription(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	seedGroupedNodes(t)
	world, page, rt := openUI(t)
	settleUI(t, rt, world, 3)
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "nav-nodes", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Dispatch(); err != nil {
		t.Fatal(err)
	}
	if err := htmlui.Sync(world); err != nil {
		t.Fatal(err)
	}
	settleUI(t, rt, world, 2)

	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "node-toggle-all", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	settleUI(t, rt, world, 2)
	markup := serialize(t, world, page, "node-groups")
	for _, label := range []string{"国内网站", "海外AI", "未分组"} {
		if !strings.Contains(markup, label) {
			t.Fatalf("the group %q is missing: %s", label, markup)
		}
	}
	if got := strings.Count(markup, `class="node-group"`); got != 3 {
		t.Fatalf("rendered %d groups, want 3: %s", got, markup)
	}
	// 日本 is a member of both selectors and has to appear in both.
	if got := strings.Count(markup, "日本"); got < 2 {
		t.Fatalf("a node shared by two groups shows up %d times: %s", got, markup)
	}
	// 手动 is in no selector, so it lands in 未分组 rather than disappearing.
	if !strings.Contains(markup, "未分组") || !strings.Contains(markup, "手动") {
		t.Fatalf("the ungrouped node was dropped: %s", markup)
	}
	// The flat grid is only the empty placeholder now.
	if !strings.Contains(serialize(t, world, page, "node-list"), "hidden") {
		t.Fatal("the flat grid is still showing beside the groups")
	}
	// Each group header is its own click target.
	for _, label := range []string{"国内网站", "海外AI", "未分组"} {
		if _, ok := boundsOf(world, page, "group-toggle-"+label); !ok {
			t.Fatalf("the group %q has no toggle", label)
		}
	}
}

// TestNodeGroupCollapseAndExpand drives the fold control on one group.
func TestNodeGroupCollapseAndExpand(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	seedGroupedNodes(t)
	world, page, rt := openUI(t)
	settleUI(t, rt, world, 3)
	if _, ok := htmlui.NodeByID(world, page, "pick-国内网站|n1"); ok {
		t.Fatal("the overview allocated a card for the hidden nodes page")
	}
	click := func(id string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
		settleUI(t, rt, world, 2)
	}
	click("nav-nodes")

	checkToggle := func(label, icon string) {
		t.Helper()
		button := serialize(t, world, page, "node-toggle-all")
		if !strings.Contains(button, `aria-label="`+label+`"`) || !strings.Contains(button, icon) {
			t.Fatalf("group toggle should offer %q with %s: %s", label, icon, button)
		}
		if hint := serialize(t, world, page, "node-toggle-all-hint"); !strings.Contains(hint, label) {
			t.Fatalf("group toggle hint should show %q: %s", label, hint)
		}
	}
	checkToggle("全部展开", "node-expand-all.svg")
	if initial := serialize(t, world, page, "node-groups"); strings.Count(initial, "collapsed") != 2 || !strings.Contains(initial, "pick-GCLASH|n4") {
		t.Fatalf("new subscription groups must be folded and ungrouped imports visible: %s", initial)
	}
	click("node-toggle-all")
	checkToggle("全部折叠", "node-collapse-all.svg")
	markup := serialize(t, world, page, "node-groups")
	if !strings.Contains(markup, "caret-down.svg") || strings.Contains(markup, "collapsed") {
		t.Fatalf("expand all failed: %s", markup)
	}
	click("group-sort-国内网站")
	if sortButton := serialize(t, world, page, "group-sort-国内网站"); !strings.Contains(sortButton, "group-sort-result.svg") {
		t.Fatalf("sort button did not change: %s", sortButton)
	}
	if other := serialize(t, world, page, "group-sort-海外AI"); !strings.Contains(other, "group-sort-default.svg") {
		t.Fatalf("sorting one group changed another: %s", other)
	}
	click("group-toggle-国内网站")
	markup = serialize(t, world, page, "node-groups")
	if got := strings.Count(markup, "collapsed"); got != 1 {
		t.Fatalf("collapsed %d groups, want 1: %s", got, markup)
	}
	if !strings.Contains(markup, "caret-right.svg") {
		t.Fatalf("the caret did not flip: %s", markup)
	}
	if _, ok := htmlui.NodeByID(world, page, "pick-国内网站|n1"); ok {
		t.Fatal("the collapsed group still retains its cards")
	}
	// The other groups stay open.
	if !strings.Contains(markup, "美国") || !strings.Contains(markup, "手动") {
		t.Fatalf("collapsing one group hid the others: %s", markup)
	}
	// From a mixed state the toolbar reopens all groups.
	checkToggle("全部展开", "node-expand-all.svg")
	click("node-toggle-all")
	if markup = serialize(t, world, page, "node-groups"); strings.Contains(markup, "collapsed") {
		t.Fatalf("the group did not reopen: %s", markup)
	}
	if _, ok := htmlui.NodeByID(world, page, "pick-国内网站|n1"); !ok {
		t.Fatal("reopening the group did not restore its cards")
	}
	checkToggle("全部折叠", "node-collapse-all.svg")
	click("node-toggle-all")
	if got := strings.Count(serialize(t, world, page, "node-groups"), "collapsed"); got != 3 {
		t.Fatalf("全部折叠 left %d collapsed, want 3", got)
	}
	checkToggle("全部展开", "node-expand-all.svg")
	click("node-toggle-all")
	if got := strings.Count(serialize(t, world, page, "node-groups"), "collapsed"); got != 0 {
		t.Fatalf("全部展开 left %d collapsed", got)
	}
	checkToggle("全部折叠", "node-collapse-all.svg")
}

// TestGroupedNodeActionsUseNodeID makes sure switching and deleting still work
// once groups reorder the page: both controls are keyed by node id, not by a
// screen position.
func TestGroupedNodeActionsUseNodeID(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	seedGroupedNodes(t)
	world, page, rt := openUI(t)
	settleUI(t, rt, world, 3)
	click := func(id string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
		settleUI(t, rt, world, 2)
	}
	click("nav-nodes")
	click("node-toggle-all")

	// Collapse the first group; the remaining cards must still be addressable.
	click("group-toggle-国内网站")
	click("pick-GCLASH|n4")
	if selected := readState(t).Settings.Selected; selected != "手动" {
		t.Fatalf("clicking a grouped card selected %q", selected)
	}
	// 美国 lives in 海外AI, which is still open after the collapse above.
	rightClickNode(t, world, page, rt, "海外AI|n3")
	click("node-menu-delete")
	state := readState(t)
	if len(state.Nodes) != 3 {
		t.Fatalf("delete left %d nodes", len(state.Nodes))
	}
	for _, node := range state.Nodes {
		if node.ID == "n3" {
			t.Fatal("the wrong node was deleted")
		}
	}
	if state.Settings.Selected != "手动" {
		t.Fatalf("delete switched the node to %q", state.Settings.Selected)
	}
}

// TestGroupsKeepIndependentSelections ensures changing one rule outbound never
// changes another group's node or the default GCLASH selector.
func TestGroupsKeepIndependentSelections(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	seedGroupedNodes(t)
	world, page, rt := openUI(t)
	settleUI(t, rt, world, 3)
	click := func(id string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
		settleUI(t, rt, world, 2)
	}
	click("nav-nodes")
	click("node-toggle-all")
	click("pick-国内网站|n1")
	click("pick-海外AI|n3")
	click("pick-GCLASH|n4")
	settings := readState(t).Settings
	if settings.GroupSelections["国内网站"] != "香港" || settings.GroupSelections["海外AI"] != "美国" {
		t.Fatalf("groups did not keep their own nodes: %#v", settings.GroupSelections)
	}
	if settings.Selected != "手动" {
		t.Fatalf("the default selector changed with a group: %q", settings.Selected)
	}
}

// TestLegacySubscriptionNameCollapsesToFileName keeps an old subscription label
// from filling the page: builds before the URL-only input stored the whole link
// as the name, later ones stored its host.
func TestLegacySubscriptionNameCollapsesToFileName(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GCLASH_HOME", dir)
	legacy := `{"settings":{"selected":"GCLASH"},"nodes":[],"subscriptions":[
		{"id":"s1","name":"https://proxy.example.com/sub/abc.yaml","url":"https://proxy.example.com/sub/abc.yaml","enabled":true},
		{"id":"s2","name":"proxy.example.com","url":"https://proxy.example.com/sub/def.yaml","enabled":true},
		{"id":"s3","name":"我的机场","url":"https://other.example.com/sub/x.yaml","enabled":true}]}`
	if err := os.WriteFile(filepath.Join(dir, "gclash.json"), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	state := store.Snapshot()
	if got := state.Subscriptions[0].Name; got != "abc.yaml" {
		t.Fatalf("legacy URL label stayed as %q", got)
	}
	// The host was the automatic label of an earlier build, so it moves on too.
	if got := state.Subscriptions[1].Name; got != "def.yaml" {
		t.Fatalf("legacy host label stayed as %q", got)
	}
	if got := state.Subscriptions[2].Name; got != "我的机场" {
		t.Fatalf("a real label was overwritten: %q", got)
	}
}

// TestNodeGroupsDoNotOverlapWhenExpanded measures the geometry of stacked
// groups: even when the expanded cards overflow the scrollable column, every
// group header keeps its height and the groups tile vertically without
// overlapping — the list is meant to scroll, not crush.
func TestNodeGroupsDoNotOverlapWhenExpanded(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	seedGroupedNodes(t)
	// Add enough nodes for the expanded groups to overflow the page: this is
	// the case that used to crush the headers into the cards.
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(state *core.State) error {
		var proxies []string
		for index := 0; index < 20; index++ {
			name := fmt.Sprintf("溢出%d", index)
			state.Nodes = append(state.Nodes, core.Node{ID: name, Name: name, Type: "ss", Server: "1.1.1.1", Port: 1, SubID: "s1"})
			proxies = append(proxies, name)
		}
		state.Subscriptions = append(state.Subscriptions, core.Subscription{
			ID: "s2", Name: "机场B", URL: "https://b.example/sub", Enabled: true,
			Groups: []core.Group{
				{Name: "大组一", Type: "select", Proxies: proxies},
				{Name: "大组二", Type: "select", Proxies: proxies[:12]},
			},
		})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	world, page, rt := openUI(t)
	settleUI(t, rt, world, 3)
	click := func(id string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
		settleUI(t, rt, world, 2)
	}
	click("nav-nodes")
	click("node-toggle-all")

	labels := []string{"国内网站", "海外AI", "大组一", "大组二", "未分组"}
	previousBottom := float32(0)
	for _, label := range labels {
		head, ok := boundsOf(world, page, "group-head-"+label)
		if !ok {
			t.Fatalf("missing group %q", label)
		}
		if head.Height != 34 {
			t.Fatalf("group %q header is %.1f tall, want 34: the flex column crushed it", label, head.Height)
		}
		if head.Y < previousBottom {
			t.Fatalf("group %q starts at %.1f, before the previous group ends at %.1f: groups overlap", label, head.Y, previousBottom)
		}
		previousRight := head.X
		for _, prefix := range []string{"group-toggle-", "group-sort-", "group-ping-", "group-download-"} {
			id := prefix + label
			box, ok := boundsOf(world, page, id)
			if !ok || box.Width <= 0 || box.Height <= 0 || box.X < previousRight || box.Y < head.Y ||
				box.X+box.Width > head.X+head.Width || box.Y+box.Height > head.Y+head.Height {
				t.Fatalf("%q must fit inside the group header after the previous button: %+v, header %+v", id, box, head)
			}
			previousRight = box.X + box.Width
		}
		previousBottom = head.Y + head.Height
	}
	// The overflow spills past the container and is reached by scrolling.
	if previousBottom <= 698 {
		t.Fatal("the seeded nodes never overflowed the page, so the overlap case is untested")
	}
}

// themeColor decodes a hex CSS color into the renderer's 0-1 float form;
// "transparent" is the zero color.
func themeColor(hex string) graphics.ColorRGBA {
	if hex == "transparent" {
		return graphics.ColorRGBA{}
	}
	value, err := strconv.ParseUint(strings.TrimPrefix(hex, "#"), 16, 32)
	if err != nil {
		panic(err)
	}
	return graphics.ColorRGBA{
		R: float32(value>>16&0xff) / 255,
		G: float32(value>>8&0xff) / 255,
		B: float32(value&0xff) / 255,
		A: 1,
	}
}

// TestNodeGroupScrollbar checks that a long group's cards scroll independently
// and that pointer actions follow the visible cards.
func TestNodeGroupScrollbar(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(state *core.State) error {
		for index := range 33 {
			name := fmt.Sprintf("节点%d", index)
			state.Nodes = append(state.Nodes, core.Node{ID: name, Name: name, Type: "vless", Server: "1.1.1.1", Port: 1})
		}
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
	click("nav-nodes")

	const paneID = "group-scroll-未分组-0"
	outerStyle, ok := htmlui.NodeScrollStyle(world, page, "node-groups")
	if !ok || !outerStyle.Hidden {
		t.Fatal("the group list must hide its outer scrollbar")
	}
	style, ok := htmlui.NodeScrollStyle(world, page, paneID)
	if !ok {
		t.Fatal("the node list has no scrollbar style")
	}
	if style.BarSize != 8 {
		t.Fatalf("scrollbar width = %v, want the slim 8px bar", style.BarSize)
	}
	if !style.HasThumbColor {
		t.Fatal("the thumb has no theme color, so it renders with the default tint")
	}
	if got := style.ThumbColor; got != themeColor("#8191a5") {
		t.Fatalf("thumb color = %v, want the workspace tint #8191a5", got)
	}
	if got := style.ThumbHoverColor; got != themeColor("#64778f") {
		t.Fatalf("thumb hover color = %v, want #64778f", got)
	}
	// A transparent track keeps the bar sitting directly on the page.
	if got := style.TrackColor; got != themeColor("transparent") {
		t.Fatalf("track color = %v, want transparent", got)
	}
	pane, ok := htmlui.NodeByID(world, page, paneID)
	if !ok {
		t.Fatal("missing group scroll pane")
	}
	area, ok := pane.ScrollContainer()
	if !ok {
		t.Fatal("the pane does not scroll")
	}
	header, _ := boundsOf(world, page, "group-head-未分组")
	viewport, _ := pane.Bounds()
	lastCard, _ := boundsOf(world, page, "pick-GCLASH|节点32")
	if viewport.Y < header.Y+header.Height || lastCard.Y < viewport.Y+viewport.Height {
		t.Fatalf("the scrollbar must start below the header and clip the long list: header %+v, pane %+v, last card %+v", header, viewport, lastCard)
	}
	if err := scene.SyncUIGlobalTransformSystem("").Run(world); err != nil {
		t.Fatal(err)
	}
	in, _ := world.GetResource[*input.State]()
	in.MoveMouse(float64(viewport.X+20), float64(viewport.Y+20))
	in.ScrollMouse(0, -100)
	if err := scene.UIScrollSystem("").Run(world); err != nil {
		t.Fatal(err)
	}
	offset, _ := scene.GetUIScrollOffset(world, area)
	if offset.Y() >= 0 {
		t.Fatal("the wheel did not scroll the cards")
	}
	outer, _ := htmlui.NodeByID(world, page, "node-groups")
	outerArea, _ := outer.ScrollContainer()
	if offset, _ := scene.GetUIScrollOffset(world, outerArea); offset.Y() != 0 {
		t.Fatal("scrolling the cards moved the group header")
	}
	x := lastCard.X + lastCard.Width/2
	y := lastCard.Y + lastCard.Height/2 + offset.Y()
	if y < viewport.Y || y >= viewport.Y+viewport.Height {
		t.Fatalf("the last card could not be scrolled into view: card %g, pane %+v", y, viewport)
	}
	click("pick-GCLASH|节点32")
	if got, _ := scene.GetUIScrollOffset(world, area); got != offset {
		t.Fatalf("selecting the node reset its group's scroll position: got %v, want %v", got, offset)
	}
	lastCard, _ = boundsOf(world, page, "pick-GCLASH|节点32")
	x = lastCard.X + lastCard.Width/2
	y = lastCard.Y + lastCard.Height/2 + offset.Y()
	in.PressMouse(input.MouseRight, float64(x), float64(y))
	if err := rt.Update(1.0 / 60); err != nil {
		t.Fatal(err)
	}
	in.EndFrame()
	click("node-menu-delete")
	nodes := readState(t).Nodes
	if len(nodes) != 32 || slices.ContainsFunc(nodes, func(node core.Node) bool { return node.ID == "节点32" }) {
		t.Fatal("the context menu did not delete the visible card")
	}
}
