// Package emoji shapes display text for Onix, whose text layout measures one
// rune at a time. Editing, clipboard and application values stay in Unicode.
package emoji

import (
	"iter"
	"strings"
	"sync"

	"github.com/clipperhouse/uax29/v2/graphemes"
	"github.com/onix-engine/onix"
	"github.com/onix-engine/onix/scene"
	"github.com/onix-engine/onix/text"
)

// Each display rune encodes the glyph ID in the installed emoji face. The
// mapping is immutable, so glyphs already in the atlas never change meaning.
const glyphBase = 0xf0000

type glyphMap uint16

func (count glyphMap) GlyphIndex(r rune) uint16 {
	if id := r - glyphBase; id > 0 && id < rune(count) {
		return uint16(id)
	}
	return 0
}

type shapeFunc func(string) uint16

type shaper struct {
	shape shapeFunc
	mu    sync.Mutex
	cache map[string]uint16
}

func (s *shaper) glyph(cluster string) rune {
	s.mu.Lock()
	defer s.mu.Unlock()
	id, ok := s.cache[cluster]
	if !ok {
		id = s.shape(cluster)
		if len(s.cache) >= 4096 {
			clear(s.cache)
		}
		s.cache[strings.Clone(cluster)] = id
	}
	if id == 0 {
		return 0
	}
	return glyphBase + rune(id)
}

type emojiMatch struct {
	start, end int
	glyph      rune
}

// These BMP symbols default to emoji presentation. Other text symbols
// (for example ↕ or ©) need an explicit emoji selector.
const emojiSymbols = "⌚⌛⏩⏪⏫⏬⏰⏳◽◾☔☕♈♉♊♋♌♍♎♏♐♑♒♓♿⚓⚡⚪⚫⚽⚾⛄⛅⛎⛔⛪⛲⛳⛵⛺⛽✅✊✋✨❌❎❓❔❕❗➕➖➗➰➿⬛⬜⭐⭕"

func emojiCandidate(r rune) bool {
	return r >= 0x1f000 && r <= 0x1faff || r >= '⌚' && r <= '⭕' && strings.ContainsRune(emojiSymbols, r) ||
		r == '\ufe0f' || r == '\u20e3'
}

func candidates(value string) iter.Seq2[int, int] {
	return func(yield func(int, int) bool) {
		if strings.IndexFunc(value, emojiCandidate) < 0 {
			return
		}
		clusters := graphemes.FromString(value)
		for clusters.Next() {
			cluster := clusters.Value()
			// Limit work on untrusted input with arbitrarily long combining runs.
			if len(cluster) > 128 || len(cluster) < 3 || strings.ContainsRune(cluster, '\ufe0e') {
				continue
			}
			if strings.IndexFunc(cluster, emojiCandidate) < 0 {
				continue
			}
			if !yield(clusters.Start(), clusters.End()) {
				return
			}
		}
	}
}

func (s *shaper) matches(value string) iter.Seq[emojiMatch] {
	return func(yield func(emojiMatch) bool) {
		if s == nil {
			return
		}
		for start, end := range candidates(value) {
			if glyph := s.glyph(value[start:end]); glyph != 0 && !yield(emojiMatch{start, end, glyph}) {
				return
			}
		}
	}
}

// Prepare a label before Onix measures, wraps or truncates it.
func (s *shaper) display(value string) string {
	var result strings.Builder
	last := 0
	for match := range s.matches(value) {
		result.WriteString(value[last:match.start])
		result.WriteRune(match.glyph)
		last = match.end
	}
	if last == 0 {
		return value
	}
	result.WriteString(value[last:])
	return result.String()
}

// All UI windows share one display map while they are open.
var system = sync.OnceValue(loadShaper)

func loadShaper() *shaper {
	ui := text.DefaultFont()
	if ui == nil {
		return nil
	}
	face, shape := platformFont()
	if face == nil {
		return nil
	}
	face.Cmap = glyphMap(face.Maxp.NumGlyphs)
	ui.UseFallback(face)
	return &shaper{cache: make(map[string]uint16), shape: func(cluster string) uint16 {
		if id := shape(cluster); id < face.Maxp.NumGlyphs {
			return id
		}
		return 0
	}}
}

// Release detaches the mapped emoji font and shaping tables. Call on the
// UI thread only after the last window and its text layouts are gone.
func Release() {
	if system() != nil {
		text.DefaultFont().UseFallback(nil)
		system = sync.OnceValue(loadShaper)
	}
}

func Display(value string) string { return system().display(value) }

func Install(app *onix.App) error {
	if system() == nil {
		return nil
	}
	scene.RegisterSpriteLayersRenderer2D(app.World)
	return app.AddSystem(onix.StageFrameEnd, fieldSystem())
}
