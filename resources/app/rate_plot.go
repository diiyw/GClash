package app

import (
	"fmt"
	"math"
	"strings"
	"time"

	"gclash/core"

	"github.com/onix-engine/onix/graphics"
	"github.com/onix-engine/onix/images/svg"
	htmlui "github.com/onix-engine/onix/ui/html"
)

const ratePlotSource = "gclash:sidebar-rates"

// ratePlot supplies one reusable texture alongside the normal project images.
type ratePlot struct {
	assets  htmlui.ImageProvider
	texture *graphics.Texture
}

func (p *ratePlot) ResolveHTMLImage(source string, width, height float32) (*graphics.Texture, bool) {
	if source == ratePlotSource {
		return p.texture, p.texture != nil
	}
	if p.assets == nil {
		return nil, false
	}
	return p.assets.ResolveHTMLImage(source, width, height)
}

type ratePoint struct{ x, y float64 }

// A monotone cubic Hermite spline passes through the samples. At a reversal
// the tangent is horizontal so a sharp peak never gains an invented overshoot.
func ratePath(points []ratePoint) string {
	slope := func(i int) float64 {
		a, b := points[i], points[i+1]
		return (b.y - a.y) / (b.x - a.x)
	}
	var path strings.Builder
	fmt.Fprintf(&path, "M%.3f %.3f", points[0].x, points[0].y)
	left := slope(0)
	for i := 1; i < len(points); i++ {
		a, b := points[i-1], points[i]
		right := slope(i - 1)
		if i+1 < len(points) {
			next := slope(i)
			if right*next <= 0 {
				right = 0
			} else {
				right = math.Copysign(min(math.Abs(right), math.Abs(next)), right)
			}
		}
		dx := (b.x - a.x) / 3
		fmt.Fprintf(&path, " C%.3f %.3f %.3f %.3f %.3f %.3f", a.x+dx, a.y+left*dx, b.x-dx, b.y-right*dx, b.x, b.y)
		left = right
	}
	return path.String()
}

func (p *ratePlot) update(samples []core.HistorySample, now time.Time, dark bool) bool {
	const width, height = 160, 54
	start := now.Add(-core.HistorySpan)
	// Keep one predecessor for the stroke crossing the left edge.
	for len(samples) > 1 && samples[1].At.Before(start) {
		samples = samples[1:]
	}
	if len(samples) < 2 {
		return false
	}
	peak := float64(ratePeak(samples))
	up := make([]ratePoint, 0, len(samples))
	down := make([]ratePoint, 0, len(samples))
	for _, sample := range samples {
		x := sample.At.Sub(start).Seconds() / core.HistorySpan.Seconds() * width
		if sample.At.IsZero() || sample.At.After(now) || (len(up) > 0 && x <= up[len(up)-1].x) {
			continue
		}
		up = append(up, ratePoint{x, height - 2 - float64(sample.Up)/peak*(height-4)})
		down = append(down, ratePoint{x, height - 2 - float64(sample.Down)/peak*(height-4)})
	}
	if len(up) < 2 || up[len(up)-1].x < 0 {
		return false
	}
	upColor, downColor := "#386bc1", "#087c6d"
	if dark {
		upColor, downColor = "#9cbeff", "#63e1c4"
	}
	source := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d"><g fill="none" stroke-width="1.7" stroke-linejoin="round" stroke-linecap="round"><path stroke="%s" d="%s"/><path stroke="%s" d="%s"/></g></svg>`,
		width, height, upColor, ratePath(up), downColor, ratePath(down))
	pixels, err := svg.RenderString(source, svg.Options{Width: width, Height: height})
	if err != nil {
		return false
	}
	if p.texture == nil {
		p.texture = graphics.TextureFromOwnedNRGBA(pixels, graphics.TextureOptions{Usage: graphics.ResourceUsageDefault})
	} else {
		p.texture.UpdateRegions([]graphics.TextureRegionUpdate{{Width: width, Height: height, Pixels: pixels.Pix}})
	}
	return true
}

func (m *Mod) renderRateLines(status core.Status) {
	visible := m.ratePlot.update(status.History, time.Now(), m.settings.UIState["theme"] == "dark")
	if curve, ok := m.document.FindByID("rate-curve"); ok {
		curve.SetHidden(!visible)
		if visible {
			curve.SetAttribute("src", ratePlotSource)
		}
	}
	if empty, ok := m.document.FindByID("rate-empty"); ok {
		empty.SetHidden(visible)
	}
}
