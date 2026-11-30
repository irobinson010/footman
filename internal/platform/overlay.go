package platform

import "context"

// Overlay is an optional extension of Platform, found by type assertion like
// Accessibility: a layer that draws numbered badges over the active window
// (ADR-0068, ADR-0046 section 4). Badges carry only digits, never names or
// text, and the layer takes no focus and no input, so a click goes through
// it. A platform with no such layer does not implement it, or returns an
// error wrapping ErrUnsupported (Windows and macOS for now).
type Overlay interface {
	// ShowBadges draws the badges, replacing any already showing.
	ShowBadges(ctx context.Context, s BadgeSet) error
	// HideBadges removes the overlay. It is harmless when nothing shows.
	HideBadges(ctx context.Context) error
}

// Badge is one number and where it goes.
type Badge struct {
	// N is the number to draw, 1 to 99.
	N int
	// Box is the badge's rectangle in window coordinates, the same space as
	// Element.Bounds.
	Box Rect
}

// BadgeSet is what to draw.
type BadgeSet struct {
	// Window is the window's rectangle in screen coordinates when the
	// caller knows it (Element.WindowBounds), else empty. A backend that can
	// ask the compositor fills in an empty one; if it cannot, ShowBadges
	// returns an error wrapping ErrUnsupported, since badges could only be
	// drawn in the wrong place.
	Window Rect
	Badges []Badge
}
