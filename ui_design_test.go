package main

import (
	"fmt"
	"math"
	"net/url"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"

	"gclash/core"
	"gclash/internal/logview"

	"github.com/onix-engine/onix/ecs"
	"github.com/onix-engine/onix/input"
	"github.com/onix-engine/onix/project"
	"github.com/onix-engine/onix/project/compiler"
	"github.com/onix-engine/onix/scene"
	onixtext "github.com/onix-engine/onix/text"
	htmlui "github.com/onix-engine/onix/ui/html"
	"github.com/onix-engine/onix/window"
	windowsvg "github.com/onix-engine/onix/window/codec/svg"
)

func TestWindowUsesSystemFont(t *testing.T) {
	system := onixtext.DefaultFont()
	if system == nil {
		t.Skip("no system UI font available")
	}
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, _ := openUI(t)
	surface, _ := world.Get[htmlui.Surface](page)
	if surface.Font != system {
		t.Fatal("the window HTML surface does not use the system UI font")
	}
	for _, row := range world.Query2[htmlui.ControlText, scene.Text2D]().All {
		control := world.GetRef[htmlui.Control](row.A.Ref().Control)
		if control != nil && control.ID == "overview-group" {
			if row.B.Ref().Font != surface.Font {
				t.Fatal("the native overview select does not use the window font")
			}
			return
		}
	}
	t.Fatal("the native overview select has no rendered text")
}

func TestWindowTitlebar(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, rt := openUI(t)
	plan, err := compiler.CompileProject(os.DirFS("."), ".")
	if err != nil {
		t.Fatal(err)
	}
	config := plan.Spec.Window
	bar, ok := boundsOf(world, page, "titlebar")
	if !ok || config.Decorations != window.DecorationNone || config.TitleBarHeight != float64(bar.Height) || bar.Y != 0 {
		t.Fatalf("custom titlebar %+v does not match window %+v", bar, config)
	}
	titlebar, _ := htmlui.NodeByID(world, page, "titlebar")
	if _, native := titlebar.Attribute("data-native-buttons"); native != (runtime.GOOS == "darwin") {
		t.Fatalf("unexpected native button mode on %s", runtime.GOOS)
	}
	// Exercise both layouts on every build, including the compact navigation.
	for _, width := range []float32{1100, 480} {
		world.InsertResource(scene.ViewportSize{Width: width, Height: 380})
		titlebar.RemoveAttribute("data-native-buttons")
		settleUI(t, rt, world, 2)
		drag, ok := boundsOf(world, page, "titlebar-drag")
		if !ok || drag.X != 0 || drag.Width < width/2 || drag.Height > bar.Height {
			t.Fatalf("invalid titlebar drag area at width %g: %+v", width, drag)
		}
		right := drag.X + drag.Width
		for _, id := range []string{"window-minimize", "window-maximize", "window-close"} {
			button, ok := boundsOf(world, page, id)
			if !ok || button.X != right || button.Y != 0 || button.Height > bar.Height {
				t.Fatalf("%s does not follow the drag area at width %g: %+v", id, width, button)
			}
			control, ok := htmlui.ControlByID(world, page, id)
			if !ok || !htmlui.SetControlHover(world, control, true) {
				t.Fatalf("could not hover %s", id)
			}
			if err := htmlui.Sync(world); err != nil {
				t.Fatal(err)
			}
			control, _ = htmlui.ControlByID(world, page, id)
			sprite, ok := world.Get[scene.Sprite2D](control)
			if !ok || sprite.Shape.Radius != 0 {
				t.Fatalf("%s hover must have a square background, got %+v", id, sprite.Shape)
			}
			right += button.Width
		}
		if right != width {
			t.Fatalf("window buttons end at %g, want %g", right, width)
		}
		titlebar.SetAttribute("data-native-buttons", "true")
		settleUI(t, rt, world, 2)
		drag, ok = boundsOf(world, page, "titlebar-drag")
		if !ok || drag.X < 82 || drag.X+drag.Width != width {
			t.Fatalf("drag area must extend from the native buttons to the right edge: %+v", drag)
		}
		if _, visible := boundsOf(world, page, "window-close"); visible {
			t.Fatal("custom controls overlap the native window controls")
		}
	}
}

