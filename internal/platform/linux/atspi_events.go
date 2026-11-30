//go:build linux

package linux

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/platform"
)

// Focus tracking (ADR-0046 section 2). AT-SPI has no "get the focused
// element" call, so the backend listens for focus and window-activation
// signals and remembers the latest focused element in memory. It never
// listens for text, caret or key events.
//
// Two fallbacks cover apps that do not emit focus events: after a window
// activation with no focus event within Settle, the active window's tree is
// searched once; and while anyone is subscribed, a cheap poll checks that the
// remembered element still has focus (one GetState call) and searches only
// when it does not.

type a11ySub struct {
	ch chan platform.AccessibilityEvent
}

type eventState struct {
	mu      sync.Mutex
	started bool
	cancel  context.CancelFunc
	done    chan struct{}
	last    a11yRef // latest focused element, zero when unknown
	seq     int     // counts focus-gained events
	subs    map[*a11ySub]struct{}
}

// startEvents starts the pump once. It runs until Close.
func (a *Atspi) startEvents() {
	a.ev.mu.Lock()
	defer a.ev.mu.Unlock()
	if a.ev.started {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.ev.started, a.ev.cancel, a.ev.done = true, cancel, make(chan struct{})
	go a.pump(ctx, a.ev.done)
	if a.opt.PollEvery > 0 {
		go a.pollLoop(ctx)
	}
}

func (a *Atspi) stopEvents() {
	a.ev.mu.Lock()
	cancel, done := a.ev.cancel, a.ev.done
	subs := a.ev.subs
	a.ev.subs = map[*a11ySub]struct{}{}
	a.ev.started, a.ev.cancel = false, nil
	for s := range subs {
		close(s.ch)
	}
	a.ev.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// pump reads signals, reconnecting with a doubling wait when the bus goes
// away, until ctx is cancelled.
func (a *Atspi) pump(ctx context.Context, done chan struct{}) {
	defer close(done)
	wait := a.opt.ReconnectEvery
	for ctx.Err() == nil {
		conn, err := a.connect(ctx)
		var evs <-chan a11ySignal
		if err == nil {
			evs, err = conn.Events(ctx)
		}
		if err != nil {
			if !a11ySleep(ctx, wait) {
				return
			}
			if wait *= 2; wait > 30*time.Second {
				wait = 30 * time.Second
			}
			continue
		}
		wait = a.opt.ReconnectEvery
		for sig := range evs {
			a.handle(ctx, sig)
			if ctx.Err() != nil {
				return
			}
		}
		// The channel closed: the bus went away (or ctx ended). The next
		// connect redials.
		if !a11ySleep(ctx, wait) {
			return
		}
	}
}

func a11ySleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

func (a *Atspi) handle(ctx context.Context, sig a11ySignal) {
	switch sig.Kind {
	case sigFocus:
		if !sig.Gained {
			a.ev.mu.Lock()
			if a.ev.last == sig.Ref {
				a.ev.last = a11yRef{}
			}
			a.ev.mu.Unlock()
			return
		}
		a.ev.mu.Lock()
		a.ev.last = sig.Ref
		a.ev.seq++
		a.ev.mu.Unlock()
		c, cancel := context.WithTimeout(ctx, 2*time.Second)
		el, err := a.describe(c, sig.Ref)
		cancel()
		if err != nil {
			return
		}
		a.broadcast(platform.AccessibilityEvent{Kind: platform.EventFocus, Element: el, App: el.App, At: a.opt.Now()})
	case sigWindowOpen:
		a.ev.mu.Lock()
		seq := a.ev.seq
		a.ev.mu.Unlock()
		ev := platform.AccessibilityEvent{Kind: platform.EventWindow, At: a.opt.Now()}
		if a.opt.ActiveWindow != nil {
			c, cancel := context.WithTimeout(ctx, 2*time.Second)
			if w, err := a.opt.ActiveWindow(c); err == nil {
				ev.Window, ev.App = w.ID, w.App
			}
			cancel()
		}
		if ev.App == "" {
			ev.App = a.app(ctx, sig.Ref.Bus).name
		}
		a.broadcast(ev)
		go a.settle(ctx, seq)
	}
}

// settle runs the focus search for apps that emit no focus event: if none
// arrived since the window activation, search the window.
func (a *Atspi) settle(ctx context.Context, seq int) {
	if !a11ySleep(ctx, a.opt.Settle) {
		return
	}
	a.ev.mu.Lock()
	moved := a.ev.seq != seq
	a.ev.mu.Unlock()
	if !moved {
		a.refreshFocus(ctx)
	}
}

// refreshFocus searches for the focused element and, if it differs from the
// remembered one, remembers it and tells subscribers.
func (a *Atspi) refreshFocus(ctx context.Context) {
	c, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	el, err := a.searchFocused(c)
	if err != nil {
		return
	}
	ref, err := parseElementRef(el.Ref)
	if err != nil {
		return
	}
	a.ev.mu.Lock()
	same := a.ev.last == ref
	a.ev.last = ref
	a.ev.mu.Unlock()
	if !same {
		a.broadcast(platform.AccessibilityEvent{Kind: platform.EventFocus, Element: el, App: el.App, At: a.opt.Now()})
	}
}

// pollLoop is the cheap poll for apps that emit nothing. It does nothing
// while no one is subscribed.
func (a *Atspi) pollLoop(ctx context.Context) {
	t := time.NewTicker(a.opt.PollEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		a.ev.mu.Lock()
		subs, last := len(a.ev.subs), a.ev.last
		a.ev.mu.Unlock()
		if subs == 0 {
			continue
		}
		if last != (a11yRef{}) {
			c, cancel := context.WithTimeout(ctx, time.Second)
			st, err := a.states(c, last)
			cancel()
			if err == nil && st.has(stFocused) && !st.has(stDefunct) {
				continue
			}
		}
		a.refreshFocus(ctx)
	}
}

func (a *Atspi) broadcast(ev platform.AccessibilityEvent) {
	a.ev.mu.Lock()
	defer a.ev.mu.Unlock()
	for s := range a.ev.subs {
		select {
		case s.ch <- ev:
		default: // a slow subscriber misses events rather than stalling the pump
		}
	}
}

// Subscribe implements platform.Accessibility. It connects now, so an
// unavailable accessibility bus is reported here.
func (a *Atspi) Subscribe(ctx context.Context) (<-chan platform.AccessibilityEvent, error) {
	if _, err := a.connect(ctx); err != nil {
		return nil, err
	}
	a.startEvents()
	s := &a11ySub{ch: make(chan platform.AccessibilityEvent, 32)}
	a.ev.mu.Lock()
	a.ev.subs[s] = struct{}{}
	a.ev.mu.Unlock()
	go func() {
		<-ctx.Done()
		a.ev.mu.Lock()
		defer a.ev.mu.Unlock()
		if _, ok := a.ev.subs[s]; ok {
			delete(a.ev.subs, s)
			close(s.ch)
		}
	}()
	return s.ch, nil
}

// Focused implements platform.Accessibility. It uses the remembered focused
// element when it still has focus, else searches the active window.
func (a *Atspi) Focused(ctx context.Context) (platform.Element, error) {
	if _, err := a.connect(ctx); err != nil {
		return platform.Element{}, err
	}
	a.startEvents()
	a.ev.mu.Lock()
	last := a.ev.last
	a.ev.mu.Unlock()
	if last != (a11yRef{}) {
		if el, err := a.describe(ctx, last); err == nil && el.States.Has(platform.StateFocused) {
			return el, nil
		}
	}
	el, err := a.searchFocused(ctx)
	if err != nil {
		return platform.Element{}, fmt.Errorf("focused element: %w", err)
	}
	if ref, err := parseElementRef(el.Ref); err == nil {
		a.ev.mu.Lock()
		a.ev.last = ref
		a.ev.mu.Unlock()
	}
	return el, nil
}
