package app

import (
	"testing"
	"time"

	"gclash/core"
)

func TestRatePlotReusesTextureAndClearsPreviousStroke(t *testing.T) {
	var p ratePlot
	now := time.Now()
	samples := []core.HistorySample{
		{At: now.Add(-core.HistorySpan)},
		{At: now.Add(-core.HistorySpan / 2), Up: core.RateFloor},
		{At: now},
	}
	if p.update(samples[:1], now, false) || p.texture != nil {
		t.Fatal("waiting for data should not allocate a texture")
	}
	if !p.update(samples, now, false) {
		t.Fatal("missing plot")
	}
	texture, pixels := p.texture, p.pixels
	defer texture.Dispose()
	if peak := pixels.NRGBAAt(plotWidth/2, 2); peak.A == 0 || peak.B <= peak.G {
		t.Fatalf("missing blue upload peak: %v", peak)
	}
	samples[1].Up = 0
	if !p.update(samples, now, true) || texture != p.texture || pixels != p.pixels {
		t.Fatal("plot buffers were replaced on a theme change")
	}
	if pixels.NRGBAAt(plotWidth/2, 2).A != 0 {
		t.Fatal("previous upload peak was not cleared")
	}
	if base := pixels.NRGBAAt(plotWidth/2, plotHeight-2); base.A == 0 || base.G <= base.B || base.G < 180 {
		t.Fatalf("missing dark theme download baseline: %v", base)
	}
}

func BenchmarkRatePlot(b *testing.B) {
	now := time.Now()
	samples := make([]core.HistorySample, 61)
	for i := range samples {
		samples[i] = core.HistorySample{
			At: now.Add(time.Duration(i-60) * time.Second),
			Up: int64(i * i * 123), Down: int64((i*29)%100) * 10240,
		}
	}
	var p ratePlot
	p.update(samples, now, false)
	defer p.texture.Dispose()
	b.ReportAllocs()
	for b.Loop() {
		if !p.update(samples, now, false) {
			b.Fatal("missing plot")
		}
	}
}
