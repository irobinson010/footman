package core

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/handsfree"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/plugins"
)

// Scrolling and page movement on the pipeline (ADR-0066, ADR-0046 section 5):
// the fast-path rules for "scroll down", "scroll up a bit", "scroll to the
// top", "page down", "next field" and "keep scrolling" / "stop", and the
// ui_scroll tool the AI can call. The grammar and the engine live in
// internal/handsfree; this file plugs them into the pipeline.

// UIScrollTool is the name the permission gate, the action log and the AI
// know scrolling by.
const UIScrollTool = "ui_scroll"

// SetScroll changes the scrolling settings while running.
func (p *Pipeline) SetScroll(c handsfree.ScrollConfig) {
	p.mu.Lock()
	p.cfg.HandsFree.Scroll = c
	p.mu.Unlock()
}

// scroller is the one "keep scrolling" run that may be going.
type scroller struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	until  time.Time
	gen    int
}

// begin makes a new run, ending any earlier one. It returns the run's
// number, to end it by.
func (s *scroller) begin(cancel context.CancelFunc, until time.Time) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
	s.gen++
	s.cancel, s.until = cancel, until
	return s.gen
}

// finish clears run gen when it ends by itself, unless a newer one replaced it.
func (s *scroller) finish(gen int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gen == gen && s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
}

// stop ends the run, and reports whether there was one.
func (s *scroller) stop() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	was := s.cancel != nil
	if was {
		s.cancel()
		s.cancel = nil
	}
	return was
}

func (s *scroller) active() (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.until, s.cancel != nil
}

// ScrollActive reports whether a "keep scrolling" run is going.
func (p *Pipeline) ScrollActive() bool { _, ok := p.scr.active(); return ok }

type scrollContext struct{ exp time.Time }

func (scrollContext) Name() string { return "scrolling" }
func (scrollContext) Accepts(text string) bool {
	_, ok := handsfree.ParseScrollStop(text)
	return ok
}
func (c scrollContext) Expires() time.Time { return c.exp }

// ScrollContext is the open follow-up context of a "keep scrolling" run, or
// nil: "stop" may be said without the wake word while it goes. The follow-up
// window (#120) asks it which words to accept.
func (p *Pipeline) ScrollContext() handsfree.FollowContext {
	until, ok := p.scr.active()
	if !ok {
		return nil
	}
	return scrollContext{exp: until}
}

// scrollTerminal says whether the focused app is a terminal, from the input's
// own report or the accessibility role.
func (p *Pipeline) scrollTerminal(ctx context.Context) bool {
	if ed, ok := p.d.Platform.Input().(platform.InputEditing); ok && ed.FocusedTerminal(ctx) {
		return true
	}
	a, ok := p.d.Platform.(platform.Accessibility)
	if !ok {
		return false
	}
	el, err := a.Focused(ctx)
	if err != nil {
		return false
	}
	p.mu.Lock()
	isTerm := p.cfg.HandsFree.IsTerminal
	p.mu.Unlock()
	return el.Role == platform.RoleTerminal || (isTerm != nil && isTerm(el.App, string(el.Role)))
}

// scrollEnv is what the engine needs for one command. Keys come from the
// shared key sender, so scrolling works with screen control off.
func (p *Pipeline) scrollEnv() handsfree.ScrollEnv {
	p.mu.Lock()
	hc := p.cfg.HandsFree
	p.mu.Unlock()
	env := handsfree.ScrollEnv{
		Terminal:   p.scrollTerminal,
		Guard:      hc.Guard,
		IsTerminal: hc.IsTerminal,
		Config:     hc.Scroll,
		Deny:       p.denyList(),
	}
	if a, ok := p.d.Platform.(platform.Accessibility); ok {
		env.A11y = a
	}
	if k, ok := p.d.Platform.Input().(platform.InputKeys); ok {
		env.Keys = k
	}
	return env
}

// runScroll does a parsed command and returns the words to speak, usually
// none: the result is on the screen. A "keep scrolling" command presses its
// first step, then goes on in the background until "stop", the break-glass
// stop or the time limit; it never holds the pipeline.
func (p *Pipeline) runScroll(ctx context.Context, cmd handsfree.ScrollCommand) (string, error) {
	p.scr.stop() // a new command ends a run; it is usually the same direction again
	p.fb.Invalidate()
	env := p.scrollEnv()
	if !cmd.Keep {
		rep, err := env.Do(ctx, cmd)
		return rep.Say, err
	}
	rep, err := env.Step(ctx, cmd)
	if err != nil || rep.Refused {
		return rep.Say, err
	}
	every, limit := env.Config.StepEvery(), env.Config.MaxRun()
	runCtx, cancel := context.WithTimeout(p.ctx, limit)
	gen := p.scr.begin(cancel, time.Now().Add(limit))
	p.wg.Go(func() {
		defer p.scr.finish(gen)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-runCtx.Done():
				return
			case <-t.C:
			}
			if rep, err := env.Step(runCtx, cmd); err != nil || rep.Refused {
				return
			}
		}
	})
	return "", nil
}

