package esp

// A 5×7 bitmap font for the SCC chart PNGs.
//
// The standard library draws no text, the repository's only third-party dependency is the MySQL
// driver, and the in-game browser cannot lay HTML over an image, so a chart that wants axis
// labels carries its own glyphs: digits, the ISK magnitude suffixes, a day/hour marker and a
// little punctuation.

import (
	"image"
	"image/color"
)

const (
	sccGlyphW = 5
	sccGlyphH = 7
)

// sccGlyphs: each glyph is 7 rows of 5 columns, '#' lit.
var sccGlyphs = map[rune][sccGlyphH]string{
	'0': {" ### ", "#   #", "#  ##", "# # #", "##  #", "#   #", " ### "},
	'1': {"  #  ", " ##  ", "  #  ", "  #  ", "  #  ", "  #  ", " ### "},
	'2': {" ### ", "#   #", "    #", "   # ", "  #  ", " #   ", "#####"},
	'3': {"#####", "   # ", "  #  ", "   # ", "    #", "#   #", " ### "},
	'4': {"   # ", "  ## ", " # # ", "#  # ", "#####", "   # ", "   # "},
	'5': {"#####", "#    ", "#### ", "    #", "    #", "#   #", " ### "},
	'6': {"  ## ", " #   ", "#    ", "#### ", "#   #", "#   #", " ### "},
	'7': {"#####", "    #", "   # ", "  #  ", " #   ", " #   ", " #   "},
	'8': {" ### ", "#   #", "#   #", " ### ", "#   #", "#   #", " ### "},
	'9': {" ### ", "#   #", "#   #", " ####", "    #", "   # ", " ##  "},
	'k': {"#    ", "#    ", "#  # ", "# #  ", "##   ", "# #  ", "#  # "},
	'M': {"#   #", "## ##", "# # #", "# # #", "#   #", "#   #", "#   #"},
	'B': {"#### ", "#   #", "#   #", "#### ", "#   #", "#   #", "#### "},
	'T': {"#####", "  #  ", "  #  ", "  #  ", "  #  ", "  #  ", "  #  "},
	'd': {"    #", "    #", " ## #", "#  ##", "#   #", "#   #", " ####"},
	'h': {"#    ", "#    ", "# ## ", "##  #", "#   #", "#   #", "#   #"},
	'.': {"     ", "     ", "     ", "     ", "     ", " ##  ", " ##  "},
	',': {"     ", "     ", "     ", "     ", " ##  ", "  #  ", " #   "},
	'-': {"     ", "     ", "     ", "#####", "     ", "     ", "     "},
	'+': {"     ", "  #  ", "  #  ", "#####", "  #  ", "  #  ", "     "},
	'%': {"##  #", "##  #", "   # ", "  #  ", " #   ", "#  ##", "#  ##"},
	':': {"     ", " ##  ", " ##  ", "     ", " ##  ", " ##  ", "     "},
	' ': {"     ", "     ", "     ", "     ", "     ", "     ", "     "},
}

// sccTextWidth is the pixel width of s at scale 1 (one column of spacing).
func sccTextWidth(s string) int {
	n := 0
	for range s {
		n++
	}
	if n == 0 {
		return 0
	}
	return n*(sccGlyphW+1) - 1
}

// sccDrawText draws s with its top-left corner at (x, y). Unknown runes are
// skipped as spaces.
func sccDrawText(img *image.RGBA, x, y int, s string, c color.RGBA) {
	b := img.Bounds()
	for _, r := range s {
		if g, ok := sccGlyphs[r]; ok {
			for row := 0; row < sccGlyphH; row++ {
				for col := 0; col < sccGlyphW; col++ {
					if g[row][col] == '#' {
						px, py := x+col, y+row
						if px >= b.Min.X && px < b.Max.X && py >= b.Min.Y && py < b.Max.Y {
							img.SetRGBA(px, py, c)
						}
					}
				}
			}
		}
		x += sccGlyphW + 1
	}
}
