package main

import (
	"os"
	"testing"

	"github.com/onix-engine/onix/project"
	htmlui "github.com/onix-engine/onix/ui/html"
	windowsvg "github.com/onix-engine/onix/window/codec/svg"
)

// Runtime src changes are invisible to the release asset collector. Declare
// both states so navigation works with packaged resources as well as os.DirFS.
func TestNavigationIconsDeclaredForPackaging(t *testing.T) {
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
		for _, suffix := range []string{"", "-active"} {
			path := "resources/app/icons/nav-" + name + suffix + ".svg"
			if !declared[path] {
				t.Errorf("%s is not declared for packaging", path)
			}
		}
	}
}

// Nested grids must reserve their full height in the native renderer; a
// browser-only preview can miss a card collapsing around its controls.
func TestOverviewProxyControlsStayInsideCard(t *testing.T) {
	t.Setenv("GCLASH_HOME", t.TempDir())
	t.Setenv("GCLASH_NO_CORE", "1")
	world, page, _ := openUI(t)
	card, ok := boundsOf(world, page, "proxy-takeover")
	if !ok {
		t.Fatal("proxy card has no bounds")
	}
	for _, id := range []string{"toggle-sysproxy", "sysproxy-hint", "toggle-tun", "tun-hint", "tun-stack"} {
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
	check := func(theme string) {
		t.Helper()
		root, _ := htmlui.NodeByID(world, page, "app")
		class, _ := root.Attribute("class")
		button, _ := htmlui.NodeByID(world, page, "theme-"+theme)
		pressed, _ := button.Attribute("aria-pressed")
		if class != "app theme-"+theme || pressed != "true" {
			t.Fatalf("wanted theme %s, got root %q and pressed %q", theme, class, pressed)
		}
	}
	check("light")
	click("nav-settings")
	click("theme-dark")
	check("dark")
	click("nav-nodes")
	click("node-hide-unavailable")
	world, page, rt = openUI(t)
	check("dark")
	click("nav-settings")
	click("theme-light")
	check("light")
	if got := readState(t).Settings.UIState; got["theme"] != "light" || got["hideUnavailable"] != "1" {
		t.Fatalf("unexpected saved preferences: %v", got)
	}
}
