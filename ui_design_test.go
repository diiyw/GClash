package main

import (
	"bytes"
	"os"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"gclash/core"
	"gclash/internal/overview"

	"github.com/onix-engine/onix/ecs"
	"github.com/onix-engine/onix/font"
	"github.com/onix-engine/onix/project"
	"github.com/onix-engine/onix/scene"
	"github.com/onix-engine/onix/ui"
	htmlui "github.com/onix-engine/onix/ui/html"
	windowsvg "github.com/onix-engine/onix/window/codec/svg"
)

func TestWindowUsesSystemFont(t *testing.T) {
	system, err := font.LoadDefault()
	if err != nil {
		t.Skipf("no system UI font available: %v", err)
	}
	defer system.Close()
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, _ := openUI(t)
	surface, _ := world.Get[htmlui.Surface](page)
	if surface.Font == nil || surface.Font.Head != system.Head || !bytes.Equal(surface.Font.Data, system.Data) {
		t.Fatal("the window HTML surface does not use the system UI font")
	}
	for _, row := range world.Query2[htmlui.ControlText, scene.Text2D]().All {
		control := world.GetRef[htmlui.Control](row.A.Ref().Control)
		if control != nil && control.ID == "overview-node" {
			if row.B.Ref().Font != surface.Font {
				t.Fatal("the native overview select does not use the window font")
			}
			return
		}
	}
	t.Fatal("the native overview select has no rendered text")
}

func TestWindowLayoutFollowsViewport(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, rt := openUI(t)
	bounds := func(id string) htmlui.Rect {
		t.Helper()
		box, ok := boundsOf(world, page, id)
		if !ok || box.Width <= 0 || box.Height <= 0 {
			t.Fatalf("%s has no visible bounds: %+v", id, box)
		}
		return box
	}
	resize := func(width, height float32) {
		t.Helper()
		world.InsertResource(scene.ViewportSize{Width: width, Height: height})
		settleUI(t, rt, world, 2)
		if box := bounds("app"); box.Width != width || box.Height != height {
			t.Fatalf("app bounds = %+v, want %gx%g", box, width, height)
		}
	}
	click := func(id string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		settleUI(t, rt, world, 2)
	}

	resize(1440, 850)
	group, node := bounds("overview-group"), bounds("overview-node")
	if group.Y != node.Y || group.X >= node.X {
		t.Fatalf("wide overview selectors are misaligned: group %+v, node %+v", group, node)
	}
	resize(480, 380)
	group, node = bounds("overview-group"), bounds("overview-node")
	if group.X != node.X || group.Y+group.Height > node.Y {
		t.Fatalf("narrow overview selectors do not stack: group %+v, node %+v", group, node)
	}
	if settings := bounds("nav-settings"); settings.Y+settings.Height > 380 {
		t.Fatalf("settings navigation is outside the short window: %+v", settings)
	}

	click("nav-nodes")
	previousRight := float32(0)
	for _, id := range []string{"node-expand-all", "node-collapse-all", "node-test", "node-import-open"} {
		box := bounds(id)
		if box.X < previousRight || box.X+box.Width > 480 || box.Height != 34 ||
			(id != "node-import-open" && box.Width != box.Height) {
			t.Fatalf("node toolbar button %s is misaligned: %+v", id, box)
		}
		previousRight = box.X + box.Width
	}
	control, ok := htmlui.ControlByID(world, page, "node-test")
	if !ok || !htmlui.SetControlHover(world, control, true) {
		t.Fatal("could not hover the test button")
	}
	if err := htmlui.Sync(world); err != nil {
		t.Fatal(err)
	}
	button, hint := bounds("node-test"), bounds("node-test-hint")
	if hint.Y < button.Y+button.Height || hint.X < 0 || hint.X+hint.Width > 480 {
		t.Fatalf("node test hint is clipped or overlaps its button: hint %+v, button %+v", hint, button)
	}
	click("node-import-open")
	for _, size := range [][2]float32{{480, 380}, {1100, 720}} {
		resize(size[0], size[1])
		if overlay := bounds("node-import-dialog"); overlay.Width != size[0] || overlay.Height != size[1] {
			t.Fatalf("dialog overlay does not cover the window: %+v", overlay)
		}
		if field := bounds("node-input"); field.X < 0 || field.X+field.Width > size[0] || field.Y+field.Height > size[1] {
			t.Fatalf("node import field is clipped: %+v", field)
		}
	}
}

