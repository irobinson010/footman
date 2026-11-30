package core

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/irobinson010/footman/internal/dictation"
	"github.com/irobinson010/footman/internal/handsfree"
	"github.com/irobinson010/footman/internal/speech"
)

// The context window (ADR-0065, ADR-0046 section 5, #120): one follow-up
// mechanism for every open question. While a candidate list, a yes/no
// question or an offer is open, the microphone hears the owner's answer with
// no wake word, for speech.followup.timeout, and accepts only what that open
// context accepts. Anything else is dropped silently, never reaches the AI,
// and closes the window. The window is the follow-up window of ADR-0047
// (same stream-offset rule, same guard); only what counts differs.

// DefaultFollowMinConfidence is the speech-to-text confidence below which
// speech in a context window is ignored (Config.FollowMinConfidence).
const DefaultFollowMinConfidence = 0.4

// stopPhrases close an open context at once, without the wake word. Closing
// is harmless, so unlike the break-glass stop (ADR-0017) it needs none.
var stopPhrases = []string{"stop", "stop it", "stop that"}

// ctxEntry is one open follow-up context and how to close it.
type ctxEntry struct {
	key   string
	c     handsfree.FollowContext
	reset func()
}

// openContexts lists the follow-up contexts that are open now.
func (p *Pipeline) openContexts() []ctxEntry {
	var out []ctxEntry
	if c := p.edit.Context(); c != nil {
		out = append(out, ctxEntry{"edit", c, p.edit.Reset})
	}
	if c := p.ClickContext(); c != nil {
		out = append(out, ctxEntry{"click", c, p.click.Reset})
	}
	if c := p.WindowsContext(); c != nil {
		out = append(out, ctxEntry{"windows", c, p.win.Reset})
	}
	if c := p.FilesContext(); c != nil {
		out = append(out, ctxEntry{"files", c, p.files.Reset})
	}
	if c := p.NumbersContext(); c != nil {
		out = append(out, ctxEntry{"numbers", c, p.num.Reset})
	}
	if c := p.offerContext(); c != nil {
		out = append(out, ctxEntry{"offer", c, p.clearOffer})
	}
	return out
}

// contextExpiries notes which contexts are open before a command, so the
// command's own are told from older ones.
func (p *Pipeline) contextExpiries() map[string]time.Time {
	m := map[string]time.Time{}
	for _, e := range p.openContexts() {
		m[e.key] = e.c.Expires()
	}
	return m
}

// activeContext is the context the window listens for: the most recent one.
func (p *Pipeline) activeContext() handsfree.FollowContext {
	var best handsfree.FollowContext
	for _, e := range p.openContexts() {
		if best == nil || e.c.Expires().After(best.Expires()) {
			best = e.c
		}
	}
	return best
}

// resetContexts closes every open context.
func (p *Pipeline) resetContexts() {
	for _, e := range p.openContexts() {
		e.reset()
	}
}

// armContextFollowUp is called after a command's reply was spoken. If the
// command opened or kept alive a context (an answer to an open one counts as
// keeping it alive), it becomes the only one (the others close) and a context
// window opens for it, which extends the time on each valid answer. It
// reports whether there is such a context, in which case the reply's question
// mark must not open an AI conversation window. Typed requests open none.
func (p *Pipeline) armContextFollowUp(ctx context.Context, before map[string]time.Time) bool {
	if typed, _ := ctx.Value(typedKey{}).(bool); typed {
		return false
	}
	answering, _ := ctx.Value(followUpKey{}).(bool)
	var best *ctxEntry
	entries := p.openContexts()
	for i, e := range entries {
		old, was := before[e.key]
		if answering || !was || !e.c.Expires().Equal(old) {
			if best == nil || e.c.Expires().After(best.c.Expires()) {
				best = &entries[i]
			}
		}
	}
	if best == nil {
		return false
	}
	for _, e := range entries {
		if e.key != best.key {
			e.reset() // the newest context wins
		}
	}
	p.openWindow(ctx, false, true)
	return true
}

// admitContextSpeech decides whether speech heard in a context window is
// handled. It is not when it is too uncertain, says stop or never mind (the
// contexts close), or is not what the open context accepts (silently: the
// window closes and the speech goes nowhere).
func (p *Pipeline) admitContextSpeech(t speech.Transcript, text string) bool {
	r := p.cfg.Router.Route(TriggerFollowUp, text).Text
	if inPhrases(r, stopPhrases) || closesFollowUp(r) {
		p.resetContexts()
		p.closeContextWindow()
		return false
	}
	floor := p.cfg.FollowMinConfidence
	if floor == 0 {
		floor = DefaultFollowMinConfidence
	}
	if floor > 0 && t.Confidence > 0 && t.Confidence < floor {
		p.closeContextWindow()
		return false
	}
	if c := p.activeContext(); c == nil || !c.Accepts(r) {
		p.closeContextWindow()
		return false
	}
	return true
}

// closeContextWindow closes the window with the closing cue.
func (p *Pipeline) closeContextWindow() {
	p.closeFollowUp()
	p.playCue(p.ctx, p.cfg.MissCue)
}

// ---- the notification offer ("Read it?") as a context ----

type offerContext struct{ exp time.Time }

func (offerContext) Name() string         { return "offer" }
func (c offerContext) Expires() time.Time { return c.exp }
func (offerContext) Accepts(text string) bool {
	return offerAccepts(text)
}

func offerAccepts(text string) bool {
	w := dropWords(dictation.NormWords(text), "please", "the", "to", "me", "out", "loud", "aloud")
	return slices.Contains(offerPhrases, strings.Join(w, " "))
}

func (p *Pipeline) offerContext() handsfree.FollowContext {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.nf.offer) == 0 || p.now().Sub(p.nf.offerAt) >= offerTTL {
		return nil
	}
	// The offer lasts offerTTL; the window is shorter, and "Alfred, read it"
	// still answers it afterwards.
	return offerContext{exp: p.nf.offerAt.Add(offerTTL)}
}

func (p *Pipeline) clearOffer() {
	p.mu.Lock()
	p.nf.offer = nil
	p.mu.Unlock()
}

// openOfferWindow opens the context window for a "Read it?" announcement,
// closing the other contexts.
func (p *Pipeline) openOfferWindow(ctx context.Context) {
	for _, e := range p.openContexts() {
		if e.key != "offer" {
			e.reset()
		}
	}
	p.openWindow(ctx, false, true)
}
