package app

import (
	"image"
	"image/color"
	"image/draw"
	"math"
	"time"

	"gclash/core"

	"github.com/onix-engine/onix/graphics"
	htmlui "github.com/onix-engine/onix/ui/html"
)

const (
	ratePlotSource = "gclash:overview-rates"
	plotWidth      = 560
	plotHeight     = 78
)

var (
	uploadInk       = image.NewUniform(color.NRGBA{0x38, 0x6b, 0xc1, 255})
	downloadInk     = image.NewUniform(color.NRGBA{0x08, 0x7c, 0x6d, 255})
	darkUploadInk   = image.NewUniform(color.NRGBA{0x9c, 0xbe, 0xff, 255})
	darkDownloadInk = image.NewUniform(color.NRGBA{0x63, 0xe1, 0xc4, 255})
)

// ratePlot supplies one reusable texture alongside the normal project images.
type ratePlot struct {
	assets   htmlui.ImageProvider
	texture  *graphics.Texture
	pixels   *image.NRGBA
	mask     *image.Alpha
	up, down []ratePoint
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
func (p *ratePlot) stroke(points []ratePoint, ink *image.Uniform) {
	clear(p.mask.Pix)
	slope := func(i int) float64 {
		a, b := points[i], points[i+1]
		return (b.y - a.y) / (b.x - a.x)
	}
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
		dx := b.x - a.x
		// Sample the cubic more finely across gaps in the history.
		steps := max(8, int(math.Ceil(b.x-max(0, a.x))))
		prev := a
		for j := 1; j <= steps; j++ {
			t := float64(j) / float64(steps)
			y := a.y + (b.y-a.y)*t*t*(3-2*t) + dx*t*(1-t)*((1-t)*left-t*right)
			point := ratePoint{a.x + t*dx, y}
			strokeSegment(p.mask, prev, point)
			prev = point
		}
		left = right
	}
	draw.DrawMask(p.pixels, p.pixels.Bounds(), ink, image.Point{}, p.mask, image.Point{}, draw.Over)
}

// Coverage depends on distance to the closest point of the 1.7px stroke.
// Taking the maximum keeps round joins from darkening at segment boundaries.
func strokeSegment(mask *image.Alpha, a, b ratePoint) {
	const edge = 1.7/2 + 0.5
	dx, dy := b.x-a.x, b.y-a.y
	length2 := dx*dx + dy*dy
	if length2 == 0 {
		return
	}
	x0, x1 := max(0, int(a.x-edge)), min(mask.Rect.Dx(), int(b.x+edge)+1)
	y0, y1 := max(0, int(min(a.y, b.y)-edge)), min(mask.Rect.Dy(), int(max(a.y, b.y)+edge)+1)
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			px, py := float64(x)+.5-a.x, float64(y)+.5-a.y
			t := max(0, min(1, (px*dx+py*dy)/length2))
			px, py = px-t*dx, py-t*dy
			coverage := min(1, edge-math.Sqrt(px*px+py*py))
			if coverage > 0 {
				i := y*mask.Stride + x
				mask.Pix[i] = max(mask.Pix[i], uint8(255*coverage+0.5))
			}
		}
	}
}

func (p *ratePlot) update(samples []core.HistorySample, now time.Time, dark bool) bool {
	const width, height = plotWidth, plotHeight
	start := now.Add(-core.HistorySpan)
	// Keep one predecessor for the stroke crossing the left edge.
	for len(samples) > 1 && samples[1].At.Before(start) {
		samples = samples[1:]
	}
	if len(samples) < 2 {
		return false
	}
	peak := float64(ratePeak(samples))
	up, down := p.up[:0], p.down[:0]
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
	p.up, p.down = up, down
	upColor, downColor := uploadInk, downloadInk
	if dark {
		upColor, downColor = darkUploadInk, darkDownloadInk
	}
	if p.pixels == nil {
		p.pixels = image.NewNRGBA(image.Rect(0, 0, width, height))
		p.mask = image.NewAlpha(p.pixels.Bounds())
	} else {
		clear(p.pixels.Pix)
	}
	p.stroke(up, upColor)
	p.stroke(down, downColor)
	if p.texture == nil {
		// Onix borrows the raw bytes in straight-alpha mode. All edits and
		// uploads happen on the UI thread.
		p.texture = graphics.TextureFromSharedImage((*image.RGBA)(p.pixels), graphics.TextureOptions{Usage: graphics.ResourceUsageDefault})
		return p.texture != nil
	}
	return p.texture.UpdateRegions([]graphics.TextureRegionUpdate{{Width: width, Height: height, Pixels: p.pixels.Pix}}) == nil
}

func (m *Mod) renderRateLines(status core.Status) {
	if m.currentView != "overview" {
		return
	}
	if scale, ok := m.document.FindByID("rate-chart-max"); ok {
		scale.SetText(formatRate(ratePeak(status.History)) + "/s")
	}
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
