package app

import (
	"testing"
	"unicode/utf8"

	"github.com/onix-engine/onix/font"
)

func TestDisplayEmojiUsesSingleColorGlyph(t *testing.T) {
	face, err := font.Load("fonts/emoji.ttf")
	if err != nil {
		t.Fatal(err)
	}
	defer face.Close()
	for _, sequence := range []string{"🇸🇬", "🇭🇰", "🇹🇼", "🇯🇵", "👩‍💻", "🚀", "1️⃣", "❤️"} {
		display := displayEmoji(sequence)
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
	if got := displayEmoji("Singapore 03"); got != "Singapore 03" {
		t.Errorf("plain text changed to %q", got)
	}
}