// Runtime src changes are invisible to the release asset collector. Declare
// both states so navigation and node group controls work in packaged builds.
func TestDynamicIconsDeclaredForPackaging(t *testing.T) {
	plan, err := project.CompileProject(os.DirFS("."), ".")
	if err != nil {
		t.Fatal(err)
	}
	declared := make(map[string]bool)
	for _, mod := range plan.Mods {
		for _, resource := range mod.Resources {
			if resource.Kind == "image" {
				declared[resource.Path] = true
			}
		}
	}
	for _, name := range []string{"overview", "subs", "nodes", "rules", "traffic", "logs", "settings"} {
		for _, suffix := range []string{"", "-active", "-active-light"} {
			path := "resources/app/icons/nav-" + name + suffix + ".svg"
			if !declared[path] {
				t.Errorf("%s is not declared for packaging", path)
			}
		}
	}
	for _, name := range []string{"caret-down", "caret-right", "node-expand-all", "node-collapse-all", "group-sort-default", "group-sort-name", "group-sort-result", "group-ping", "group-download", "group-stop", "takeover-settings"} {
		path := "resources/app/icons/" + name + ".svg"
		if !declared[path] {
			t.Errorf("%s is not declared for packaging", path)
		}
	}
}

// Nested grids must reserve their full height in the native renderer; a
// browser-only preview can miss a card collapsing around its controls.
func TestOverviewProxyControlsStayInsideCard(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, _ := openUI(t)
	overview := serialize(t, world, page, "view-overview")
	for _, removed := range []string{"代理接管", "当前节点"} {
		if strings.Contains(overview, removed) {
			t.Fatalf("overview still shows %q", removed)
		}
	}
	card, ok := boundsOf(world, page, "proxy-takeover")
	if !ok {
		t.Fatal("proxy card has no bounds")
	}
	for _, id := range []string{"toggle-sysproxy", "sysproxy-hint", "open-sysproxy-settings", "toggle-tun", "tun-hint", "tun-stack", "open-tun-settings", "overview-group", "overview-node"} {
		box, ok := boundsOf(world, page, id)
		if !ok || box.Width <= 0 || box.Height <= 0 {
			t.Fatalf("%s is not visible: %+v", id, box)
		}
		if box.X < card.X || box.Y < card.Y || box.X+box.Width > card.X+card.Width || box.Y+box.Height > card.Y+card.Height {
			t.Fatalf("%s overflows proxy card: control %+v, card %+v", id, box, card)
		}
	}
	system, _ := boundsOf(world, page, "toggle-sysproxy")
	tun, _ := boundsOf(world, page, "toggle-tun")
	if system.Y != tun.Y || system.X+system.Width >= tun.X {
		t.Fatalf("proxy controls overlap or do not align: system %+v, TUN %+v", system, tun)
	}
	group, _ := boundsOf(world, page, "overview-group")
	node, _ := boundsOf(world, page, "overview-node")
	stack, _ := boundsOf(world, page, "tun-stack")
	if group.Y != node.Y || group.X+group.Width >= node.X || group.Y < stack.Y+stack.Height {
		t.Fatalf("selectors do not fit below proxy controls: group %+v, node %+v, stack %+v", group, node, stack)
	}
}

