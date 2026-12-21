package emoji

import (
	"runtime"
	"testing"
	"unicode/utf8"

	"github.com/onix-engine/onix/ecs"
	"github.com/onix-engine/onix/scene"
	"github.com/onix-engine/onix/text"
	"github.com/onix-engine/onix/ui"
	htmlui "github.com/onix-engine/onix/ui/html"
)

func requireEmoji(t *testing.T) {
	t.Helper()
	if system() == nil {
		if runtime.GOOS == "linux" {
			t.Skip("no usable system emoji font installed")
		}
		t.Fatal("no usable system emoji font")
	}
}

func TestReopenRebuildsEmojiFont(t *testing.T) {
	requireEmoji(t)
	first := system()
	encoded := Display("🚀")
	r, _ := utf8.DecodeRuneInString(encoded)
	ui := text.DefaultFont()
	face, id := ui.ResolveGlyph(r)
	if id == 0 || face == ui.Face {
		t.Fatal("emoji fallback was not installed")
	}
	if err := ui.ReleaseGlyphCaches(); err != nil {
		t.Fatal(err)
	}
	Release()
	if Display("🚀") != encoded || system() == first {
		t.Fatal("reopen did not restore the emoji display map")
	}
	reloaded, next := ui.ResolveGlyph(r)
	if reloaded == face || next != id {
		t.Fatal("reopen did not load a fresh fallback with the original glyph ID")
	}
}

func TestSystemColorEmoji(t *testing.T) {
	requireEmoji(t)
	sequences := []string{"🚀", "✅", "👩🏽‍💻", "❤️", "1️⃣"}
	// Some Windows fonts have no country flag ligatures. Keep the original
	// Unicode pair in that case, never substitute a single indicator.
	if runtime.GOOS != "windows" || Display("🇦🇱") != "🇦🇱" {
		sequences = append(sequences, "🇦🇱", "🇯🇵")
	}
	for _, sequence := range sequences {
		display := Display(sequence)
		r, size := utf8.DecodeRuneInString(display)
		if size != len(display) || r <= glyphBase {
			t.Errorf("%q did not form one glyph: %q", sequence, display)
			continue
		}
		face, id := text.DefaultFont().ResolveGlyph(r)
		bitmap, err := face.RasterizeGlyph(id, 12)
		if id == 0 || id != uint16(r-glyphBase) || err != nil || bitmap == nil || bitmap.Color == nil {
			t.Errorf("%q did not resolve to a system color glyph: id=%d err=%v", sequence, id, err)
		}
	}
	if Display("🇦🇱") == Display("🇯🇵") {
		t.Fatal("different flags resolved to the same glyph")
	}
}

func TestEmojiFieldPaintTracksEdits(t *testing.T) {
	requireEmoji(t)
	f := text.DefaultFont()
	first := "🇦🇱"
	if Display(first) == first {
		first = "🚀"
	}
	value := first + "A\n👩🏽‍💻"
	world := ecs.NewWorld()
	fields := world.NewSpawner1[ui.TextField]()
	field := fields.Spawn(ui.TextField{Value: value})
	label := scene.NewText2D(value)
	label.Font, label.FontSize = f, 12
	labels := world.NewSpawner2[scene.Text2D, htmlui.ControlText]()
	entity := labels.Spawn(label, htmlui.ControlText{Control: field})
	system := fieldSystem()
	if err := system.Run(world); err != nil {
		t.Fatal(err)
	}
	got := world.GetRef[scene.Text2D](entity)
	if got.Value.String() != value || world.GetRef[ui.TextField](field).Value != value {
		t.Fatal("emoji shaping changed the input value")
	}
	objects := got.InlineObjects
	if len(objects) != 2 || value[objects[0].Start:objects[0].End] != first || value[objects[1].Start:objects[1].End] != "👩🏽‍💻" {
		t.Fatalf("incorrect source ranges: %+v", objects)
	}
	layers := world.GetRef[scene.SpriteLayers2D](entity)
	if layers == nil || len(layers.Layers) != 2 || layers.Layers[1].Transform.Y <= layers.Layers[0].Transform.Y {
		t.Fatalf("emoji did not paint on their respective lines: %+v", layers)
	}
	world.GetMut[scene.Text2D](entity).SetValue("plain text")
	if err := system.Run(world); err != nil {
		t.Fatal(err)
	}
	if world.Has[scene.SpriteLayers2D](entity) || len(world.GetRef[scene.Text2D](entity).InlineObjects) != 0 {
		t.Fatal("removing the emoji left a glyph or blank space")
	}
}
