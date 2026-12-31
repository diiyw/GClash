package emoji

import (
	"bytes"
	"testing"
)

func TestMenuFlagsWithoutSystemFont(t *testing.T) {
	var previous MenuIcons
	m := previous.Next(16)
	m.loaded = true // Simulate a system without an emoji font.
	const label = "🇭🇰 香港 & 🇯🇵日本 🇿🇿 🚀   | 42ms"
	text, icons := m.Label(label)
	if text != "香港 & 日本 🇿🇿 🚀   | 42ms" || icons[0] == nil || icons[1] == nil || icons[2] != nil {
		t.Fatalf("unexpected flag fallback: %q, %v", text, icons)
	}
	if bytes.Equal(icons[0].Pix, icons[1].Pix) {
		t.Fatal("different regions have the same flag")
	}
	m.Close()
	next := m.Next(16)
	defer next.Close()
	if _, got := next.Label(label); got != icons || next.flags != nil || next.loaded {
		t.Fatal("refresh did not reuse the cached icons")
	}
	large := m.Next(32)
	defer large.Close()
	if _, got := large.Label("🇭🇰"); got[0] == nil || got[0].Rect.Dx() != 32 {
		t.Fatal("DPI change did not resize the flag")
	}
}

func TestMenuEmojiClusters(t *testing.T) {
	requireEmoji(t)
	var previous MenuIcons
	m := previous.Next(16)
	defer m.Close()
	text, icons := m.Label("👩🏽‍💻🚀❤️1️⃣✅ ✈︎")
	if text != "✅ ✈︎" {
		t.Fatalf("partial cluster or dropped overflow: %q", text)
	}
	for i, icon := range icons {
		if icon == nil || icon.Rect.Dx() != 16 || icon.Rect.Dy() != 16 {
			t.Fatalf("missing or mis-sized icon %d", i)
		}
	}
	const plain = "  A & B   | 28ms"
	if got, icons := m.Label(plain); got != plain || icons[0] != nil {
		t.Fatal("plain menu label changed")
	}
}
