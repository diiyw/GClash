package emoji

import (
	"slices"
	"testing"
)

func TestClusterLayout(t *testing.T) {
	calls := 0
	s := &shaper{cache: make(map[string]uint16), shape: func(cluster string) uint16 {
		calls++
		return map[string]uint16{"🇦🇱": 1, "🇭🇰": 2, "👩🏽‍💻": 3, "❤️": 4, "1️⃣": 5, "✅": 6}[cluster]
	}}
	const label = "🇦🇱🇭🇰 剩余流量：98.64 GB 👩🏽‍💻❤️1️⃣ 🇦🇱"
	want := "\U000f0001\U000f0002 剩余流量：98.64 GB \U000f0003\U000f0004\U000f0005 \U000f0001"
	if got := s.display(label); got != want {
		t.Fatalf("display text = %q, want %q", got, want)
	}
	var original []string
	for match := range s.matches(label) {
		original = append(original, label[match.start:match.end])
	}
	if !slices.Equal(original, []string{"🇦🇱", "🇭🇰", "👩🏽‍💻", "❤️", "1️⃣", "🇦🇱"}) || calls != 5 {
		t.Fatalf("original ranges = %q, shaping calls = %d", original, calls)
	}
	if got := s.display("✅✈︎"); got != "\U000f0006✈︎" {
		t.Fatalf("emoji and text presentation = %q", got)
	}
	const plain = "AL 🇦 单独字母、未支持的 🚀、文本样式 ✈︎ ↕ ©"
	if s.display(plain) != plain || (*shaper)(nil).display(label) != label {
		t.Fatal("unsupported clusters or ordinary text changed")
	}
	cmap := glyphMap(6)
	if cmap.GlyphIndex(glyphBase+5) != 5 || cmap.GlyphIndex(glyphBase+6) != 0 || cmap.GlyphIndex('A') != 0 {
		t.Fatal("unexpected glyph mapping")
	}
}
