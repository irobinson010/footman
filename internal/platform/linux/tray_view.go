//go:build linux

package linux

import (
	"math"
	"strings"
	"sync"

	"github.com/irobinson010/footman/internal/platform"
)

// iconKind is which picture the tray shows.
type iconKind int

const (
	iconOff       iconKind = iota // microphone closed
	iconListening                 // the wake-word detector is listening
	iconRecording                 // speech is being captured
	iconWorking                   // thinking or running a tool
	iconSpeaking                  // saying or showing a reply
)

// iconTheme is the freedesktop icon name of each picture. A theme that has the
// name draws it in its own style (monochrome and recoloured for the panel on
// Breeze), which is what a desktop user expects; the embedded pixmap
// (iconPixmaps) is for a theme that does not.
var iconTheme = map[iconKind]string{
	iconOff:       "microphone-sensitivity-muted",
	iconListening: "audio-input-microphone",
	iconRecording: "media-record",
	iconWorking:   "view-refresh",
	iconSpeaking:  "audio-volume-high",
}

// trayView is what the icon, tooltip and status line say, worked out from the
// microphone status and the menu state. Two equal views need no update.
type trayView struct {
	icon iconKind
	// status is the StatusNotifierItem status: NeedsAttention while the
	// microphone records, so the panel never hides it, else Active.
	status string
	// line is the status line of the menu.
	line string
	// title and text are the tooltip.
	title, text string
}

// SNI statuses.
const (
	sniActive         = "Active"
	sniNeedsAttention = "NeedsAttention"
)

func micText(s platform.TrayStatus) string {
	switch s {
	case platform.WakeListening:
		return "listening for the wake word"
	case platform.Recording:
		return "recording"
	}
	return "off"
}

// newTrayView combines the microphone status with what the assistant is
// doing. The microphone has priority: while it records, that is what the icon
// says, whatever else is going on.
func newTrayView(mic platform.TrayStatus, st platform.TrayState) trayView {
	v := trayView{status: sniActive, title: "Footman"}
	busy := ""
	switch st.Busy {
	case platform.TrayWorking:
		busy = "Working"
	case platform.TraySpeaking:
		busy = "Speaking"
	}
	switch {
	case mic == platform.Recording:
		v.icon, v.status = iconRecording, sniNeedsAttention
		v.line = "Recording"
	case st.Busy == platform.TraySpeaking:
		v.icon, v.line = iconSpeaking, busy
	case st.Busy == platform.TrayWorking:
		v.icon, v.line = iconWorking, busy
	case mic == platform.WakeListening:
		v.icon, v.line = iconListening, "Listening for the wake word"
	default:
		v.icon, v.line = iconOff, "Microphone off"
	}
	v.text = v.line
	if st.Persona != "" {
		v.text = st.Persona + ": " + v.line
	}
	if busy != "" && mic != platform.Recording {
		v.text += "\nMicrophone: " + micText(mic)
	}
	if st.Quiet {
		v.text += "\nQuiet mode"
	}
	return v
}

// ---- pixmaps ----

// sniPixmap is one icon image, as a(iiay): width, height and ARGB32 pixels in
// network byte order (alpha, red, green, blue), not premultiplied.
type sniPixmap struct {
	W, H int32
	Data []byte
}

// pixmapSizes are the sizes offered; the panel picks the nearest.
var pixmapSizes = []int{22, 32, 48}

var (
	pixmapMu    sync.Mutex
	pixmapCache = map[iconKind][]sniPixmap{}
)

// iconPixmaps returns the drawn icon at every size. It does not depend on any
// icon theme, so the icon shows on a desktop that has none of the names above.
// A colored rounded badge with a white glyph reads on a light and a dark panel
// alike, which a bare dark or light glyph cannot.
func iconPixmaps(k iconKind) []sniPixmap {
	pixmapMu.Lock()
	defer pixmapMu.Unlock()
	if p, ok := pixmapCache[k]; ok {
		return p
	}
	out := make([]sniPixmap, 0, len(pixmapSizes))
	for _, n := range pixmapSizes {
		out = append(out, sniPixmap{W: int32(n), H: int32(n), Data: drawIcon(k, n)})
	}
	pixmapCache[k] = out
	return out
}

// clonePixmaps copies pixmaps for a D-Bus property. The properties package
// stores a new value into the old one's memory (dbus.Store reuses a slice's
// backing array), so a property must never share the cached pixmaps.
func clonePixmaps(in []sniPixmap) []sniPixmap {
	out := make([]sniPixmap, len(in))
	for i, p := range in {
		out[i] = sniPixmap{W: p.W, H: p.H, Data: append([]byte(nil), p.Data...)}
	}
	return out
}

