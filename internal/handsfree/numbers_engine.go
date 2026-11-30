package handsfree

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/platform"
)

// The numbered overlay engine (ADR-0046 section 4, ADR-0068): "show numbers"
// numbers the actionable elements of the active window and draws the badges
// through platform.Overlay; "click 7" acts on number 7 after checking it is
// still what was numbered. Like the click engine it knows nothing of the
// pipeline: the host passes everything in through NumbersEnv. Badges carry
// digits only, so nothing read from the screen reaches the overlay, the
// replies or the AI.

// DefaultNumbersTTL is how long numbers show before they hide themselves.
const DefaultNumbersTTL = 15 * time.Second

// NumbersConfig holds the handsfree.* settings of the numbered overlay.
type NumbersConfig struct {
	// Max is handsfree.max_numbers; 0 means DefaultMaxNumbers.
	Max int
	// TTL is how long numbers show; 0 means DefaultNumbersTTL.
	TTL time.Duration
}

// NumbersEnv is what the engine needs from its host, built per command.
type NumbersEnv struct {
	A11y platform.Accessibility
	// Overlay draws the badges; nil means the platform cannot.
	Overlay platform.Overlay
	// Pointer clicks an element that has no action, through a pointer the
	// owner granted; nil means there is none.
	Pointer platform.PointerClick
	Config  NumbersConfig
	// Risky is the label list of click by name (ClickConfig.Risky): a
	// numbered click is as risky as the label under it.
	Risky RiskyLabels
	// Guard, IsTerminal and Confirm are as in ClickEnv.
	Guard      Guard
	IsTerminal func(app, role string) bool
	Confirm    func(ctx context.Context, c ClickConfirmation) (bool, error)
	// Now stamps the expiry; nil is time.Now.
	Now func() time.Time
}

func (e NumbersEnv) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e NumbersEnv) max() int {
	if e.Config.Max > 0 {
		return e.Config.Max
	}
	return DefaultMaxNumbers
}

func (e NumbersEnv) ttl() time.Duration {
	if e.Config.TTL > 0 {
		return e.Config.TTL
	}
	return DefaultNumbersTTL
}

func (e NumbersEnv) clickEnv() ClickEnv {
	return ClickEnv{A11y: e.A11y, Guard: e.Guard, IsTerminal: e.IsTerminal}
}

// numbersShown is one numbering that is on screen.
type numbersShown struct {
	items   []Numbered
	window  string
	exp     time.Time
	overlay platform.Overlay
	timer   NumbersTimer
	cancel  context.CancelFunc // ends the window watcher
}

// NumbersTimer is the auto-hide timer; *time.Timer is one.
type NumbersTimer interface{ Stop() bool }

// NumbersEngine runs the numbered overlay. Its only state is the numbering
// on screen, which is also the follow-up context of #120.
type NumbersEngine struct {
	doMu sync.Mutex // serializes Do

	// afterFunc starts the auto-hide timer; tests replace it.
	afterFunc func(d time.Duration, f func()) NumbersTimer

	mu   sync.Mutex // guards cur
	cur  *numbersShown
	gone bool // Close was called
}

// NewNumbersEngine returns an engine with nothing showing.
func NewNumbersEngine() *NumbersEngine {
	return &NumbersEngine{afterFunc: func(d time.Duration, f func()) NumbersTimer { return time.AfterFunc(d, f) }}
}

// NewNumbersEngineWithTimer is NewNumbersEngine with the auto-hide timer
// replaced, for tests.
func NewNumbersEngineWithTimer(after func(d time.Duration, f func()) NumbersTimer) *NumbersEngine {
	return &NumbersEngine{afterFunc: after}
}

type numbersContext struct{ exp time.Time }

func (numbersContext) Name() string         { return "numbers" }
func (c numbersContext) Expires() time.Time { return c.exp }

// Accepts is what can be said while numbers show: "click 7", "7", "number
// seven", "show numbers" again, "hide numbers", "cancel".
func (numbersContext) Accepts(text string) bool {
	_, ok := ParseNumbers(text, true)
	return ok
}

// Context returns the open follow-up context, or nil when nothing shows.
func (e *NumbersEngine) Context() FollowContext { return e.ContextAt(time.Now()) }

// ContextAt is Context at a given time.
func (e *NumbersEngine) ContextAt(now time.Time) FollowContext {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cur == nil || now.After(e.cur.exp) {
		return nil
	}
	return numbersContext{exp: e.cur.exp}
}

// Reset hides the numbers: the break-glass stop, a command of anything else.
func (e *NumbersEngine) Reset() {
	if cur := e.take(); cur != nil {
		hideOverlay(cur.overlay)
	}
}

