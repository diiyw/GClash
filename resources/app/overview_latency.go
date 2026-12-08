package app

import (
	"slices"

	"github.com/onix-engine/onix/ecs"
	"github.com/onix-engine/onix/graphics"
	"github.com/onix-engine/onix/scene"
	"github.com/onix-engine/onix/ui"
	htmlui "github.com/onix-engine/onix/ui/html"
)

type overviewLatency struct {
	options map[string]overviewLatencyLabel
	dark    bool
}

type overviewLatencyLabel struct {
	text       string
	start, end int // UTF-8 byte offsets of the delay within the native label.
	delay      int
	spacing    [2]scene.TextInlineObject2D
}

// OverviewLatencySystem aligns and colors the native select's readings after UI reconciliation.
// Onix flattens each option into a single text run before drawing it.
func OverviewLatencySystem() ecs.SystemConfig {
	return ecs.SystemConfig{
		Name:   "style_overview_latency",
		Before: []string{"extract_render_2d"},
		System: func(context *ecs.SystemContext) error {
			world := context.World
			for _, row := range world.Query2[htmlui.ControlText, scene.Text2D]().All {
				control := world.GetRef[htmlui.Control](row.A.Ref().Control)
				if control != nil && control.ID == "overview-node" {
					styleOverviewLatency(world, control, control.Selected, nil, row.B)
				}
			}
			for _, row := range world.Query2[ui.Relation[ui.Control], scene.Text2D](ecs.With[ui.Part[ui.ItemPart]]()).All {
				owner := row.A.Ref().Owner
				item := world.GetRef[ui.SelectorItem](owner)
				if item == nil {
					continue
				}
				control := world.GetRef[htmlui.Control](item.Owner)
				if control != nil && control.ID == "overview-node" && control.Open {
					styleOverviewLatency(world, control, item.Index, world.GetRef[scene.InputState2D](owner), row.B)
				}
			}
			return nil
		},
	}
}

func styleOverviewLatency(world *ecs.World, control *htmlui.Control, index int, pointer *scene.InputState2D, text ecs.ComponentAccess[scene.Text2D]) {
	value := text.Ref()
	if model, ok := world.Get[*overviewLatency](control.Owner); ok && index >= 0 && index < len(control.Options) {
		if reading, ok := model.options[control.Options[index].Value]; ok && reading.text == value.Value {
			lightText := model.dark
			if pointer != nil {
				// Selected and pressed rows use the deep blue native highlight.
				// The brighter hover background uses the darker foregrounds.
				lightText = pointer.Pressed || index == control.Selected || (lightText && !pointer.Hovered)
			}
			span := scene.TextSpan2D{Start: reading.start, End: reading.end, Color: overviewDelayColor(reading.delay, lightText)}
			if len(value.Spans) != 1 || value.Spans[0] != span {
				text.Mut().Spans = []scene.TextSpan2D{span}
			}
			if !slices.Equal(value.InlineObjects, reading.spacing[:]) {
				text.Mut().InlineObjects = reading.spacing[:]
			}
			return
		}
	}
	if len(value.Spans) > 0 {
		text.Mut().Spans = nil
	}
	if len(value.InlineObjects) > 0 {
		text.Mut().InlineObjects = nil
	}
}

func overviewDelayColor(delay int, lightText bool) graphics.ColorRGBA {
	var dark, light graphics.ColorRGBA
	switch {
	case delay < 0 || delay >= slowDelayLimit:
		dark, light = graphics.ColorFromRGB(79, 10, 13), graphics.ColorFromRGB(255, 226, 224)
	case delay == 0:
		dark, light = graphics.ColorFromRGB(32, 40, 51), graphics.ColorFromRGB(226, 234, 242)
	case delay < fastDelayLimit:
		dark, light = graphics.ColorFromRGB(0, 43, 30), graphics.ColorFromRGB(182, 252, 221)
	default:
		dark, light = graphics.ColorFromRGB(6, 39, 84), graphics.ColorFromRGB(210, 235, 255)
	}
	if lightText {
		return light
	}
	return dark
}
