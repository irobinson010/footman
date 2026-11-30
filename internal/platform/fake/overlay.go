package fake

import (
	"context"
	"slices"
	"sync"

	"github.com/irobinson010/footman/internal/platform"
)

var _ platform.Overlay = (*Platform)(nil)

// Overlay records what the platform was asked to draw, for tests of the
// numbered overlay (ADR-0068). It never draws anything.
type Overlay struct {
	// Err, if set, is returned by ShowBadges, as a desktop without a layer
	// shell would; HideErr by HideBadges.
	Err, HideErr error

	mu    sync.Mutex
	shown []platform.BadgeSet
	hides int
	up    bool
}

// Overlay returns the recorder behind the platform's ShowBadges and
// HideBadges.
func (p *Platform) Overlay() *Overlay { return &p.ov }

// ShowBadges implements platform.Overlay.
func (p *Platform) ShowBadges(_ context.Context, s platform.BadgeSet) error {
	o := &p.ov
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.Err != nil {
		return o.Err
	}
	s.Badges = slices.Clone(s.Badges)
	o.shown = append(o.shown, s)
	o.up = true
	return nil
}

// HideBadges implements platform.Overlay.
func (p *Platform) HideBadges(context.Context) error {
	o := &p.ov
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.HideErr != nil {
		return o.HideErr
	}
	o.hides++
	o.up = false
	return nil
}

// Shown returns every set drawn so far, oldest first.
func (o *Overlay) Shown() []platform.BadgeSet {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.shown)
}

// Last returns the set now showing, and false when nothing does.
func (o *Overlay) Last() (platform.BadgeSet, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.up || len(o.shown) == 0 {
		return platform.BadgeSet{}, false
	}
	return o.shown[len(o.shown)-1], true
}

// Hides is how many times HideBadges was called.
func (o *Overlay) Hides() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.hides
}

// SetBounds moves an element as a window that scrolled or resized would.
func (a *Accessibility) SetBounds(ref platform.ElementRef, r platform.Rect) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if e := a.elems[ref]; e != nil {
		e.Bounds = r
	}
}
