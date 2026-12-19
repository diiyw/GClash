//go:build !darwin || !cgo

package emoji

import (
	"bytes"
	"runtime"
	"slices"
	"strings"

	otfont "github.com/go-text/typesetting/font"
	"github.com/go-text/typesetting/font/opentype"
	"github.com/go-text/typesetting/harfbuzz"
	"github.com/onix-engine/onix/font"
)

// Onix can attach one explicit fallback face. Prefer the platform family,
// then another installed emoji font if it can also render country flags.
func platformFont() (*font.Face, shapeFunc) {
	installed, _ := font.SystemFonts()
	preferred := "Noto Color Emoji"
	switch runtime.GOOS {
	case "windows":
		preferred = "Segoe UI Emoji"
	case "darwin":
		preferred = "Apple Color Emoji"
	}
	var candidates []font.SystemFont
	for _, source := range installed {
		if strings.Contains(strings.ToLower(source.Family), "emoji") {
			candidates = append(candidates, source)
		}
	}
	slices.SortStableFunc(candidates, func(a, b font.SystemFont) int {
		if a.Family == preferred && b.Family != preferred {
			return -1
		}
		if b.Family == preferred && a.Family != preferred {
			return 1
		}
		return 0
	})
	var fallback *font.Face
	var shapeFallback shapeFunc
	for _, source := range candidates {
		face, err := source.Load()
		if err != nil {
			continue
		}
		shape := openTypeShaper(face, source.Index)
		if shape == nil || !colorGlyph(face, shape("🚀")) {
			face.Close()
			continue
		}
		if colorGlyph(face, shape("🇦🇱")) {
			if fallback != nil {
				fallback.Close()
			}
			return face, shape
		}
		if fallback == nil {
			fallback, shapeFallback = face, shape
		} else {
			face.Close()
		}
	}
	return fallback, shapeFallback
}

func colorGlyph(face *font.Face, id uint16) bool {
	if id == 0 {
		return false
	}
	bitmap, err := face.RasterizeGlyph(id, 12)
	return err == nil && bitmap != nil && bitmap.Color != nil
}

// Shape with the very same file and collection index that Onix rasterizes.
// The caller serializes use of the reusable HarfBuzz buffer via shaper.mu.
func openTypeShaper(face *font.Face, index int) shapeFunc {
	loaders, err := opentype.NewLoaders(bytes.NewReader(face.Data))
	if err != nil || index < 0 || index >= len(loaders) {
		return nil
	}
	// Onix already maps the original color bitmaps and outlines. HarfBuzz
	// only needs the glyph mapping and layout tables to identify a cluster.
	// Keep the original glyph IDs, including for faces in a collection.
	source := loaders[index]
	var tables []opentype.Table
	for _, tag := range source.Tables() {
		switch tag.String() {
		case "head", "maxp", "cmap", "OS/2", "hhea", "hmtx",
			"GDEF", "GSUB", "GPOS", "fvar", "avar", "morx", "feat":
			data, err := source.RawTable(tag)
			if err != nil {
				return nil
			}
			tables = append(tables, opentype.Table{Tag: tag, Content: data})
		}
	}
	f, err := otfont.ParseTTF(bytes.NewReader(opentype.WriteTTF(tables)))
	if err != nil {
		return nil
	}
	hb := harfbuzz.NewFont(f)
	buf := harfbuzz.NewBuffer()
	return func(cluster string) uint16 {
		buf.Clear()
		buf.Flags = harfbuzz.RemoveDefaultIgnorables
		buf.AddRunes([]rune(cluster), 0, -1)
		buf.GuessSegmentProperties()
		buf.Shape(hb, nil)
		if len(buf.Info) != 1 || buf.Info[0].Glyph >= otfont.GID(face.Maxp.NumGlyphs) {
			return 0
		}
		return uint16(buf.Info[0].Glyph)
	}
}
