//go:build linux

package linux

import (
	"image"
	"image/color"
	"image/draw"
)

// Badge drawing for the numbered overlay (ADR-0068). It is plain image
// work with a built-in 5x7 digit font, so the helper needs no font files, no
// toolkit and no cgo. Badges are digits on a solid rounded plate: nothing
// from the screen is ever drawn.

// digitGlyphs are the digits 0-9 as 5 columns by 7 rows, one string per row.
var digitGlyphs = [10][7]string{
	{"01110", "10001", "10011", "10101", "11001", "10001", "01110"},
	{"00100", "01100", "00100", "00100", "00100", "00100", "01110"},
	{"01110", "10001", "00001", "00010", "00100", "01000", "11111"},
	{"11110", "00001", "00001", "01110", "00001", "00001", "11110"},
	{"00010", "00110", "01010", "10010", "11111", "00010", "00010"},
	{"11111", "10000", "11110", "00001", "00001", "10001", "01110"},
	{"00110", "01000", "10000", "11110", "10001", "10001", "01110"},
	{"11111", "00001", "00010", "00100", "01000", "01000", "01000"},
	{"01110", "10001", "10001", "01110", "10001", "10001", "01110"},
	{"01110", "10001", "10001", "01111", "00001", "00010", "01100"},
}

var (
	badgePlate  = color.NRGBA{R: 0xFF, G: 0xD2, B: 0x1F, A: 0xF0}
	badgeBorder = color.NRGBA{R: 0x1A, G: 0x1A, B: 0x1A, A: 0xFF}
	badgeInk    = color.NRGBA{R: 0x10, G: 0x10, B: 0x10, A: 0xFF}
)

// drawBadge draws number n in the rectangle r of img: a plate with a dark
// border and the digits centred, each glyph cell scaled by an integer factor
// that fits.
func drawBadge(img *image.NRGBA, r image.Rectangle, n int) {
	r = r.Intersect(img.Bounds())
	if r.Empty() {
		return
	}
	draw.Draw(img, r, image.NewUniform(badgeBorder), image.Point{}, draw.Src)
	if r.Dx() > 2 && r.Dy() > 2 {
		draw.Draw(img, r.Inset(1), image.NewUniform(badgePlate), image.Point{}, draw.Src)
	}
	digits := digitsOf(n)
	// Each glyph is 5 wide with 1 column between: 6*len-1 cells wide.
	cellsW := 6*len(digits) - 1
	scale := max(1, min((r.Dx()-2)/cellsW, (r.Dy()-2)/7))
	w, h := cellsW*scale, 7*scale
	x0 := r.Min.X + (r.Dx()-w)/2
	y0 := r.Min.Y + (r.Dy()-h)/2
	for i, d := range digits {
		gx := x0 + i*6*scale
		for row, line := range digitGlyphs[d] {
			for col, c := range line {
				if c != '1' {
					continue
				}
				px := image.Rect(gx+col*scale, y0+row*scale, gx+(col+1)*scale, y0+(row+1)*scale)
				draw.Draw(img, px.Intersect(r), image.NewUniform(badgeInk), image.Point{}, draw.Src)
			}
		}
	}
}

func digitsOf(n int) []int {
	if n <= 0 {
		return []int{0}
	}
	var d []int
	for ; n > 0; n /= 10 {
		d = append([]int{n % 10}, d...)
	}
	return d
}

// renderBadges draws the badges on a transparent w by h surface and returns
// the pixels as wl_shm ARGB8888: little-endian, premultiplied, so bytes in
// the order B, G, R, A.
func renderBadges(w, h int, badges []overlayBadge) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for _, b := range badges {
		drawBadge(img, image.Rect(b.X, b.Y, b.X+b.W, b.Y+b.H), b.N)
	}
	out := make([]byte, 4*w*h)
	for i := 0; i < w*h; i++ {
		c := img.Pix[4*i : 4*i+4]
		a := uint32(c[3])
		out[4*i+0] = byte(uint32(c[2]) * a / 255)
		out[4*i+1] = byte(uint32(c[1]) * a / 255)
		out[4*i+2] = byte(uint32(c[0]) * a / 255)
		out[4*i+3] = c[3]
	}
	return out
}