func TestOverviewNetworkSettings(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, rt := openUI(t)
	send := func(id string, kind htmlui.EventKind, value string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: kind, Value: value}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
	}
	click := func(id string) { send(id, htmlui.EventClick, "") }
	change := func(id, value string) { send(id, htmlui.EventChange, value) }
	click("open-sysproxy-settings")
	if got := serialize(t, world, page, "proxy-bypass-list"); !strings.Contains(got, "169.254.0.0/16") || !strings.Contains(got, "remove-proxy-bypass-0") {
		t.Fatalf("default bypass rules are missing editable chips: %s", got)
	}
	click("remove-proxy-bypass-0")
	change("proxy-bypass", "*.example.com; intranet")
	click("add-proxy-bypass")
	send("proxy-bypass", htmlui.EventSubmit, "<local>")
	if got := serialize(t, world, page, "proxy-bypass-list"); strings.Contains(got, "127.0.0.0/8") ||
		!strings.Contains(got, "*.example.com") || !strings.Contains(got, "intranet") || !strings.Contains(got, "&lt;local&gt;") {
		t.Fatalf("bypass chips did not reflect the edits: %s", got)
	}
	change("proxy-mixed-port", "65536")
	click("save-sysproxy-settings")
	if got := serialize(t, world, page, "sysproxy-settings-error"); !strings.Contains(got, "65535") {
		t.Fatalf("invalid port did not show a form error: %s", got)
	}
	change("proxy-mixed-port", "8190")
	click("proxy-allow-lan")
	click("save-sysproxy-settings")
	settings := readState(t).Settings
	bypass := settings.ProxyBypassEntries()
	if settings.MixedPort != 8190 || !settings.AllowLan || slices.Contains(bypass, "127.0.0.0/8") ||
		!slices.Contains(bypass, "*.example.com") || !slices.Contains(bypass, "intranet") || !slices.Contains(bypass, "<local>") {
		t.Fatalf("system proxy settings did not persist: %+v", settings)
	}
	if got := serialize(t, world, page, "sysproxy-hint"); !strings.Contains(got, "8190") {
		t.Fatalf("updated port did not reach the overview: %s", got)
	}
	world.InsertResource(scene.ViewportSize{Width: 480, Height: 380})
	click("open-tun-settings")
	settleUI(t, rt, world, 2)
	save, ok := boundsOf(world, page, "save-tun-settings")
	form, found := boundsOf(world, page, "tun-settings-form")
	if !ok || !found || save.Height <= 0 || save.Y+save.Height > 380 || form.Y+form.Height > save.Y {
		t.Fatalf("TUN form and footer do not fit the short window: form %+v, save %+v", form, save)
	}
	change("tun-option-stack", "mips")
	change("tun-mtu", "1400")
	change("tun-dns-hijack", "")
	change("tun-route-exclude", "invalid")
	click("save-tun-settings")
	if got := serialize(t, world, page, "tun-settings-error"); !strings.Contains(got, "CIDR") {
		t.Fatalf("invalid CIDR did not show a form error: %s", got)
	}
	change("tun-route-exclude", "192.168.0.0/16")
	click("save-tun-settings")
	settings = readState(t).Settings
	options := settings.EffectiveTunOptions()
	if settings.Tun || settings.TunStack != "mips" || options.MTU != 1400 || len(options.DNSHijack) != 0 ||
		len(options.RouteExcludeAddress) != 1 || options.RouteExcludeAddress[0] != "192.168.0.0/16" {
		t.Fatalf("inactive TUN settings did not persist: stack %s, options %+v", settings.TunStack, options)
	}
	click("open-tun-settings")
	change("tun-mtu", "1500")
	click("cancel-tun-settings")
	click("open-tun-settings")
	if got := serialize(t, world, page, "tun-mtu"); !strings.Contains(got, `value="1400"`) {
		t.Fatalf("cancelled draft was restored: %s", got)
	}
}