func TestWindowLayoutFollowsViewport(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	seedGroupedNodes(t)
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

	checkGrid := func(columns int) {
		t.Helper()
		left := bounds("overview-group")
		for _, id := range []string{"overview-nodes-label", "overview-sort", "overview-ping", "overview-download"} {
			right := bounds(id)
			if left.X+left.Width > right.X || right.Y >= left.Y+left.Height || left.Y >= right.Y+right.Height {
				t.Fatalf("overview toolbar overlaps or wraps at %s: %+v, %+v", id, left, right)
			}
			left = right
		}
		first, second := bounds(overviewPickID("手动")), bounds(overviewPickID("日本"))
		if columns == 3 {
			third, fourth := bounds(overviewPickID("美国")), bounds(overviewPickID("香港"))
			if first.Y != second.Y || second.Y != third.Y || first.X+first.Width > second.X || second.X+second.Width > third.X ||
				fourth.X != first.X || fourth.Y < first.Y+first.Height {
				t.Fatalf("expected three overview nodes per row: %+v, %+v, %+v, %+v", first, second, third, fourth)
			}
		} else if columns == 2 {
			third := bounds(overviewPickID("美国"))
			if first.Y != second.Y || first.X+first.Width > second.X || third.X != first.X || third.Y < first.Y+first.Height {
				t.Fatalf("expected two overview nodes per row: %+v, %+v, %+v", first, second, third)
			}
		} else if first.X != second.X || first.Y+first.Height > second.Y {
			t.Fatalf("expected one overview node per row: %+v, %+v", first, second)
		}
		delay, download := bounds("node-ping-GCLASH|n4"), bounds("node-download-GCLASH|n4")
		if first.Width < 24 || first.X+first.Width > delay.X || delay.X+delay.Width > download.X ||
			delay.Width < 24 || delay.Height < 24 || download.Width < 24 || download.Height < 24 {
			t.Fatalf("expected distinct node, delay and download targets: %+v, %+v, %+v", first, delay, download)
		}
		pane, card := bounds("overview-nodes"), bounds("proxy-takeover")
		if pane.Y < left.Y+left.Height || pane.Y+pane.Height > card.Y+card.Height || pane.X+pane.Width > card.X+card.Width {
			t.Fatalf("node viewport lies outside the panel or overlaps the toolbar: pane %+v, card %+v", pane, card)
		}
	}
	resize(1100, 720)
	checkGrid(3)
	resize(1440, 850)
	checkGrid(3)
	resize(741, 720)
	checkGrid(2)
	resize(480, 380)
	checkGrid(1)
	if settings := bounds("nav-settings"); settings.Y+settings.Height > 380 {
		t.Fatalf("settings navigation is outside the short window: %+v", settings)
	}

	click("nav-nodes")
	previousRight := float32(0)
	for _, id := range []string{"node-toggle-all", "node-test", "node-import-open"} {
		box := bounds(id)
		if box.X < previousRight || box.X+box.Width > 480 || box.Height != 34 ||
			(id != "node-import-open" && box.Width != box.Height) {
			t.Fatalf("node toolbar button %s is misaligned: %+v", id, box)
		}
		previousRight = box.X + box.Width
	}
	if filter := bounds("node-hide-unavailable"); previousRight != filter.X+filter.Width {
		t.Fatalf("node toolbar ends at %.1f, search row ends at %.1f", previousRight, filter.X+filter.Width)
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
	click("node-import-close")
	add, filter := bounds("node-import-open"), bounds("node-hide-unavailable")
	if add.X+add.Width != filter.X+filter.Width {
		t.Fatalf("wide node toolbar and search row have different right edges: %+v, %+v", add, filter)
	}
}

func TestOverviewNodeListScrollsWithinWindow(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(state *core.State) error {
		for i := range 45 {
			name := fmt.Sprintf("节点%02d", i)
			state.Nodes = append(state.Nodes, core.Node{ID: name, Name: name, Type: "ss", Server: "127.0.0.1", Port: 1})
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	world, page, rt := openUI(t)
	list, _ := htmlui.NodeByID(world, page, "overview-nodes")
	overview, _ := htmlui.NodeByID(world, page, "view-overview")
	for _, size := range [][2]float32{{1100, 720}, {1100, 900}, {620, 720}} {
		world.InsertResource(scene.ViewportSize{Width: size[0], Height: size[1]})
		settleUI(t, rt, world, 2)
		view, _ := overview.Bounds()
		card, _ := boundsOf(world, page, "proxy-takeover")
		pane, _ := list.Bounds()
		group, _ := boundsOf(world, page, "overview-group")
		last, _ := boundsOf(world, page, overviewPickID("DIRECT"))
		trend, ok := boundsOf(world, page, "overview-traffic")
		if !ok || card.Y+card.Height > trend.Y || math.Abs(float64(trend.Y+trend.Height-view.Y-view.Height)) > 1 || pane.Height < 46 || pane.Y < group.Y+group.Height || pane.Y+pane.Height > card.Y+card.Height {
			t.Fatalf("at %v: overview %+v, card %+v, list %+v, group %+v, trend %+v", size, view, card, pane, group, trend)
		}
		area, ok := list.ScrollContainer()
		if !ok || last.Y+last.Height <= pane.Y+pane.Height {
			t.Fatalf("expected an overflowing node list at %v: pane %+v, last node %+v", size, pane, last)
		}
		if err := scene.SyncUIGlobalTransformSystem("").Run(world); err != nil {
			t.Fatal(err)
		}
		in, _ := world.GetResource[*input.State]()
		in.MoveMouse(float64(pane.X+20), float64(pane.Y+18))
		in.ScrollMouse(0, -100)
		if err := scene.UIScrollSystem("").Run(world); err != nil {
			t.Fatal(err)
		}
		in.EndFrame()
		offset, _ := scene.GetUIScrollOffset(world, area)
		if y := last.Y + offset.Y(); y < pane.Y-1 || y+last.Height > pane.Y+pane.Height+1 {
			t.Fatalf("wheel could not reveal the last node at %v: offset %v, list %+v, last %+v", size, offset, pane, last)
		}
		if outer, ok := overview.ScrollContainer(); ok {
			scroll := world.GetRef[scene.UIScroll](outer)
			if scroll.ContentSize.Y() > scroll.ViewportSize.Y()+1 {
				t.Fatalf("node rows made the overview scroll at %v: content %v, viewport %v", size, scroll.ContentSize, scroll.ViewportSize)
			}
		}
	}
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "mode-direct", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	settleUI(t, rt, world, 2)
	pane, _ := list.Bounds()
	direct, ok := boundsOf(world, page, overviewPickID("DIRECT"))
	// The pick button sits inside the card's one-pixel border.
	if !ok || direct.Y != pane.Y+1 {
		t.Fatalf("the single direct-mode row should start at the top: node %+v, list %+v", direct, pane)
	}
	if area, ok := list.ScrollContainer(); ok {
		scroll := world.GetRef[scene.UIScroll](area)
		if scroll.ContentSize.Y() > scroll.ViewportSize.Y() {
			t.Fatalf("the single direct-mode row still scrolls: content %v, viewport %v", scroll.ContentSize, scroll.ViewportSize)
		}
	}
}

func TestLargeListsMountOnlyNearbyRows(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(s *core.State) error {
		s.Settings.Selected = "n150"
		for i := range 300 {
			id := fmt.Sprintf("n%03d", i)
			s.Nodes = append(s.Nodes, core.Node{ID: id, Name: id, Type: "ss", Server: "127.0.0.1", Port: 1})
			s.Settings.ExtraRules = append(s.Settings.ExtraRules, "DOMAIN-SUFFIX,"+id+".example,DIRECT")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	world, page, rt := openUI(t)
	update := func() {
		t.Helper()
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
	send := func(event htmlui.Event) {
		t.Helper()
		event.Entity = page
		if err := rt.HandleHTMLEvent(event); err != nil {
			t.Fatal(err)
		}
		update()
		update()
	}
	checkScroll := func(id, first, last string) {
		t.Helper()
		pane, _ := htmlui.NodeByID(world, page, id)
		box, _ := pane.Bounds()
		area, ok := pane.ScrollContainer()
		if !ok {
			t.Fatalf("%s is not scrollable", id)
		}
		if _, found := htmlui.NodeByID(world, page, last); found {
			t.Fatalf("%s mounted the last row on the first screen", id)
		}
		if err := scene.SyncUIGlobalTransformSystem("").Run(world); err != nil {
			t.Fatal(err)
		}
		in, _ := world.GetResource[*input.State]()
		in.MoveMouse(float64(box.X+20), float64(box.Y+18))
		in.ScrollMouse(0, -10000)
		if err := scene.UIScrollSystem("").Run(world); err != nil {
			t.Fatal(err)
		}
		in.EndFrame()
		update()
		update()
		if _, found := htmlui.NodeByID(world, page, first); found {
			t.Errorf("%s retained the first row after scrolling", id)
		}
		offset, _ := scene.GetUIScrollOffset(world, area)
		row, found := boundsOf(world, page, last)
		if y := row.Y + offset.Y(); !found || y < box.Y-1 || y+row.Height > box.Y+box.Height+1 {
			t.Errorf("%s did not reveal %s: pane %+v, offset %v, row %+v", id, last, box, offset, row)
		}
	}
	update()
	// Shared icons and font atlases are excluded. The chart background
	// and rounded buttons should render as native shapes.
	checkTextures := func(view string) {
		t.Helper()
		if pixels := htmlui.Metrics(world, page).TexturePixels; pixels > 64*1024 {
			t.Errorf("%s retained %d surface texture pixels", view, pixels)
		}
	}
	checkTextures("overview")
	checkScroll("overview-nodes", overviewPickID("n000"), overviewPickID("DIRECT"))
	send(htmlui.Event{ID: "nav-nodes", Kind: htmlui.EventClick})
	checkTextures("node page")
	checkScroll("group-scroll-未分组-0", "pick-GCLASH|n000", "pick-GCLASH|n299")
	send(htmlui.Event{ID: "group-toggle-未分组", Kind: htmlui.EventClick})
	send(htmlui.Event{ID: "group-current-未分组", Kind: htmlui.EventClick})
	update()
	pane, _ := htmlui.NodeByID(world, page, "group-scroll-未分组-0")
	box, _ := pane.Bounds()
	area, _ := pane.ScrollContainer()
	offset, _ := scene.GetUIScrollOffset(world, area)
	current, found := boundsOf(world, page, "pick-GCLASH|n150")
	if y := current.Y + offset.Y(); !found || y < box.Y-1 || y+current.Height > box.Y+box.Height+1 {
		t.Fatalf("locating the current member did not expand and scroll: pane %+v offset %v, row %+v", box, offset, current)
	}
	send(htmlui.Event{ID: "nav-rules", Kind: htmlui.EventClick})
	send(htmlui.Event{ID: "rule-search", Kind: htmlui.EventChange, Value: ".example"})
	checkScroll("rule-scroll", "extrarule-del-0", "extrarule-del-299")
	send(htmlui.Event{ID: "extrarule-del-299", Kind: htmlui.EventClick})
	if rules := readState(t).Settings.ExtraRules; len(rules) != 299 || rules[298] != "DOMAIN-SUFFIX,n298.example,DIRECT" {
		t.Fatal("deleting the last visible rule changed the wrong rule")
	}
	send(htmlui.Event{ID: "rule-search", Kind: htmlui.EventChange, Value: "n003.example"})
	if _, ok := boundsOf(world, page, "extrarule-del-3"); !ok {
		t.Fatal("search missed a rule outside the mounted rows")
	}
}

func TestNodeGroupsReleaseOffscreenCards(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	store, err := core.Open("")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(func(s *core.State) error {
		var names []string
		for i := range 120 {
			name := fmt.Sprintf("n%03d", i)
			names = append(names, name)
			s.Nodes = append(s.Nodes, core.Node{ID: name, Name: name, Type: "ss", Server: "127.0.0.1", Port: 1})
		}
		sub := core.Subscription{ID: "sub", Enabled: true}
		for i := range 8 {
			sub.Groups = append(sub.Groups, core.Group{Name: fmt.Sprintf("g%d", i), Type: "select", Proxies: names})
		}
		s.Subscriptions = append(s.Subscriptions, sub)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	world, page, rt := openUI(t)
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "nav-nodes", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	settleUI(t, rt, world, 2)
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "node-toggle-all", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	settleUI(t, rt, world, 2)
	scroll := func(id string, y float32) float32 {
		t.Helper()
		pane, _ := htmlui.NodeByID(world, page, id)
		area, ok := pane.ScrollContainer()
		if !ok {
			t.Fatalf("cannot scroll %s", id)
		}
		state := world.GetMut[scene.UIScroll](area)
		state.Position[1] = -min(y, state.ContentSize.Y()-state.ViewportSize.Y())
		settleUI(t, rt, world, 2)
		return world.GetRef[scene.UIScroll](area).ContentSize.Y()
	}
	check := func(present, absent string) {
		t.Helper()
		if _, ok := htmlui.NodeByID(world, page, present); !ok {
			t.Errorf("missing visible card %s", present)
		}
		if _, ok := htmlui.NodeByID(world, page, absent); ok {
			t.Errorf("retained offscreen card %s", absent)
		}
	}
	check("pick-g0|n000", "pick-g7|n000")
	scroll("group-scroll-g0-0", 10000)
	check("pick-g0|n119", "pick-g0|n000")
	height := scroll("node-groups", 10000)
	check("pick-g7|n000", "pick-g0|n119")
	if got := scroll("node-groups", 0); got != height {
		t.Errorf("outer scroll height changed from %g to %g", height, got)
	}
	check("pick-g0|n119", "pick-g7|n000")
}

func TestTrafficTableLayoutAndScrolling(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, rt := openUI(t)
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "nav-traffic", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	if err := rt.Dispatch(); err != nil {
		t.Fatal(err)
	}
	settleUI(t, rt, world, 2)
	list, _ := htmlui.NodeByID(world, page, "traffic-list")
	template, _ := htmlui.NodeByID(world, page, "traffic-row-template")
	for _, status := range []string{"active", "closed"} {
		row := template.Clone()
		row.SetAttribute("id", "test-"+status)
		info, _ := row.FindByID("traffic-info")
		info.SetAttribute("id", "test-info-"+status)
		closeButton, _ := row.FindByID("traffic-close")
		closeButton.SetAttribute("id", "test-close-"+status)
		closeButton.SetHidden(status == "closed")
		if !list.Append(row) {
			t.Fatalf("could not add %s traffic row", status)
		}
	}
	row := template.Clone()
	for _, id := range []string{"traffic-row-template", "traffic-state", "traffic-host", "traffic-chain", "traffic-rule", "traffic-upload", "traffic-download", "traffic-start", "traffic-info", "traffic-close"} {
		cell, _ := row.FindByID(id)
		cell.RemoveAttribute("id")
	}
	for range 20 {
		if !list.Append(row.Clone()) {
			t.Fatal("could not fill the traffic list")
		}
	}
	scroll, _ := htmlui.NodeByID(world, page, "traffic-scroll")
	for _, width := range []float32{1100, 480} {
		world.InsertResource(scene.ViewportSize{Width: width, Height: 720})
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
		info, infoVisible := boundsOf(world, page, "test-info-active")
		closeButton, closeVisible := boundsOf(world, page, "test-close-active")
		if !infoVisible || !closeVisible || info.Width != 24 || closeButton.Width != 24 || info.Y != closeButton.Y || info.X+info.Width > closeButton.X {
			t.Fatalf("active connection buttons at width %g are misaligned: %+v, %+v", width, info, closeButton)
		}
		closedInfo, visible := boundsOf(world, page, "test-info-closed")
		if !visible || closedInfo.X != info.X || closedInfo.Y <= info.Y {
			t.Fatalf("closed connection detail button at width %g is misaligned: %+v, active %+v", width, closedInfo, info)
		}
		pane, _ := scroll.Bounds()
		area, ok := scroll.ScrollContainer()
		bar := world.GetRef[scene.UIScroll](area)
		if !ok || bar == nil || !bar.Vertical || bar.ContentSize.Y() <= bar.ViewportSize.Y() {
			t.Fatalf("the traffic list at width %g has no vertical scroll range", width)
		}
		for _, column := range []string{"host", "chain", "rule"} {
			header, headerVisible := boundsOf(world, page, "traffic-head-"+column)
			cell, cellVisible := boundsOf(world, page, "traffic-"+column)
			if !headerVisible || !cellVisible || header.X != cell.X || header.Width != cell.Width {
				t.Fatalf("%s at width %g: header %+v, body cell %+v", column, width, header, cell)
			}
		}
		for _, column := range []string{"upload", "download"} {
			button, buttonVisible := boundsOf(world, page, "traffic-sort-"+column)
			cell, cellVisible := boundsOf(world, page, "traffic-"+column)
			headerGap := math.Abs(float64(button.Y + button.Height - pane.Y))
			if !buttonVisible || !cellVisible || button.X != cell.X || button.Width != cell.Width || headerGap > .01 || button.Height != 30 {
				t.Fatalf("%s sort button at width %g does not cover its header cell: button %+v, body cell %+v, pane %+v", column, width, button, cell, pane)
			}
		}
		if err := scene.SyncUIGlobalTransformSystem("").Run(world); err != nil {
			t.Fatal(err)
		}
		header, _ := htmlui.ControlByID(world, page, "traffic-sort-upload")
		headerBefore, _ := world.Get[scene.UIGlobalTransform](header)
		offsetBefore, _ := scene.GetUIScrollOffset(world, area)
		in, _ := world.GetResource[*input.State]()
		in.MoveMouse(float64(pane.X+20), float64(pane.Y+20))
		in.ScrollMouse(0, -1)
		if err := scene.UIScrollSystem("").Run(world); err != nil {
			t.Fatal(err)
		}
		in.EndFrame()
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
		if err := scene.SyncUIGlobalTransformSystem("").Run(world); err != nil {
			t.Fatal(err)
		}
		headerAfter, _ := world.Get[scene.UIGlobalTransform](header)
		offsetAfter, _ := scene.GetUIScrollOffset(world, area)
		if headerBefore.Matrix[13] <= 0 || headerAfter.Matrix != headerBefore.Matrix || offsetAfter.Y() >= offsetBefore.Y() {
			t.Fatalf("wheel at width %g: scroll offset %v to %v, header Y %g to %g", width, offsetBefore, offsetAfter, headerBefore.Matrix[13], headerAfter.Matrix[13])
		}
	}
}

// Runtime src changes are invisible to the release asset collector. Declare
// both states so navigation and node group controls work in packaged builds.
func TestDynamicIconsDeclaredForPackaging(t *testing.T) {
	plan, err := compiler.CompileProject(os.DirFS("."), ".")
	if err != nil {
		t.Fatal(err)
	}
	declared := make(map[string]bool)
	for _, mod := range plan.Mods {
		for _, resource := range mod.Resources {
			if resource.Kind == "image" {
				path, err := project.ResolveModResourcePath(mod.ID, resource.Path)
				if err != nil {
					t.Fatal(err)
				}
				declared[path] = true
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
	for _, name := range []string{"caret-down", "caret-right", "node-expand-all", "node-collapse-all", "group-sort-default", "group-sort-name", "group-sort-result", "group-ping", "group-download", "group-stop", "takeover-settings", "tun-install", "tun-uninstall", "sysproxy", "tun", "selected",
		"save", "save-dark", "check-refresh", "check-refresh-dark", "globe", "progress", "result-ok", "result-warn", "result-error", "service-google", "service-github", "service-youtube", "service-netflix", "service-chatgpt"} {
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
	for _, id := range []string{"toggle-sysproxy", "sysproxy-hint", "open-sysproxy-settings", "toggle-tun", "tun-hint", "tun-stack", "open-tun-settings", "overview-group", "overview-nodes", overviewPickID("DIRECT")} {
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
	node, _ := boundsOf(world, page, overviewPickID("DIRECT"))
	stack, _ := boundsOf(world, page, "tun-stack")
	if node.Y < group.Y+group.Height || group.Y < stack.Y+stack.Height {
		t.Fatalf("selectors do not fit below proxy controls: group %+v, node %+v, stack %+v", group, node, stack)
	}
}

func TestTunComponentFitsBesideSettings(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, _ := openUI(t)
	component, ok := htmlui.NodeByID(world, page, "tun-component")
	if !ok || !strings.Contains(serialize(t, world, page, "tun-component"), "hidden") {
		t.Fatal("the component action must stay hidden without a managed core")
	}
	// Exercise the macOS layout on other build hosts without installing anything.
	component.SetHidden(false)
	for _, width := range []float32{1100, 936, 820, 740, 600, 520, 480} {
		world.InsertResource(scene.ViewportSize{Width: width, Height: 720})
		if err := htmlui.Sync(world); err != nil {
			t.Fatal(err)
		}
		button, visible := boundsOf(world, page, "tun-component")
		settings, _ := boundsOf(world, page, "open-tun-settings")
		toggle, _ := boundsOf(world, page, "toggle-tun")
		option, _ := boundsOf(world, page, "tun-option")
		if !visible || button.Width < 16 || button.Y != settings.Y ||
			button.X+button.Width > settings.X || settings.X+settings.Width > toggle.X ||
			toggle.X+toggle.Width > option.X+option.Width {
			t.Fatalf("component, settings, toggle at %g: %+v, %+v, %+v in %+v", width, button, settings, toggle, option)
		}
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
	card, _ := htmlui.NodeByID(world, page, "proxy-takeover")
	if options := serialize(t, world, page, "overview-group"); !strings.Contains(options, ">默认出口</option>") || overviewControlValue(t, world, "overview-group") != core.GroupName {
		t.Fatalf("default selector must retain its internal value: %s", options)
	}
	for _, name := range []string{"香港", "日本", "美国", "手动", "DIRECT", "海外AI", "国内网站"} {
		button, found := card.FindByID(overviewPickID(name))
		if !found {
			t.Fatalf("%q is missing from the proxy panel", name)
		}
		if box, ok := button.Bounds(); !ok || box.Width <= 0 || box.Height <= 0 {
			t.Errorf("node %q is not expanded: %+v", name, box)
		}
		if markup := serialize(t, world, page, overviewPickID(name)); !strings.Contains(markup, name) {
			t.Errorf("missing node label %q: %s", name, markup)
		}
	}
	for _, row := range []struct{ id, delay, class, download string }{
		{"n1", "42 ms", "delay fast", "↓ 2.5 MB/s"}, {"n2", "超时", "delay dead", "↓ 失败"},
		{"n3", "未测", "delay", "↓ 900.0 kB/s"}, {"n4", "未测", "delay", "↓ 未测"},
	} {
		for id, value := range map[string]string{"node-ping-GCLASH|" + row.id: row.delay, "node-download-GCLASH|" + row.id: row.download} {
			markup := serialize(t, world, page, id)
			if _, ok := htmlui.ControlByID(world, page, id); !ok || strings.Contains(markup, "disabled") || !strings.Contains(markup, value) {
				t.Errorf("expected clickable %q on %s: %s", value, id, markup)
			}
		}
		if delay := serialize(t, world, page, "node-ping-GCLASH|"+row.id); !strings.Contains(delay, row.class) {
			t.Errorf("wrong delay color for %s: %s", row.id, delay)
		}
	}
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
		if summary := serialize(t, world, page, "overview-nodes-label"); !strings.Contains(summary, ">"+core.ProxyLabel(node)+"<") {
			t.Fatalf("current selection should show %q in %s", node, summary)
		}
		list := serialize(t, world, page, "overview-nodes")
		button := serialize(t, world, page, overviewPickID(node))
		if strings.Count(list, `aria-pressed="true"`) != 1 || !strings.Contains(button, `aria-pressed="true"`) {
			t.Fatalf("expected only %q to be selected in %s", node, list)
		}
	}
	event("overview-group", htmlui.EventChange, "国内网站")
	for _, first := range []string{"香港", "DIRECT", "香港"} {
		event("overview-sort", htmlui.EventClick, "")
		list := serialize(t, world, page, "overview-nodes")
		if strings.Index(list, `id="`+overviewPickID(first)+`"`) != strings.Index(list, `id="overview-pick-`) {
			t.Fatalf("expected %q first after sorting: %s", first, list)
		}
		check("国内网站", "香港")
	}
	if _, ok := htmlui.ControlByID(world, page, overviewPickID("美国")); ok {
		t.Fatal("a node from the previous group is still displayed")
	}
	event(overviewPickID("美国"), htmlui.EventClick, "")
	check("国内网站", "香港")
	event(overviewPickID("DIRECT"), htmlui.EventClick, "")
	event("overview-group", htmlui.EventChange, "海外AI")
	event(overviewPickID("美国"), htmlui.EventClick, "")
	check("海外AI", "美国")
	event("mode-global", htmlui.EventClick, "")
	if button := serialize(t, world, page, overviewPickID(core.GroupName)); !strings.Contains(button, `aria-label="默认出口"`) || !strings.Contains(button, ">默认出口 → 手动<") {
		t.Fatalf("global choice missing the default group label: %s", button)
	}
	event(overviewPickID("日本"), htmlui.EventClick, "")
	check(core.GlobalModeGroup, "日本")
	event("mode-direct", htmlui.EventClick, "")
	check("直连模式", "DIRECT")
	for _, id := range []string{"overview-sort", "overview-ping", "overview-download"} {
		if button := serialize(t, world, page, id); !strings.Contains(button, "disabled") {
			t.Errorf("%s is enabled in direct mode", id)
		}
	}
	event("mode-rule", htmlui.EventClick, "")
	check("海外AI", "美国")
	event("overview-group", htmlui.EventChange, "国内网站")
	check("国内网站", "DIRECT")
	world, page, _ = openUI(t)
	check("国内网站", "DIRECT")

	settings := readState(t).Settings
	if settings.GroupSelections["国内网站"] != "DIRECT" || settings.GroupSelections["海外AI"] != "美国" ||
		settings.GroupSelections[core.GlobalModeGroup] != "日本" || settings.Selected != core.GroupName {
		t.Fatalf("overview changed the wrong group: %+v", settings.GroupSelections)
	}
}

func overviewPickID(name string) string {
	return "overview-pick-" + url.PathEscape(name)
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
	bar, _ := boundsOf(world, page, "titlebar")
	nav, _ := boundsOf(world, page, "nav-overview")
	version, ok := boundsOf(world, page, "core-version")
	if !ok || box.Y < bar.Y+bar.Height || box.Y+box.Height > nav.Y ||
		version.X < nav.X || version.X+version.Width > nav.X+nav.Width || version.Y < nav.Y+nav.Height || version.Y+version.Height > 720 {
		t.Fatalf("sidebar logo and footer must surround the navigation: logo %+v, version %+v", box, version)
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
		refresh, _ := htmlui.NodeByID(world, page, "check-run-icon")
		want := "icons/check-refresh.svg"
		if theme == "dark" {
			want = "icons/check-refresh-dark.svg"
		}
		if got, _ := refresh.Attribute("src"); got != want {
			t.Fatalf("wanted %s refresh icon %q, got %q", theme, want, got)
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

func TestLogLevelSpansFollowNativeText(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, rt := openUI(t)
	click := func(id string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		settleUI(t, rt, world, 2)
	}
	readLabel := func() *scene.Text2D {
		t.Helper()
		if err := logview.System().Run(world); err != nil {
			t.Fatal(err)
		}
		for _, row := range world.Query2[htmlui.ControlText, scene.Text2D]().All {
			control := world.GetRef[htmlui.Control](row.A.Ref().Control)
			if control != nil && control.ID == "log-list" {
				return row.B.Ref()
			}
		}
		t.Fatal("missing native log label")
		return nil
	}
	click("mode-global")
	click("nav-logs")
	label := readLabel()
	content := label.Value.String()
	levels := make(map[string]scene.TextSpan2D)
	for _, span := range label.Spans {
		if span.Start < 0 || span.Start >= span.End || span.End > len(content) {
			t.Fatalf("invalid log span %+v for %q", span, content)
		}
		levels[content[span.Start:span.End]] = span
	}
	info, ok := levels["INFO"]
	if !ok {
		t.Fatalf("missing level after mixed-language log text: %q, spans %v", content, levels)
	}
	if warning, ok := levels["WARNING"]; ok && warning.Color == info.Color {
		t.Fatal("warnings and info use the same color")
	}
	click("log-clear")
	if label := readLabel(); len(label.Spans) != 0 {
		t.Fatalf("stale level spans after clearing logs: %v", label.Spans)
	}
}

func TestGeneralSettingsLayout(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, rt := openUI(t)
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "nav-settings", Kind: htmlui.EventClick}); err != nil {
		t.Fatal(err)
	}
	bounds := func(id string) htmlui.Rect {
		t.Helper()
		box, ok := boundsOf(world, page, id)
		if !ok || box.Width <= 0 || box.Height <= 0 {
			t.Fatalf("%s has no visible bounds: %+v", id, box)
		}
		return box
	}
	checkLayout := func(width, height float32) {
		t.Helper()
		size := scene.ViewportSize{Width: width, Height: height}
		world.InsertResource(size)
		settleUI(t, rt, world, 2)
		panel, backup := bounds("settings-general"), bounds("backup-card")
		if width >= 640 && backup.Y+backup.Height > panel.Y+panel.Height {
			t.Errorf("backup requires scrolling at %+v: panel=%+v backup=%+v", size, panel, backup)
		}
		checkCard := func(id string, children ...string) htmlui.Rect {
			t.Helper()
			card := bounds(id)
			for _, child := range children {
				box := bounds(child)
				if box.X < card.X || box.X+box.Width > card.X+card.Width || box.Y < card.Y || box.Y+box.Height > card.Y+card.Height {
					t.Errorf("%s outside %s at %+v: %+v %+v", child, id, size, box, card)
				}
			}
			return card
		}
		appearance := checkCard("appearance-card", "lang-97", "theme-light", "theme-dark", "desk-language", "desk-accent")
		startup := checkCard("startup-card", "set-autostart", "desk-silent", "desk-speed")
		history := checkCard("history-card", "set-record-traffic")
		update := checkCard("update-card", "app-version", "app-update-check")
		if language, accent := bounds("desk-language"), bounds("desk-accent"); language.X+language.Width > accent.X || language.Y != accent.Y {
			t.Errorf("language and accent controls misaligned at %+v: %+v %+v", size, language, accent)
		}
		if width < 640 {
			if appearance.Y+appearance.Height > startup.Y || startup.Y+startup.Height > history.Y || history.Y+history.Height > update.Y || update.Y+update.Height > backup.Y {
				t.Errorf("stacked settings overlap at %+v", size)
			}
		} else if appearance.X+appearance.Width > startup.X || appearance.Y != startup.Y ||
			appearance.X != history.X || startup.X != update.X || history.Y != update.Y ||
			startup.Y+startup.Height > update.Y || update.Y+update.Height > backup.Y {
			t.Errorf("misaligned general settings at %+v: %+v %+v %+v %+v", size, appearance, startup, history, update)
		}
	}
	checkLayout(1100, 720)
	checkLayout(800, 600)
	checkLayout(650, 720)
	checkLayout(500, 600)
	if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: "desk-language", Kind: htmlui.EventChange, Value: "en"}); err != nil {
		t.Fatal(err)
	}
	checkLayout(800, 600)
	checkLayout(1100, 720)
}

func TestSettingsSectionsKeepDraftsSeparateFromImmediateActions(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, rt := openUI(t)
	event := func(id string, kind htmlui.EventKind, value string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: kind, Value: value}); err != nil {
			t.Fatal(err)
		}
		settleUI(t, rt, world, 2)
	}
	click := func(id string) { t.Helper(); event(id, htmlui.EventClick, "") }
	checkSection := func(current string) {
		t.Helper()
		for _, name := range []string{"general", "network", "core"} {
			_, visible := boundsOf(world, page, "settings-"+name)
			tab, _ := htmlui.NodeByID(world, page, "settings-tab-"+name)
			pressed, _ := tab.Attribute("aria-pressed")
			if visible != (current == name) || (pressed == "true") != visible {
				t.Fatalf("selected %s but %s visible=%t pressed=%s", current, name, visible, pressed)
			}
		}
	}
	click("nav-settings")
	checkSection("general")
	if _, ok := boundsOf(world, page, "set-save"); ok {
		t.Fatal("immediate preferences should not need saving")
	}
	click("settings-tab-network")
	checkSection("network")
	event("set-port", htmlui.EventInput, "65536")
	click("set-save")
	if !strings.Contains(serialize(t, world, page, "set-status"), "65535") {
		t.Fatal("invalid port needs an actionable error")
	}
	event("set-port", htmlui.EventInput, "8123")
	click("set-ipv6")
	click("settings-tab-core")
	checkSection("core")
	click("settings-tab-general")
	click("theme-dark")
	click("desk-speed")
	got := readState(t).Settings
	if got.IPv6 || got.MixedPort == 8123 || got.UIState["theme"] != "dark" || !got.Desktop.TraySpeed {
		t.Fatal("general preferences applied the network draft or were lost")
	}
	if _, ok := boundsOf(world, page, "set-save"); !ok || !strings.Contains(serialize(t, world, page, "settings-hint"), "未保存") {
		t.Fatal("pending network edits are invisible on the general tab")
	}
	click("nav-overview")
	click("nav-settings")
	click("settings-tab-network")
	if value := overviewControlValue(t, world, "set-port"); value != "8123" {
		t.Fatalf("draft port = %q", value)
	}
	click("settings-tab-general")
	click("set-record-traffic")
	if readState(t).Settings.RecordTraffic {
		t.Fatal("recording preference should take effect immediately")
	}
	click("set-save")
	waitForSettingsSave(t, rt, world, page)
	if saved := readState(t).Settings; !saved.IPv6 || saved.MixedPort != 8123 || saved.RecordTraffic || saved.UIState["theme"] != "dark" || !saved.Desktop.TraySpeed {
		t.Fatal("saving the network draft lost changes to the port, IPv6, recording or theme")
	}
	if strings.Contains(serialize(t, world, page, "settings-hint"), "未保存") {
		t.Fatal("saved edits are still marked dirty")
	}
	click("nav-traffic")
	if !strings.Contains(serialize(t, world, page, "traffic-hint"), "网络记录已关闭") {
		t.Fatal("an empty table must distinguish disabled recording from zero connections")
	}
}

func TestRuleProvidersAndTrafficLayout(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, rt := openUI(t)
	click := func(id string) {
		t.Helper()
		if err := rt.HandleHTMLEvent(htmlui.Event{Entity: page, ID: id, Kind: htmlui.EventClick}); err != nil {
			t.Fatal(err)
		}
		settleUI(t, rt, world, 2)
	}
	click("nav-rules")
	initial, _ := boundsOf(world, page, "rule-scroll")
	if _, ok := boundsOf(world, page, "rule-source-url"); ok {
		t.Fatal("providers must start collapsed")
	}
	click("rule-sources-toggle")
	panel, ok := boundsOf(world, page, "rule-sources")
	pane, _ := boundsOf(world, page, "rule-scroll")
	if !ok || panel.Y+panel.Height > pane.Y || pane.Height >= initial.Height {
		t.Fatalf("provider panel %+v should reserve its own space above %+v", panel, pane)
	}
	click("rule-sources-toggle")
	pane, _ = boundsOf(world, page, "rule-scroll")
	if pane.Height != initial.Height {
		t.Fatalf("table did not reclaim space: %+v vs %+v", pane, initial)
	}
	click("nav-traffic")
	for _, width := range []float32{1100, 800, 480} {
		world.InsertResource(scene.ViewportSize{Width: width, Height: 720})
		settleUI(t, rt, world, 2)
		table, _ := boundsOf(world, page, "traffic-head-host")
		for _, id := range []string{"traffic-up-rate", "traffic-down-rate", "traffic-up-total", "traffic-down-total"} {
			box, ok := boundsOf(world, page, id)
			if !ok || box.Height < 10 || box.Y+box.Height > table.Y || box.X+box.Width > width {
				t.Fatalf("%s overlaps the table at %g: %+v, header %+v", id, width, box, table)
			}
		}
	}
}

func TestAutomaticGroupCards(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	store := seedGroupedNodes(t)
	if err := store.Update(func(s *core.State) error {
		s.Subscriptions[0].Groups = []core.Group{
			{Name: "节点选择", Type: "select", Proxies: []string{"自动选择", "香港", "日本"}},
			{Name: "自动选择", Type: "url-test", Config: map[string]any{"hidden": true}, Proxies: []string{"香港", "日本"}},
			{Name: "故障转移", Type: "fallback", Proxies: []string{"香港", "日本"}},
			{Name: "均衡", Type: "load-balance", Proxies: []string{"香港", "日本"}},
		}
		s.Subscriptions[0].Rules = []string{"MATCH,节点选择"}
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
		settleUI(t, rt, world, 1)
	}
	click := func(id string) { t.Helper(); event(id, htmlui.EventClick, "") }
	options := serialize(t, world, page, "overview-group")
	if strings.Contains(options, `value="自动选择"`) || strings.Contains(options, `value="均衡"`) || !strings.Contains(options, "故障转移") {
		t.Fatalf("unexpected visible selectors: %s", options)
	}
	click("nav-nodes")
	click("node-toggle-all")
	if _, ok := htmlui.NodeByID(world, page, "group-toggle-自动选择"); ok {
		t.Fatal("hidden group has a standalone section")
	}
	if _, ok := htmlui.NodeByID(world, page, "pick-节点选择|group:自动选择"); !ok {
		t.Fatal("hidden group missing from its parent")
	}
	click("pick-节点选择|group:自动选择")
	if got := readState(t).Settings.GroupSelections["节点选择"]; got != "自动选择" {
		t.Fatalf("parent selected %q", got)
	}
	click("pick-故障转移|n2")
	if got := serialize(t, world, page, "node-status"); !strings.Contains(got, "已固定 日本") {
		t.Fatalf("pin was reported as a manual switch: %s", got)
	}
	click("nav-overview")
	if path := serialize(t, world, page, "overview-path"); !strings.Contains(path, "节点选择") || !strings.Contains(path, "自动选择") {
		t.Fatalf("hidden active group missing from path: %s", path)
	}
	click(overviewPickID("日本"))
	if readState(t).Settings.GroupSelections["自动选择"] != "日本" {
		t.Fatal("overview did not pin hidden child")
	}
	click(overviewPickID("日本"))
	if readState(t).Settings.GroupSelections["自动选择"] != "" {
		t.Fatal("hidden child pin was not cleared")
	}
	click("overview-level-0")
	if _, ok := htmlui.NodeByID(world, page, overviewPickID("自动选择")); !ok {
		t.Fatal("parent picker is inaccessible")
	}
	event("overview-group", htmlui.EventChange, "故障转移")
	if got := serialize(t, world, page, overviewPickID("日本")); !strings.Contains(got, "取消固定") || strings.Contains(got, `aria-pressed="true"`) {
		t.Fatalf("offline pin was shown as an active route: %s", got)
	}
	click(overviewPickID("日本"))
	if got := readState(t).Settings.GroupSelections; got["节点选择"] != "自动选择" || got["故障转移"] != "" {
		t.Fatalf("unpin changed saved selections incorrectly: %v", got)
	}
	click("nav-settings")
	click("settings-tab-network")
	if !strings.Contains(serialize(t, world, page, "set-auto-close"), `aria-checked="true"`) {
		t.Fatal("auto-close should be enabled by default")
	}
	click("set-auto-close")
	click("set-save")
	waitForSettingsSave(t, rt, world, page)
	if !readState(t).Settings.DisableAutoClose {
		t.Fatal("auto-close setting not saved")
	}
}