// Close hides the numbers and refuses new ones.
func (e *NumbersEngine) Close() {
	e.mu.Lock()
	e.gone = true
	e.mu.Unlock()
	e.Reset()
}

// take removes the numbering on screen and stops its timer and watcher; the
// caller hides the overlay.
func (e *NumbersEngine) take() *numbersShown {
	e.mu.Lock()
	cur := e.cur
	e.cur = nil
	e.mu.Unlock()
	if cur != nil {
		if cur.timer != nil {
			cur.timer.Stop()
		}
		if cur.cancel != nil {
			cur.cancel()
		}
	}
	return cur
}

func hideOverlay(o platform.Overlay) {
	if o == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = o.HideBadges(ctx)
}

// expire is the auto-hide: it hides cur only if it is still the one showing.
func (e *NumbersEngine) expire(cur *numbersShown) {
	e.mu.Lock()
	same := e.cur == cur
	e.mu.Unlock()
	if same {
		e.Reset()
	}
}

// Do runs a parsed command.
func (e *NumbersEngine) Do(ctx context.Context, env NumbersEnv, cmd NumbersCommand) (EditReply, error) {
	e.doMu.Lock()
	defer e.doMu.Unlock()
	switch cmd.Kind {
	case NumbersShow:
		return e.show(ctx, env, "")
	case NumbersHide:
		if e.hideNow() {
			return EditReply{Say: "Numbers hidden.", Safe: "Numbers hidden."}, nil
		}
		return EditReply{Say: "No numbers are showing."}, nil
	case NumbersClick:
		return e.click(ctx, env, cmd.N)
	}
	return EditReply{}, fmt.Errorf("numbers: unknown command %d", cmd.Kind)
}

// hideNow hides the numbers on screen and reports whether there were any.
func (e *NumbersEngine) hideNow() bool {
	cur := e.take()
	if cur == nil {
		return false
	}
	hideOverlay(cur.overlay)
	return true
}

// overlayFailure turns a platform error into a refusal where it is one.
func overlayFailure(err error) (EditReply, error) {
	switch {
	case errors.Is(err, platform.ErrUnsupported):
		return refuse("I can't show numbers on this desktop. Try clicking by name."), nil
	case errors.Is(err, platform.ErrSensitive):
		return refuse("That's a sensitive control, so I leave it alone."), nil
	case errors.Is(err, platform.ErrNotFound):
		return refuse("That control is gone. Say show numbers again."), nil
	}
	return EditReply{}, err
}

// show numbers the active window. lead, if set, starts the reply.
func (e *NumbersEngine) show(ctx context.Context, env NumbersEnv, lead string) (EditReply, error) {
	e.hideNow()
	e.mu.Lock()
	gone := e.gone
	e.mu.Unlock()
	if gone {
		return refuse("Numbers are off."), nil
	}
	if env.A11y == nil {
		return refuse("I can't see the screen on this desktop yet."), nil
	}
	if env.Overlay == nil {
		return refuse("I can't show numbers on this desktop. Try clicking by name."), nil
	}
	res, err := env.A11y.Actionable(ctx, platform.ActionableQuery{Max: env.max() * 3})
	if err != nil {
		return clickFailure(err)
	}
	cenv := env.clickEnv()
	var pool []platform.Element
	forbidden := 0
	for _, el := range res.Elements {
		switch {
		case clickForbidden(cenv, el):
			forbidden++
		case el.States.Has(platform.StateShowing | platform.StateEnabled):
			pool = append(pool, el)
		}
	}
	var focus platform.Rect
	if f, err := env.A11y.Focused(ctx); err == nil && !f.Sensitive {
		focus = f.Bounds
	}
	lay := LayoutNumbers(pool, focus, env.max())
	if len(lay.Items) == 0 {
		if forbidden > 0 && len(pool) == 0 {
			return refuse("I leave that window alone."), nil
		}
		return refuse("I can't see anything to number here."), nil
	}
	set := platform.BadgeSet{Badges: lay.Badges}
	for _, it := range lay.Items {
		if !it.El.WindowBounds.Empty() {
			set.Window = it.El.WindowBounds
			break
		}
	}
	if err := env.Overlay.ShowBadges(ctx, set); err != nil {
		return overlayFailure(err)
	}
	cur := &numbersShown{items: lay.Items, window: lay.Items[0].El.Window, exp: env.now().Add(env.ttl()), overlay: env.Overlay}
	e.startWatch(env, cur)
	cur.timer = e.afterFunc(env.ttl(), func() { e.expire(cur) })
	e.mu.Lock()
	e.cur = cur
	e.mu.Unlock()
	say := fmt.Sprintf("Numbers are showing. Say click and a number, like click %s.", countWord(min(7, len(lay.Items))))
	if len(lay.Items) == 1 {
		say = "One number is showing. Say click one."
	}
	if lead != "" {
		say = lead + " " + say
	}
	return EditReply{Say: say, Safe: say, Matches: len(lay.Items)}, nil
}

