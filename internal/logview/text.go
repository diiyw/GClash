// Package logview styles the native log control without replacing its selection or scrolling.
package logview

import (
	"slices"
	"strings"

	"gclash/core"

	"github.com/onix-engine/onix/ecs"
	"github.com/onix-engine/onix/font"
	"github.com/onix-engine/onix/graphics"
	"github.com/onix-engine/onix/scene"
	"github.com/onix-engine/onix/text"
	htmlui "github.com/onix-engine/onix/ui/html"
)

// Keep the native, selectable textarea. Its labels are reconciled by Onix,
// so attach the font to the control and paint level spans after UI sync.
type Text struct {
	font   *text.Font
	loaded bool
	spans  []scene.TextSpan2D
}

func (t *Text) Dispose() error { return t.font.Dispose() }

func System() ecs.SystemConfig {
	return ecs.SystemConfig{
		Name: "gclash_log_text", After: []string{"sync_ui"}, Before: []string{"sync_ui_after_layout"},
		System: func(c *ecs.SystemContext) error {
			for _, row := range c.World.Query2[htmlui.ControlText, scene.Text2D](c.Changed[scene.Text2D]()).All {
				id := row.A.Ref().Control
				control := c.World.GetRef[htmlui.Control](id)
				if control == nil || control.ID != "log-list" {
					continue
				}
				style, ok := c.World.Get[*Text](control.Owner)
				if !ok {
					continue
				}
				if !style.loaded {
					style.font = loadLogFont()
					style.loaded = true
				}
				label := row.B.Ref()
				if style.font != nil && label.Font != style.font {
					c.Commands.Insert(id, htmlui.ControlTextFont{Font: style.font})
					row.B.Mut().Font = style.font
				}
				if !slices.Equal(label.Spans, style.spans) {
					row.B.Mut().Spans = style.spans
				}
			}
			return nil
		},
	}
}

func loadLogFont() *text.Font {
	faces, _ := font.SystemFonts()
	for _, f := range faces {
		if !f.Monospace || f.Italic || f.Weight != 400 {
			continue
		}
		if face, err := f.Load(); err == nil {
			// Keep the UI's CJK and emoji fallback for mixed-language lines.
			if fallback := text.DefaultFont(); fallback != nil {
				face.UseFallback(fallback.Face)
			}
			return text.NewFont(face)
		}
	}
	return nil
}

func logLevelColor(level string) graphics.ColorRGBA {
	switch strings.ToLower(level) {
	case "error", "fatal", "panic":
		return graphics.ColorFromRGB(255, 153, 145)
	case "warn", "warning":
		return graphics.ColorFromRGB(255, 206, 125)
	case "info":
		return graphics.ColorFromRGB(102, 222, 191)
	default:
		return graphics.ColorFromRGB(157, 193, 251)
	}
}

// Format returns the displayed tail and records the corresponding level colors.
func (t *Text) Format(entries []core.LogEntry) string {
	// Only the tail fits on screen; older lines stay in the store.
	const visible = 400
	start := 0
	if len(entries) > visible {
		start = len(entries) - visible
	}
	var builder strings.Builder
	size := 0
	for _, entry := range entries[start:] {
		size += len(entry.Message) + 20 // timestamp, level, separators and newline
	}
	builder.Grow(size)
	spans := make([]scene.TextSpan2D, 0, len(entries)-start)
	for index, entry := range entries[start:] {
		if index > 0 {
			builder.WriteByte('\n')
		}
		line := entry.Line()
		if entry.Level != "" {
			// Line starts with "15:04:05 LEVEL" or "[level]" without a timestamp.
			offset := len("15:04:05 ")
			if entry.Time.IsZero() {
				offset = 1
			}
			from := builder.Len() + offset
			spans = append(spans, scene.TextSpan2D{Start: from, End: from + len(entry.Level), Color: logLevelColor(entry.Level)})
		}
		builder.WriteString(line)
	}
	t.spans = spans
	return builder.String()
}