type rgb struct{ r, g, b float64 }

func (c rgb) bytes() (r, g, b uint8) {
	return uint8(c.r*255 + .5), uint8(c.g*255 + .5), uint8(c.b*255 + .5)
}

// badgeColor is the badge of each picture: grey for off, blue for listening,
// red for recording, amber for busy. Mid tones, so they hold against a light
// and a dark panel.
func badgeColor(k iconKind) rgb {
	switch k {
	case iconListening:
		return rgb{0x2a / 255.0, 0x7f / 255.0, 0xd4 / 255.0}
	case iconRecording:
		return rgb{0xd6 / 255.0, 0x30 / 255.0, 0x3c / 255.0}
	case iconWorking, iconSpeaking:
		return rgb{0xd9 / 255.0, 0x7a / 255.0, 0x06 / 255.0}
	}
	return rgb{0x6b / 255.0, 0x72 / 255.0, 0x80 / 255.0}
}

// drawIcon renders kind at n by n pixels, 4x4 samples per pixel.
func drawIcon(k iconKind, n int) []byte {
	const ss = 4
	badge := badgeColor(k)
	data := make([]byte, 0, n*n*4)
	for py := range n {
		for px := range n {
			var cov, glyph float64
			for sy := range ss {
				for sx := range ss {
					x := (float64(px) + (float64(sx)+.5)/ss) / float64(n)
					y := (float64(py) + (float64(sy)+.5)/ss) / float64(n)
					if !inRoundRect(x, y, .04, .04, .96, .96, .22) {
						continue
					}
					cov++
					if inGlyph(k, x, y) {
						glyph++
					}
				}
			}
			total := float64(ss * ss)
			a := cov / total
			if a == 0 {
				data = append(data, 0, 0, 0, 0)
				continue
			}
			// The glyph is white over the badge; both are inside the badge,
			// so the pixel's color is a mix by their share of its coverage.
			w := glyph / cov
			c := rgb{badge.r + (1-badge.r)*w, badge.g + (1-badge.g)*w, badge.b + (1-badge.b)*w}
			r, g, b := c.bytes()
			data = append(data, uint8(a*255+.5), r, g, b)
		}
	}
	return data
}

func inRoundRect(x, y, x0, y0, x1, y1, r float64) bool {
	if x < x0 || x > x1 || y < y0 || y > y1 {
		return false
	}
	cx := math.Min(math.Max(x, x0+r), x1-r)
	cy := math.Min(math.Max(y, y0+r), y1-r)
	return math.Hypot(x-cx, y-cy) <= r
}

// segDist is the distance from (x, y) to the segment (ax, ay)-(bx, by).
func segDist(x, y, ax, ay, bx, by float64) float64 {
	dx, dy := bx-ax, by-ay
	t := ((x-ax)*dx + (y-ay)*dy) / (dx*dx + dy*dy)
	t = math.Min(math.Max(t, 0), 1)
	return math.Hypot(x-(ax+t*dx), y-(ay+t*dy))
}

// inGlyph reports whether the white glyph of k covers the point.
func inGlyph(k iconKind, x, y float64) bool {
	switch k {
	case iconRecording:
		return math.Hypot(x-.5, y-.5) <= .22 // the record dot
	case iconWorking, iconSpeaking:
		// Three sound bars; the speaking ones are taller.
		h := []float64{.20, .34, .20}
		if k == iconWorking {
			h = []float64{.30, .12, .30}
		}
		for i, cx := range []float64{.32, .5, .68} {
			if segDist(x, y, cx, .5-h[i]/2+.05, cx, .5+h[i]/2-.05) <= .055 {
				return true
			}
		}
		return false
	}
	mic := segDist(x, y, .5, .29, .5, .42) <= .10 || // the capsule
		(math.Abs(math.Hypot(x-.5, y-.42)-.20) <= .025 && y >= .42) || // the cradle
		(x >= .4775 && x <= .5225 && y >= .62 && y <= .76) || // the stem
		(x >= .38 && x <= .62 && y >= .745 && y <= .795) // the base
	if k == iconOff {
		// A slash through the microphone, with a gap either side of it.
		const ax, ay, bx, by = .22, .20, .78, .80
		d := segDist(x, y, ax, ay, bx, by)
		return d <= .035 || (mic && d > .075)
	}
	return mic
}

// trimLabel cuts s to at most n runes with an ellipsis, and joins its lines.
func trimLabel(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}