func TestOverviewSelectsNodesByGroup(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	store := seedGroupedNodes(t)
	if err := store.Update(func(state *core.State) error {
		state.Nodes[0].Delay, state.Nodes[0].DownloadRate = 42, 2_500_000
		state.Nodes[1].Delay, state.Nodes[1].DownloadRate = -1, -1
		state.Nodes[2].DownloadRate = 900_000
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	world, page, rt := openUI(t)
	options := make(map[string]string)
	var nodeControl ecs.Entity
	for entity := range world.Query[htmlui.Control]().All {
		control, _ := world.Get[htmlui.Control](entity)
		if control.ID == "overview-node" {
			nodeControl = entity
			for _, option := range control.Options {
				options[option.Value] = strings.Join(strings.Fields(option.Label), " ")
			}
		}
	}
	for value, want := range map[string]string{
		"香港": "香港 42 ms ↓ 2.5 MB/s", "日本": "日本 超时 ↓ 失败",
		"美国": "美国 未测 ↓ 900.0 kB/s", "手动": "手动 未测 ↓ 未测",
		"DIRECT": "DIRECT", "海外AI": "海外AI",
	} {
		if got := options[value]; got != want {
			t.Errorf("overview option %q displays %q, want %q", value, got, want)
		}
	}
	if err := ui.SyncHTML(world); err != nil {
		t.Fatal(err)
	}
	rt.SyncScopes()
	ui.SetHTMLSelectOpen(world, nodeControl, true)
	if err := overview.OverviewLatencySystem().Run(world); err != nil {
		t.Fatal(err)
	}
	checkSpan := func(text scene.Text2D, want string) scene.TextSpan2D {
		t.Helper()
		if len(text.Spans) != 1 {
			t.Fatalf("expected one colored reading in %q, got %v", text.Value, text.Spans)
		}
		span := text.Spans[0]
		if got := text.Value[span.Start:span.End]; got != want {
			t.Errorf("colored %q in %q, want %q", got, text.Value, want)
		}
		return span
	}
	rightEdges := func(text scene.Text2D, span scene.TextSpan2D) [2]float32 {
		t.Helper()
		var edges [2]float32
		for i, end := range []int{span.End, len(text.Value)} {
			x, _, _, _, ok := scene.TextCaretRect2D(&text, text.Value, utf8.RuneCountInString(text.Value[:end]))
			if !ok {
				t.Fatalf("cannot measure the readings in %q", text.Value)
			}
			edges[i] = x
		}
		return edges
	}
	selectedLabelFound := false
	var selectedEdges [2]float32
	for _, row := range world.Query2[htmlui.ControlText, scene.Text2D]().All {
		if row.A.Ref().Control == nodeControl {
			text := row.B.Get()
			selectedEdges = rightEdges(text, checkSpan(text, "未测"))
			selectedLabelFound = true
		}
	}
	if !selectedLabelFound {
		t.Fatal("selected node label is missing")
	}
	readings := map[string]string{"香港": "42 ms", "日本": "超时", "美国": "未测"}
	colors := make(map[int]bool)
	for _, row := range world.Query2[scene.Parent, scene.Text2D]().All {
		item, ok := world.Get[ui.SelectorItem](row.A.Ref().Entity)
		if ok && item.Owner == nodeControl {
			control := world.GetRef[htmlui.Control](nodeControl)
			if reading, ok := readings[control.Options[item.Index].Value]; ok {
				text := row.B.Get()
				span := checkSpan(text, reading)
				colors[span.Color.Int32()] = true
				if edges := rightEdges(text, span); edges != selectedEdges {
					t.Errorf("readings in %q end at %v, want %v", text.Value, edges, selectedEdges)
				}
			}
		}
	}
	if len(colors) != len(readings) {
		t.Fatalf("dropdown uses %d distinct colors for %d latency states", len(colors), len(readings))
	}
	ui.SetHTMLSelectOpen(world, nodeControl, false)
	event := func(id string, kind htmlui.EventKind, value string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: kind, Value: value}); err != nil {
			t.Fatal(err)
		}
		if err := rt.Dispatch(); err != nil {
			t.Fatal(err)
		}
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
	}
	check := func(group, node string) {
		t.Helper()
		if value := overviewControlValue(t, world, "overview-group"); value != group {
			t.Fatalf("overview group = %q, want %q", value, group)
		}
		if value := overviewControlValue(t, world, "overview-node"); value != node {
			t.Fatalf("overview node = %q, want %q", value, node)
		}
	}
	event("overview-group", htmlui.EventChange, "国内网站")
	event("overview-node", htmlui.EventChange, "美国")
	check("国内网站", "香港")
	event("overview-node", htmlui.EventChange, "DIRECT")
	event("overview-group", htmlui.EventChange, "海外AI")
	event("overview-node", htmlui.EventChange, "美国")
	check("海外AI", "美国")
	event("mode-global", htmlui.EventClick, "")
	event("overview-node", htmlui.EventChange, "日本")
	check(core.GlobalModeGroup, "日本")
	event("mode-direct", htmlui.EventClick, "")
	check("直连模式", "DIRECT")
	event("mode-rule", htmlui.EventClick, "")
	check("海外AI", "美国")
	event("overview-group", htmlui.EventChange, "国内网站")
	check("国内网站", "DIRECT")
	world, _, _ = openUI(t)
	check("国内网站", "DIRECT")

	settings := readState(t).Settings
	if settings.GroupSelections["国内网站"] != "DIRECT" || settings.GroupSelections["海外AI"] != "美国" ||
		settings.GroupSelections[core.GlobalModeGroup] != "日本" || settings.Selected != core.GroupName {
		t.Fatalf("overview changed the wrong group: %+v", settings.GroupSelections)
	}
}

