package app

import (
	"testing"
	"unicode/utf8"

	"gclash/internal/emoji"

	"github.com/onix-engine/onix/ecs"
	"github.com/onix-engine/onix/font"
	"github.com/onix-engine/onix/scene"
	"github.com/onix-engine/onix/scene/node"
	"github.com/onix-engine/onix/text"
	"github.com/onix-engine/onix/ui"
	htmlui "github.com/onix-engine/onix/ui/html"
)

func TestDisplayEmojiUsesSingleColorGlyph(t *testing.T) {
	face, err := font.Load("fonts/emoji.ttf")
	if err != nil {
		t.Fatal(err)
	}
	defer face.Close()
	for _, sequence := range []string{"🇸🇬", "🇭🇰", "🇹🇼", "🇯🇵", "👩‍💻", "🇦🇱", "👩🏽‍💻", "↕️", "🚀", "1️⃣", "❤️"} {
		display := emoji.Display(sequence)
		glyph, size := utf8.DecodeRuneInString(display)
		if size != len(display) || display == sequence {
			t.Errorf("%q must display as a single alias, got %q", sequence, display)
			continue
		}
		id := face.GlyphIndex(glyph)
		bitmap, err := face.RasterizeGlyph(id, 12)
		if err != nil || id == 0 || bitmap == nil || bitmap.Color == nil {
			t.Errorf("%q has no color glyph: %v", sequence, err)
		}
	}
	if got := emoji.Display("Singapore 03 ↕ © ✈︎"); got != "Singapore 03 ↕ © ✈︎" {
		t.Errorf("plain text changed to %q", got)
	}
}

func TestEmojiLabelsAndEditableValues(t *testing.T) {
	const value = "🇦🇱 剩余流量 🚀 👩🏽‍💻"
	const markup = "<body><table><tr><td>" + value + "</td></tr></table><select><option>" + value +
		"</option></select><textarea readonly>" + value + "</textarea><input value='" + value + "'></body>"
	packed, err := htmlui.CompileDocument(markup)
	if err != nil {
		t.Fatal(err)
	}
	release, err := htmlui.OpenCompiledDocument(packed)
	if err != nil {
		t.Fatal(err)
	}
	pages := []htmlui.Surface{release}
	if compiledHTML {
		if err := prepareEmojiLabels(&htmlui.Surface{Value: markup}); err == nil {
			t.Fatal("compiled build accepted a page without a precompiled document")
		}
	} else {
		pages = append(pages, htmlui.Surface{Value: markup})
	}
	for _, page := range pages {
		if err := prepareEmojiLabels(&page); err != nil {
			t.Fatal(err)
		}
		var visit func(*node.Node)
		visit = func(n *node.Node) {
			switch n.Data {
			case "option", "input":
				if n.Data == "option" && n.Children[0].Data != emoji.Display(value) {
					t.Errorf("option label = %q", n.Children[0].Data)
				}
				if v, _ := n.Attr("value"); v != value {
					t.Errorf("%s value = %q", n.Data, v)
				}
			case "textarea":
				if v := n.Children[0].Data; v != value {
					t.Errorf("textarea contains %q", v)
				}
			case "td":
				if v := n.Children[0].Data; v != emoji.Display(value) {
					t.Errorf("traffic cell contains %q", v)
				}
			}
			for _, child := range n.Children {
				visit(child)
			}
		}
		visit(page.Document)
	}
}

func TestEmojiFieldPaintTracksEdits(t *testing.T) {
	face, err := font.Load("fonts/emoji.ttf")
	if err != nil {
		t.Fatal(err)
	}
	f := text.NewFont(face)
	defer f.Dispose()
	const value = "🇦🇱A\n👩🏽‍💻"
	world := ecs.NewWorld()
	fields := world.NewSpawner1[ui.TextField]()
	field := fields.Spawn(ui.TextField{Value: value})
	label := scene.NewText2D(value)
	label.Font, label.FontSize = f, 12
	labels := world.NewSpawner2[scene.Text2D, htmlui.ControlText]()
	entity := labels.Spawn(label, htmlui.ControlText{Control: field})
	system := emoji.FieldSystem()
	if err := system.Run(world); err != nil {
		t.Fatal(err)
	}
	got := world.GetRef[scene.Text2D](entity)
	if got.Value.String() != value || world.GetRef[ui.TextField](field).Value != value {
		t.Fatal("emoji shaping changed the input value")
	}
	objects := got.InlineObjects
	if len(objects) != 2 || value[objects[0].Start:objects[0].End] != "🇦🇱" || value[objects[1].Start:objects[1].End] != "👩🏽‍💻" {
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
