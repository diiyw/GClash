package overview

import (
	"slices"

	"github.com/onix-engine/onix/ecs"
	"github.com/onix-engine/onix/graphics"
	"github.com/onix-engine/onix/scene"
	"github.com/onix-engine/onix/ui"
	htmlui "github.com/onix-engine/onix/ui/html"
)

type Latency struct {
	Options map[string]LatencyLabel
	Dark    bool
}

type LatencyLabel struct {
	Text       string
	Start, End int // UTF-8 byte offsets of the delay within the native label.
	Delay      int
	Spacing    [2]scene.TextInlineObject2D
}

const (
	FastDelayLimit = 200
	SlowDelayLimit = 500
)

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
	if model, ok := world.Get[*Latency](control.Owner); ok && index >= 0 && index < len(control.Options) {
		if reading, ok := model.Options[control.Options[index].Value]; ok && reading.Text == value.Value {
			lightText := model.Dark
			if pointer != nil {
				// Selected and pressed rows use the deep blue native highlight.
				// The brighter hover background uses the darker foregrounds.
				lightText = pointer.Pressed || index == control.Selected || (lightText && !pointer.Hovered)
			}
			span := scene.TextSpan2D{Start: reading.Start, End: reading.End, Color: overviewDelayColor(reading.Delay, lightText)}
			if len(value.Spans) != 1 || value.Spans[0] != span {
				text.Mut().Spans = []scene.TextSpan2D{span}
			}
			if !slices.Equal(value.InlineObjects, reading.Spacing[:]) {
				text.Mut().InlineObjects = reading.Spacing[:]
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
	case delay < 0 || delay >= SlowDelayLimit:
		dark, light = graphics.ColorFromRGB(79, 10, 13), graphics.ColorFromRGB(255, 226, 224)
	case delay == 0:
		dark, light = graphics.ColorFromRGB(32, 40, 51), graphics.ColorFromRGB(226, 234, 242)
	case delay < FastDelayLimit:
		dark, light = graphics.ColorFromRGB(0, 43, 30), graphics.ColorFromRGB(182, 252, 221)
	default:
		dark, light = graphics.ColorFromRGB(6, 39, 84), graphics.ColorFromRGB(210, 235, 255)
	}
	if lightText {
		return light
	}
	return dark
}
