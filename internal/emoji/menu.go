package emoji

import (
	"bytes"
	_ "embed"
	"image"
	"image/png"
	"strings"
	"unicode/utf8"

	"github.com/onix-engine/onix/font"
	"golang.org/x/image/draw"
)

// Windows menu text cannot use the window's private glyph mapping. Render
// separately so opening the tray never installs or retains a UI font.
type MenuIcons struct {
	size            int
	cache, previous map[string]*image.RGBA
	loaded          bool
	face            *font.Face
	shape           shapeFunc
	flags           *image.NRGBA
}

// Next reuses glyphs still in use at the same DPI.
func (m *MenuIcons) Next(size int) MenuIcons {
	next := MenuIcons{size: size, cache: make(map[string]*image.RGBA)}
	if m.size == size {
		next.previous = m.cache
	}
	return next
}

func (m *MenuIcons) Close() {
	if m.face != nil {
		m.face.Close()
	}
	*m = MenuIcons{size: m.size, cache: m.cache}
}

// Label moves up to four complete clusters into the native icon column.
// Leave unsupported clusters and any excess in the original Unicode text.
func (m *MenuIcons) Label(label string) (string, [4]*image.RGBA) {
	var icons [4]*image.RGBA
	var text strings.Builder
	last, count := 0, 0
	for start, end := range candidates(label) {
		cluster := label[start:end]
		icon, ok := m.cache[cluster]
		if !ok {
			if len(m.cache) >= 512 {
				continue
			}
			if icon, ok = m.previous[cluster]; !ok {
				icon = m.icon(cluster)
			}
			m.cache[strings.Clone(cluster)] = icon
		}
		if icon == nil {
			continue
		}
		text.WriteString(label[last:start])
		icons[count] = icon
		last = end
		count++
		if count == len(icons) {
			break
		}
	}
	if last == 0 {
		return label, icons
	}
	text.WriteString(label[last:])
	return strings.TrimSpace(text.String()), icons
}

//go:embed flags.png
var flagsPNG []byte

// Noto Color Emoji flag glyphs in a 26x26 grid, indexed by regional
// indicators. Segoe UI Emoji can lack flag ligatures. Empty cells are
// unassigned pairs and must not consume the source text.
func (m *MenuIcons) flag(cluster string) image.Image {
	if len(cluster) != 8 {
		return nil
	}
	a, n := utf8.DecodeRuneInString(cluster)
	b, _ := utf8.DecodeRuneInString(cluster[n:])
	if a < '🇦' || a > '🇿' || b < '🇦' || b > '🇿' {
		return nil
	}
	if m.flags == nil {
		sheet, _ := png.Decode(bytes.NewReader(flagsPNG))
		m.flags, _ = sheet.(*image.NRGBA)
		if m.flags == nil {
			return nil
		}
	}
	cell := m.flags.Bounds().Dx() / 26
	x, y := int(b-'🇦')*cell, int(a-'🇦')*cell
	_, _, _, alpha := m.flags.At(x+cell/2, y+cell/2).RGBA()
	if alpha == 0 {
		return nil
	}
	return m.flags.SubImage(image.Rect(x, y, x+cell, y+cell))
}

func (m *MenuIcons) icon(cluster string) *image.RGBA {
	src := m.flag(cluster)
	if src == nil {
		if !m.loaded {
			m.face, m.shape = platformFont()
			m.loaded = true
		}
		if m.face == nil {
			return nil
		}
		id := m.shape(cluster)
		if id == 0 {
			return nil
		}
		bitmap, err := m.face.RasterizeGlyph(id, float64(m.size))
		if err != nil || bitmap == nil || bitmap.Color == nil {
			return nil
		}
		src = bitmap.Color
	}
	w, h := src.Bounds().Dx(), src.Bounds().Dy()
	if w == 0 || h == 0 {
		return nil
	}
	scale := max(w, h)
	x, y := (m.size-w*m.size/scale)/2, (m.size-h*m.size/scale)/2
	dst := image.NewRGBA(image.Rect(0, 0, m.size, m.size))
	draw.CatmullRom.Scale(dst, image.Rect(x, y, m.size-x, m.size-y), src, src.Bounds(), draw.Src, nil)
	return dst
}