// ScrollRule matches the scroll and page commands: "scroll down", "scroll up
// a bit", "scroll to the top", "page down", "next field", "keep scrolling".
// It sits after PressRule ("press page down" is a key chord) and before the
// edit rules. None of its phrases is "next" or "stop" alone, which stay media
// commands; "stop scrolling" ends a run, or says there is none.
func ScrollRule() FastRule {
	return FastRule{Name: "scroll", Permission: plugins.Act, Match: func(text string) (FastAction, bool) {
		if bare, ok := handsfree.ParseScrollStop(text); ok && !bare {
			return func(_ context.Context, p *Pipeline) (string, error) {
				if p.scr.stop() {
					return "", nil
				}
				return "I'm not scrolling.", nil
			}, true
		}
		cmd, ok := handsfree.ParseScroll(text)
		if !ok {
			return nil, false
		}
		return func(ctx context.Context, p *Pipeline) (string, error) { return p.runScroll(ctx, cmd) }, true
	}}
}

// ScrollStopRule matches a bare "stop" while a "keep scrolling" run goes,
// ahead of the media rule that takes "stop" for pause. With no run it does not
// apply, and "stop" is pause as before.
func ScrollStopRule() FastRule {
	return FastRule{Name: "scroll_stop", Permission: plugins.Act,
		When: func(p *Pipeline) bool { return p.ScrollActive() },
		Match: func(text string) (FastAction, bool) {
			if _, ok := handsfree.ParseScrollStop(text); !ok {
				return nil, false
			}
			return func(_ context.Context, p *Pipeline) (string, error) { p.scr.stop(); return "", nil }, true
		}}
}

// uiScrollTool exposes scrolling to the AI.
type uiScrollTool struct{ p *Pipeline }

func (uiScrollTool) Spec() plugins.ToolSpec {
	return plugins.ToolSpec{
		Name: UIScrollTool,
		Description: "Scroll or move through the focused app: down, up, to the top or bottom, a page at a time, or to the " +
			"next or previous form field. Optionally a little or a lot, or keep going until the user says stop. " +
			"It uses keys the focused app understands; it never types text.",
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"direction":{"type":"string","enum":["down","up","top","bottom","page_down","page_up","next_field","previous_field"]},` +
			`"amount":{"type":"string","enum":["little","normal","lot"],"description":"How far, for down and up. Default normal."},` +
			`"keep":{"type":"boolean","description":"Keep scrolling down or up until the user says stop."}},` +
			`"required":["direction"]}`),
		Permission: plugins.Act,
		Drives:     true, // screen-driving: asks again once untrusted content is in the task (ADR-0046 section 9)
	}
}

func (t uiScrollTool) Run(ctx context.Context, args json.RawMessage) (plugins.Result, error) {
	var a struct {
		Direction string `json:"direction"`
		Amount    string `json:"amount"`
		Keep      bool   `json:"keep"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return plugins.Result{Text: "direction is required", IsError: true}, nil
	}
	dirs := map[string]handsfree.ScrollDir{
		"down": handsfree.ScrollDown, "up": handsfree.ScrollUp, "top": handsfree.ScrollTop, "bottom": handsfree.ScrollBottom,
		"page_down": handsfree.ScrollPageDown, "page_up": handsfree.ScrollPageUp,
		"next_field": handsfree.ScrollNextField, "previous_field": handsfree.ScrollPrevField,
	}
	dir, ok := dirs[strings.ToLower(a.Direction)]
	if !ok {
		return plugins.Result{Text: "direction must be down, up, top, bottom, page_down, page_up, next_field or previous_field", IsError: true}, nil
	}
	cmd := handsfree.ScrollCommand{Dir: dir, Keep: a.Keep}
	switch strings.ToLower(a.Amount) {
	case "", "normal":
	case "little":
		cmd.Amount = handsfree.AmountLittle
	case "lot":
		cmd.Amount = handsfree.AmountLot
	default:
		return plugins.Result{Text: "amount must be little, normal or lot", IsError: true}, nil
	}
	if cmd.Keep && !cmd.Keepable() {
		return plugins.Result{Text: "keep works only with down and up", IsError: true}, nil
	}
	say, err := t.p.runScroll(ctx, cmd)
	if err != nil {
		return plugins.Result{}, err
	}
	if say != "" {
		return plugins.Result{Text: say, IsError: true}, nil
	}
	return plugins.Result{Text: "Done."}, nil
}
