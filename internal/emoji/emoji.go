package emoji

import (
	_ "embed"
	"iter"
	"strings"
	"sync"
	"unicode/utf8"
)

//go:embed emoji.tsv
var emojiSequences string

// A node can end one emoji and start a longer sequence, e.g. 👩 and 👩‍💻.
type emojiPrefix struct {
	next  map[rune]*emojiPrefix
	glyph rune
}

var emojiIndex = sync.OnceValue(func() *emojiPrefix {
	root := new(emojiPrefix)
	for line := range strings.Lines(emojiSequences) {
		sequence, alias, _ := strings.Cut(line, "\t")
		node := root
		for _, r := range sequence {
			if node.next == nil {
				node.next = make(map[rune]*emojiPrefix)
			}
			if node.next[r] == nil {
				node.next[r] = new(emojiPrefix)
			}
			node = node.next[r]
		}
		node.glyph, _ = utf8.DecodeRuneInString(alias)
	}
	// A single character with a qualified VS16 spelling defaults to text (e.g. ↕ or ©).
	// Keep its presentation selector and longer sequences in the index.
	for _, prefix := range root.next {
		if variation := prefix.next['\uFE0F']; variation != nil && variation.glyph == prefix.glyph {
			prefix.glyph = 0
		}
	}
	return root
})

type emojiMatch struct {
	start, end int // UTF-8 byte range in the original value.
	glyph      rune
}

func matchEmoji(value string) iter.Seq[emojiMatch] {
	return func(yield func(emojiMatch) bool) {
		root := emojiIndex()
		for start := 0; start < len(value); {
			r, size := utf8.DecodeRuneInString(value[start:])
			next := start + size
			match := emojiMatch{start: start}
			for node, end := root.next[r], next; node != nil; {
				if node.glyph != 0 && !strings.HasPrefix(value[end:], "\uFE0E") {
					match.end, match.glyph = end, node.glyph
				}
				if len(node.next) == 0 || end == len(value) {
					break
				}
				r, size = utf8.DecodeRuneInString(value[end:])
				node, end = node.next[r], end+size
			}
			if match.glyph != 0 {
				if !yield(match) {
					return
				}
				next = match.end
			}
			start = next
		}
	}
}

// Display replaces complete emoji sequences with their bundled color glyphs.
func Display(value string) string {
	var result strings.Builder
	last := 0
	for match := range matchEmoji(value) {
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
