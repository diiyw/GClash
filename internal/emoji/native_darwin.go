package emoji

/*
#cgo LDFLAGS: -framework CoreFoundation -framework CoreText
#include <CoreText/CoreText.h>

static bool isEmojiFont(CTFontRef font) {
	if (!font) return false;
	CFStringRef name = CTFontCopyPostScriptName(font);
	if (!name) return false;
	bool matched = CFEqual(name, CFSTR("AppleColorEmoji"));
	CFRelease(name);
	return matched;
}

// Use the same installed face for Core Text shaping and Onix rasterization.
static CFDictionaryRef emojiAttributes(char *path, size_t size) {
	CTFontRef font = CTFontCreateWithName(CFSTR("AppleColorEmoji"), 16, NULL);
	if (!font) return NULL;
	CFURLRef url = isEmojiFont(font) ? CTFontCopyAttribute(font, kCTFontURLAttribute) : NULL;
	CFDictionaryRef attrs = NULL;
	if (url && CFURLGetFileSystemRepresentation(url, true, (UInt8 *)path, size)) {
		const void *key = kCTFontAttributeName, *value = font;
		attrs = CFDictionaryCreate(NULL, &key, &value, 1, &kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	}
	if (url) CFRelease(url);
	CFRelease(font);
	return attrs;
}

static CGGlyph singleEmojiGlyph(CTRunRef run) {
	CTFontRef face = CFDictionaryGetValue(CTRunGetAttributes(run), kCTFontAttributeName);
	if (!isEmojiFont(face)) return 0;

	// Ignore zero-width placeholders for joiners and selectors.
	// Preserve the input if the system draws multiple glyphs.
	CGGlyph glyph = 0;
	for (CFIndex i = 0; i < CTRunGetGlyphCount(run); i++) {
		CFRange range = CFRangeMake(i, 1);
		CGSize advance;
		CTRunGetAdvances(run, range, &advance);
		if (advance.width == 0) continue;
		if (glyph) return 0;
		CTRunGetGlyphs(run, range, &glyph);
		if (!glyph) return 0;
	}
	return glyph;
}

static CGGlyph emojiGlyph(CFDictionaryRef attrs, const char *bytes, CFIndex length) {
	CFStringRef str = CFStringCreateWithBytes(NULL, (const UInt8 *)bytes, length, kCFStringEncodingUTF8, false);
	if (!str) return 0;
	CFAttributedStringRef text = CFAttributedStringCreate(NULL, str, attrs);
	CFRelease(str);
	if (!text) return 0;
	CTLineRef line = CTLineCreateWithAttributedString(text);
	CFRelease(text);
	if (!line) return 0;
	CGGlyph glyph = 0;
	CFArrayRef runs = CTLineGetGlyphRuns(line);
	if (CFArrayGetCount(runs) == 1) {
		glyph = singleEmojiGlyph(CFArrayGetValueAtIndex(runs, 0));
	}
	CFRelease(line);
	return glyph;
}
*/
import "C"

import (
	"runtime"
	"unsafe"

	"github.com/onix-engine/onix/font"
)

// The Core Text attributes live as long as the emoji face.
func platformFont() (*font.Face, shapeFunc) {
	var path [4096]C.char
	attrs := C.emojiAttributes(&path[0], C.size_t(len(path)))
	if attrs == 0 {
		return nil, nil
	}
	source := font.SystemFont{Path: C.GoString(&path[0])}
	face, err := source.Load()
	if err == nil {
		source.Index, err = font.CollectionIndex(face.Data, "AppleColorEmoji")
		if err == nil && source.Index != 0 {
			face.Close()
			face, err = source.Load()
		}
	}
	if err != nil {
		if face != nil {
			face.Close()
		}
		C.CFRelease(C.CFTypeRef(attrs))
		return nil, nil
	}
	runtime.AddCleanup(face, func(a C.CFDictionaryRef) { C.CFRelease(C.CFTypeRef(a)) }, attrs)
	return face, func(cluster string) uint16 {
		id := uint16(C.emojiGlyph(attrs, (*C.char)(unsafe.Pointer(unsafe.StringData(cluster))), C.CFIndex(len(cluster))))
		runtime.KeepAlive(face)
		return id
	}
}
