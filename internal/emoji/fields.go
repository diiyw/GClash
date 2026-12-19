package emoji

import (
	"slices"

	"github.com/onix-engine/onix/ecs"
	"github.com/onix-engine/onix/graphics"
	"github.com/onix-engine/onix/scene"
	"github.com/onix-engine/onix/text"
	"github.com/onix-engine/onix/ui"
	htmlui "github.com/onix-engine/onix/ui/html"
)

// Field text also drives native selection, editing and the clipboard. Reserve
// each emoji's original byte range as one inline object, then paint its glyph
// at the position assigned by the native multiline layout.
func fieldSystem() ecs.SystemConfig {
	return ecs.SystemConfig{
		Name: "layout_field_emoji", After: []string{"sync_ui"}, Before: []string{"sync_ui_after_layout"},
		System: func(c *ecs.SystemContext) error {
			for entity, row := range c.World.Query2[htmlui.ControlText, scene.Text2D](c.Changed[scene.Text2D]()).All {
				control := row.A.Ref().Control
				if !c.World.Has[ui.TextField](control) {
					continue
				}
				syncFieldEmoji(c, entity, control, row.B)
			}
			return nil
		},
	}
}

func syncFieldEmoji(c *ecs.SystemContext, entity, control ecs.Entity, access ecs.ComponentAccess[scene.Text2D]) {
	label := access.Ref()
	paint := c.World.GetRef[fieldEmojiPaint](entity)
	var objects []scene.TextInlineObject2D
	var glyphs []text.Glyph
	var cache *text.GlyphCache
	if label.Font != nil {
		for match := range system().matches(label.Value.String()) {
			if cache == nil {
				cache = label.Font.GlyphCache(label.FontSize, label.DPI)
			}
			glyph := cache.Glyph(match.glyph)
			if !glyph.Visible() {
				continue
			}
			objects = append(objects, scene.TextInlineObject2D{
				Start: match.start, End: match.end, Width: glyph.Advance, Height: 1,
			})
			glyphs = append(glyphs, glyph)
		}
	}
	if !slices.Equal(objects, label.InlineObjects) {
		label = access.Mut()
		label.InlineObjects = objects
		c.World.GetMut[ui.TextField](control).ScrollInitialized = false
	}
	if len(objects) == 0 {
		if paint != nil {
			c.Commands.Remove[scene.SpriteLayers2D](entity)
			c.Commands.Remove[fieldEmojiPaint](entity)
		}
		return
	}
	cache.FlushUploads()
	metrics := cache.Metrics()
	fontBaseline := float32(metrics.Height+metrics.Ascent-metrics.Descent) / 128
	lineDescent := max(float32(metrics.Height)/64-fontBaseline, objects[0].Height)
	rects := make([]scene.TextRangeRect2D, len(objects))
	for i, object := range objects {
		bounds, ok := scene.MeasureTextRangeRects2D(label, object.Start, object.End)
		if !ok {
			continue
		}
		rect := bounds[0]
		// Range bounds start at the top of the line. Glyph offsets use the baseline.
		rect.Y += (rect.Height + fontBaseline - lineDescent) / 2
		rects[i] = rect
	}
	if paint != nil && paint.alpha == label.Alpha && slices.Equal(rects, paint.rects) && slices.Equal(glyphs, paint.glyphs) {
		return
	}
	c.Commands.Insert(entity, emojiLayers(cache, rects, glyphs, label.Alpha))
	c.Commands.Insert(entity, fieldEmojiPaint{rects, glyphs, label.Alpha})
}

func emojiLayers(cache *text.GlyphCache, rects []scene.TextRangeRect2D, glyphs []text.Glyph, alpha float32) scene.SpriteLayers2D {
	layers := scene.SpriteLayers2D{}
	for i, rect := range rects {
		if rect.Width == 0 {
			continue
		}
		glyph := glyphs[i]
		atlas, ok := cache.Atlas(glyph.Atlas)
		if !ok {
			continue
		}
		w, h := float32(atlas.Width), float32(atlas.Height)
		texture := graphics.NewSubTexture(atlas, int(glyph.Width), int(glyph.Height),
			float32(glyph.X)/w, float32(glyph.Y)/h, float32(glyph.Width)/w, float32(glyph.Height)/h, 0)
		layers.Layers = append(layers.Layers, scene.SpriteLayer2D{
			Visible: true, Anchor: scene.AnchorTopLeft,
			Transform: scene.SpriteLayerTransform2D{X: rect.X + glyph.OffsetX, Y: rect.Y + glyph.OffsetY},
			Sprite: scene.Sprite2D{Texture: texture, Tint: graphics.White, Alpha: alpha,
				Width: float32(glyph.Width), Height: float32(glyph.Height)},
		})
	}
	return layers
}

// Retain the glyphs while the sprites reference their atlas pages.
type fieldEmojiPaint struct {
	rects  []scene.TextRangeRect2D
	glyphs []text.Glyph
	alpha  float32
}