func overviewControlValue(t *testing.T, world *ecs.World, id string) string {
	t.Helper()
	for entity := range world.Query[htmlui.Control]().All {
		control, _ := world.Get[htmlui.Control](entity)
		if control.ID == id {
			return htmlui.ControlValue(world, entity)
		}
	}
	t.Fatalf("missing control %q", id)
	return ""
}

func TestLogoLoadsInNativeSidebarAndWindow(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, _ := openUI(t)
	box, ok := boundsOf(world, page, "brand-logo")
	if !ok || box.Width <= 0 || box.Width != box.Height {
		t.Fatalf("logo is not a visible square: %+v", box)
	}
	surface, _ := world.Get[htmlui.Surface](page)
	if surface.Images == nil || surface.Images.Provider == nil {
		t.Fatal("sidebar has no image provider")
	}
	if texture, ok := surface.Images.Provider.ResolveHTMLImage("logo.svg", box.Width, box.Height); !ok || texture == nil {
		t.Fatal("logo does not resolve through the native SVG image decoder")
	}
	data, err := os.ReadFile("resources/app/logo.svg")
	if err != nil {
		t.Fatal(err)
	}
	icon, err := (windowsvg.Decoder[windowsvg.Size128]{}).DecodeIcon(data)
	if err != nil {
		t.Fatal(err)
	}
	if icon.Bounds().Dx() != 128 || icon.Bounds().Dy() != 128 {
		t.Fatalf("window icon has incorrect dimensions: %v", icon.Bounds())
	}
	if _, _, _, alpha := icon.At(64, 64).RGBA(); alpha == 0 {
		t.Fatal("window icon is transparent at its center")
	}
}

func TestThemeSelectionSurvivesOtherPreferencesAndRestart(t *testing.T) {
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
	check := func(theme, activeNav, iconSuffix string) {
		t.Helper()
		root, _ := htmlui.NodeByID(world, page, "app")
		class, _ := root.Attribute("class")
		button, _ := htmlui.NodeByID(world, page, "theme-"+theme)
		pressed, _ := button.Attribute("aria-pressed")
		if class != "app theme-"+theme || pressed != "true" {
			t.Fatalf("wanted theme %s, got root %q and pressed %q", theme, class, pressed)
		}
		icon, _ := htmlui.NodeByID(world, page, activeNav+"-icon")
		src, _ := icon.Attribute("src")
		if want := "icons/" + activeNav + iconSuffix + ".svg"; src != want {
			t.Fatalf("wanted %s theme icon %q, got %q", theme, want, src)
		}
	}
	check("light", "nav-overview", "-active-light")
	click("nav-settings")
	click("theme-dark")
	check("dark", "nav-settings", "-active")
	click("nav-nodes")
	click("node-hide-unavailable")
	world, page, rt = openUI(t)
	check("dark", "nav-overview", "-active")
	click("nav-settings")
	click("theme-light")
	check("light", "nav-settings", "-active-light")
	if got := readState(t).Settings.UIState; got["theme"] != "light" || got["hideUnavailable"] != "1" {
		t.Fatalf("unexpected saved preferences: %v", got)
	}
}
