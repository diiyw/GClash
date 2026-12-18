"""Build the desktop emoji strike using FontTools and Pillow built with libimagequant.

Usage: python3 scripts/build-emoji-font.py NotoColorEmoji.ttf emoji-test.txt
The checked-in assets use Noto Color Emoji 2.047 and Unicode Emoji 16.0.
"""

import sys
from io import BytesIO
from pathlib import Path

from fontTools.ttLib import TTFont, newTable
from fontTools.ttLib.tables._c_m_a_p import CmapSubtable
from fontTools.ttLib.tables.sbixGlyph import Glyph
from fontTools.ttLib.tables.sbixStrike import Strike
from PIL import Image, ImageChops, ImageStat


def glyph_palette(image):
    # Bound the RMS error in each premultiplied channel (0-255). Transparent
    # pixels can have arbitrary RGB, and the UI uses both light and dark themes.
    source = image.convert("RGBa")

    def error(indexed):
        delta = ImageChops.difference(source, indexed.convert("RGBA").convert("RGBa"))
        return max(ImageStat.Stat(delta).rms)

    small = image.quantize(colors=16, method=Image.Quantize.LIBIMAGEQUANT)
    if error(small) <= 12:
        return small
    # For detailed glyphs keep whichever larger palette is closer to the source.
    medium = image.quantize(colors=32, method=Image.Quantize.LIBIMAGEQUANT)
    return min((medium, image.quantize(colors=48)), key=error)


def build(font_path, emoji_path, project):
    output = project / "resources/app/fonts"
    font = TTFont(font_path, recalcTimestamp=False)
    cmap = font.getBestCmap()
    bitmaps = font["CBDT"].strikeData[0]
    original_size = font["CBLC"].strikes[0].bitmapSizeTable.ppemY
    ligatures = {}
    for lookup in font["GSUB"].table.LookupList.Lookup:
        if lookup.LookupType == 4:
            for table in lookup.SubTable:
                for first, entries in table.ligatures.items():
                    for ligature in entries:
                        ligatures[(first, *ligature.Component)] = ligature.LigGlyph

    replacements = {}
    for line in emoji_path.read_text(encoding="utf-8").splitlines():
        entry = line.split("#", 1)[0].strip()
        if not entry:
            continue
        codes, status = entry.split(";")
        if status.strip() == "component":
            continue
        codepoints = tuple(int(code, 16) for code in codes.split())
        glyphs = tuple(cmap.get(code) for code in codepoints if code != 0xFE0F)
        glyph = glyphs[0] if len(glyphs) == 1 else ligatures.get(glyphs)
        if glyph in bitmaps:
            replacements["".join(map(chr, codepoints))] = glyph

    # Onix lays out text rune by rune. Give each complete emoji one alias in
    # the supplementary private-use area, including glyphs normally reached
    # only through OpenType substitutions.
    aliases = {
        glyph: 0xF0000 + index
        for index, glyph in enumerate(sorted(set(replacements.values())))
    }
    alias_cmap = CmapSubtable.newSubtable(12)
    alias_cmap.platformID, alias_cmap.platEncID, alias_cmap.language = 3, 10, 0
    alias_cmap.cmap = {code: glyph for glyph, code in aliases.items()}
    font["cmap"].tables = [alias_cmap]

    # Keep a single strike sized for the desktop labels and high-DPI scaling.
    strike = Strike(ppem=24)
    scale = strike.ppem / original_size
    for glyph in aliases:
        bitmap = bitmaps[glyph]
        bitmap.ensureDecompiled()
        with Image.open(BytesIO(bitmap.imageData)) as image:
            size = tuple(round(length * scale) for length in image.size)
            resized = image.convert("RGBA").resize(size, Image.Resampling.LANCZOS)
            png = BytesIO()
            glyph_palette(resized).save(png, format="PNG", optimize=True)
        metrics = bitmap.metrics
        strike.glyphs[glyph] = Glyph(
            glyphName=glyph,
            originOffsetX=round(metrics.BearingX * scale),
            originOffsetY=round((metrics.BearingY - metrics.height) * scale),
            graphicType="png ",
            imageData=png.getvalue(),
        )
    font["sbix"] = newTable("sbix")
    font["sbix"].strikes[strike.ppem] = strike
    for tag in ("CBDT", "CBLC", "GSUB"):
        del font[tag]
    names = font["name"]
    for record in names.names:
        if record.nameID in (1, 3, 4, 6):
            name = "GClashEmoji" if record.nameID == 6 else "GClash Emoji"
            names.setName(name, record.nameID, record.platformID, record.platEncID, record.langID)
        if record.nameID == 13:
            license_text = (output / "OFL-Emoji.txt").read_text(encoding="utf-8")
            names.setName(license_text, 13, record.platformID, record.platEncID, record.langID)
    font.save(output / "emoji.ttf")

    sequences = sorted(replacements, key=lambda text: (-len(text), text))
    (project / "internal/emoji/emoji.tsv").write_text(
        "".join(f"{sequence}\t{chr(aliases[replacements[sequence]])}\n" for sequence in sequences),
        encoding="utf-8",
    )


if __name__ == "__main__":
    build(Path(sys.argv[1]), Path(sys.argv[2]), Path(__file__).resolve().parents[1])