// startWatch hides the numbers when the active window changes.
func (e *NumbersEngine) startWatch(env NumbersEnv, cur *numbersShown) {
	wctx, cancel := context.WithCancel(context.Background())
	ch, err := env.A11y.Subscribe(wctx)
	if err != nil {
		cancel()
		return
	}
	cur.cancel = cancel
	go func() {
		for ev := range ch {
			if ev.Kind == platform.EventWindow && ev.Window != cur.window {
				e.expire(cur)
				return
			}
		}
	}()
}

// numberedAction picks the action to run on a numbered element.
func numberedAction(acts []string) string {
	for _, want := range clickActions {
		if slices.Contains(acts, want) {
			return want
		}
	}
	if len(acts) > 0 {
		return acts[0]
	}
	return ""
}

// click acts on number n: after checking the element is still there with the
// same bounds, asking if its label is risky, and preferring its own action
// over a pointer.
func (e *NumbersEngine) click(ctx context.Context, env NumbersEnv, n int) (EditReply, error) {
	e.mu.Lock()
	cur := e.cur
	if cur != nil && env.now().After(cur.exp) {
		cur = nil
	}
	e.mu.Unlock()
	if cur == nil {
		e.hideNow()
		return refuse("No numbers are showing. Say show numbers."), nil
	}
	if env.A11y == nil {
		return refuse("I can't see the screen on this desktop yet."), nil
	}
	i := slices.IndexFunc(cur.items, func(it Numbered) bool { return it.N == n })
	if i < 0 {
		return refuse(fmt.Sprintf("There is no number %d. The numbers go up to %d.", n, len(cur.items))), nil
	}
	el := cur.items[i].El
	fresh, err := env.A11y.Element(ctx, el.Ref)
	if err != nil {
		if errors.Is(err, platform.ErrNotFound) {
			return e.changed(ctx, env)
		}
		return clickFailure(err)
	}
	if clickForbidden(env.clickEnv(), fresh) {
		e.hideNow()
		return refuse("That's a sensitive control, so I leave it alone."), nil
	}
	if !fresh.States.Has(platform.StateShowing|platform.StateEnabled) || fresh.Bounds != el.Bounds || fresh.Name != el.Name {
		return e.changed(ctx, env)
	}
	noun := roleNoun(fresh.Role)
	if risk := env.Risky.Classify(fresh.Name); risk != RiskNone {
		if env.Confirm == nil {
			return refuse("I need to ask first, and I can't ask here."), nil
		}
		ok, err := env.Confirm(ctx, ClickConfirmation{Risk: risk, Action: ActClick, Label: fresh.Name,
			Role: string(fresh.Role), App: fresh.App, Window: fresh.Window, Number: n})
		if err != nil {
			return EditReply{}, err
		}
		if !ok {
			e.hideNow()
			return EditReply{Say: "OK, I didn't click it.", Refused: true}, nil
		}
	}
	if fresh.Caps.Has(platform.CapAction) {
		acts, err := env.A11y.Actions(ctx, fresh.Ref)
		if err != nil {
			return clickFailure(err)
		}
		if act := numberedAction(acts); act != "" {
			e.hideNow() // off the screen before the click changes it
			if err := env.A11y.Do(ctx, fresh.Ref, act); err != nil {
				return clickFailure(err)
			}
			return EditReply{Say: fmt.Sprintf("Clicked %d.", n), Safe: "Clicked " + noun + "."}, nil
		}
	}
	if fresh.Caps.Has(platform.CapComponent) && editableRole(fresh.Role) {
		e.hideNow()
		if err := env.A11y.Focus(ctx, fresh.Ref); err != nil {
			return clickFailure(err)
		}
		return EditReply{Say: fmt.Sprintf("Focused %d.", n), Safe: "Focused " + noun + "."}, nil
	}
	if env.Pointer != nil {
		e.hideNow()
		if err := env.Pointer.Click(ctx, fresh.Ref); err != nil {
			if errors.Is(err, platform.ErrUnsupported) {
				return refuse(pointerOnly), nil
			}
			return clickFailure(err)
		}
		return EditReply{Say: fmt.Sprintf("Clicked %d.", n), Safe: "Clicked " + noun + "."}, nil
	}
	e.hideNow()
	return refuse(pointerOnly), nil
}

const pointerOnly = "That can only be clicked with a pointer, and I don't have one."

// changed is the reply when what was numbered is no longer there: the
// numbers are redrawn for what the window shows now.
func (e *NumbersEngine) changed(ctx context.Context, env NumbersEnv) (EditReply, error) {
	return e.show(ctx, env, "The screen changed.")
}
