package app

import (
	_ "embed"
	"strings"
	"sync"
)

//go:embed fonts/emoji.tsv
var emojiSequences string

// displayEmoji uses the bundled font's single glyph aliases for display.
// Keep the original names in the store and in control values for the core.
var emojiReplacer = sync.OnceValue(func() *strings.Replacer {
	pairs := strings.Fields(emojiSequences)
	return strings.NewReplacer(pairs...)
})

func displayEmoji(value string) string {
	return emojiReplacer().Replace(value)
}
