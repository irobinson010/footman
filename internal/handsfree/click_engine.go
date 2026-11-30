package handsfree

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/textedit"
)

// The click engine (ADR-0046 section 4, ADR-0063): turns a ClickCommand into
// an action on one element of the active window through
// platform.Accessibility, with the candidate flow ("Send, or Send later?"),
// the risky-label confirmation and the safety rules of section 9. Like the
// text engine it knows nothing of the pipeline: everything it needs from the
// host comes in through ClickEnv. It uses no pointer: the numbered overlay
// and pointer clicks are #119.

// ClickConfig holds the handsfree.* settings of click by name.
type ClickConfig struct {
	// Risky is handsfree.risky_labels: the labels that ask first.
	Risky RiskyLabels
	// TTL is how long a candidate list stays open; 0 means DefaultPendingTTL.
	TTL time.Duration
	// Max bounds the walk of the window; 0 means the platform default.
	Max int
}

// ClickConfirmation describes a risky click the host must ask about.
type ClickConfirmation struct {
	Risk   Risk
	Action ClickAction
	Label  string // the element's name: screen text
	Role   string
	App    string
	Window string
	// Number is the badge of the numbered overlay (ADR-0068), 0 for a
	// click by name.
	Number int
}

// ClickEnv is what the engine needs from its host, built per command.
type ClickEnv struct {
	A11y   platform.Accessibility
	Config ClickConfig
	// Guard decides what is sensitive; nil still honors the platform's own
	// Sensitive flag and the password role.
	Guard Guard
	// IsTerminal says whether an app or role is a terminal; elements of a
	// terminal are never clicked.
	IsTerminal func(app, role string) bool
	// Confirm asks about an Outward or Destructive click and reports the
	// answer. nil refuses every risky click.
	Confirm func(ctx context.Context, c ClickConfirmation) (bool, error)
	// Now stamps the open list; nil is time.Now.
	Now func() time.Time
}

func (e ClickEnv) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

func (e ClickEnv) ttl() time.Duration {
	if e.Config.TTL > 0 {
		return e.Config.TTL
	}
	return DefaultPendingTTL
}

type clickPending struct {
	fuzzy bool // one fuzzy match waiting for yes; else a list waiting for "the second one"
	cmd   ClickCommand
	cands []platform.Element
	list  *textedit.Candidates // over cands, in reading order
	exp   time.Time
}

// ClickEngine runs click-by-name commands. Its only state is the open
// candidate list, the follow-up context of #120.
type ClickEngine struct {
	doMu sync.Mutex // serializes Do and Answer

	mu   sync.Mutex // guards pend
	pend *clickPending
}

// NewClickEngine returns an engine with nothing open.
func NewClickEngine() *ClickEngine { return &ClickEngine{} }

type clickContext struct {
	fuzzy bool
	exp   time.Time
}

func (c clickContext) Name() string {
	if c.fuzzy {
		return "confirm"
	}
	return "candidates"
}
func (c clickContext) Expires() time.Time { return c.exp }

// Accepts is the small vocabulary of the open question: "the second one",
// "the last one", "no", "cancel" for a list; "yes", "no", "cancel" for a
// close match.
func (c clickContext) Accepts(text string) bool {
	r, ok := ParseReply(text)
	return ok && c.accepts(r)
}

func (c clickContext) accepts(r Reply) bool {
	switch r.Kind {
	case ReplyNo, ReplyCancel:
		return true
	case ReplyYes:
		return c.fuzzy
	case ReplyNth, ReplyLast:
		return !c.fuzzy
	}
	return false
}

// Context returns the open follow-up context, or nil.
func (e *ClickEngine) Context() FollowContext { return e.ContextAt(time.Now()) }

// ContextAt is Context at a given time.
func (e *ClickEngine) ContextAt(now time.Time) FollowContext {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.pend == nil || now.After(e.pend.exp) {
		return nil
	}
	return clickContext{fuzzy: e.pend.fuzzy, exp: e.pend.exp}
}

// Reset closes the open list: the break-glass stop, a new command of another
// engine.
func (e *ClickEngine) Reset() {
	e.mu.Lock()
	e.pend = nil
	e.mu.Unlock()
}

func (e *ClickEngine) setPending(p *clickPending) {
	e.mu.Lock()
	e.pend = p
	e.mu.Unlock()
}

func (e *ClickEngine) takePending(now time.Time) *clickPending {
	e.mu.Lock()
	defer e.mu.Unlock()
	p := e.pend
	if p != nil && now.After(p.exp) {
		e.pend = nil
		return nil
	}
	return p
}

// clickFailure turns a platform error into a refusal where it is one.
func clickFailure(err error) (EditReply, error) {
	switch {
	case errors.Is(err, platform.ErrSensitive):
		return refuse("That's a sensitive control, so I leave it alone."), nil
	case errors.Is(err, platform.ErrUnsupported):
		return refuse("I can't do that here. Try 'show numbers'."), nil
	case errors.Is(err, platform.ErrNotFound):
		return refuse("That control is gone. Say it again."), nil
	}
	return EditReply{}, err
}

// pool gathers the clickable elements of the active window, without the ones
// the guard of ADR-0046 section 9 forbids. skipped counts those it dropped.
func (e *ClickEngine) pool(ctx context.Context, env ClickEnv) (els []platform.Element, truncated bool, skipped int, err error) {
	res, err := env.A11y.Actionable(ctx, platform.ActionableQuery{Max: env.Config.Max})
	if err != nil {
		return nil, false, 0, err
	}
	for _, el := range res.Elements {
		if clickForbidden(env, el) {
			skipped++
			continue
		}
		els = append(els, el)
	}
	return els, res.Truncated, skipped, nil
}

// clickForbidden applies the sensitive-element, denied-app and terminal rules.
func clickForbidden(env ClickEnv, el platform.Element) bool {
	role := string(el.Role)
	switch {
	case el.Sensitive || el.Role == platform.RolePassword || el.Role == platform.RoleTerminal:
		return true
	case env.Guard != nil && (env.Guard.SensitiveElement(el.App, role, el.Name) || env.Guard.SensitiveWindow(el.App, el.Window)):
		return true
	case env.IsTerminal != nil && env.IsTerminal(el.App, role):
		return true
	}
	return false
}

// match finds the elements whose names match the spoken name, at the strictest
// tier that has any (exact, then speech-tolerant, then fuzzy), in reading
// order. The role word filters first; if nothing of that role matches it is
// dropped, since a link styled as a button is still what was meant.
func match(pool []platform.Element, cmd ClickCommand) ([]platform.Element, textedit.Tier) {
	roles := rolesOf(cmd.Role)
	if len(roles) > 0 {
		var of []platform.Element
		for _, el := range pool {
			if slices.Contains(roles, el.Role) {
				of = append(of, el)
			}
		}
		if got, t := matchName(of, cmd.Name); len(got) > 0 {
			return got, t
		}
		if cmd.Name == "" {
			return nil, 0
		}
	}
	return matchName(pool, cmd.Name)
}

func matchName(els []platform.Element, name string) ([]platform.Element, textedit.Tier) {
	if name == "" {
		return els, textedit.TierExact
	}
	best := textedit.TierFuzzy + 1
	var got []platform.Element
	for _, el := range els {
		if el.Name == "" {
			continue
		}
		res := textedit.Find(textedit.FromString(el.Name), name, textedit.Opts{Limit: 1})
		if len(res.Hits) == 0 {
			continue
		}
		switch {
		case res.Tier < best:
			best, got = res.Tier, []platform.Element{el}
		case res.Tier == best:
			got = append(got, el)
		}
	}
	if len(got) == 0 {
		return nil, 0
	}
	return got, best
}

// Do runs a command. A command that finds several elements, or one close
// match, leaves a question open for Answer.
func (e *ClickEngine) Do(ctx context.Context, env ClickEnv, cmd ClickCommand) (EditReply, error) {
	e.doMu.Lock()
	defer e.doMu.Unlock()
	e.setPending(nil)
	if env.A11y == nil {
		return refuse("I can't see the screen on this desktop yet."), nil
	}
	els, truncated, skipped, err := e.pool(ctx, env)
	if err != nil {
		return clickFailure(err)
	}
	cands, tier := match(els, cmd)
	switch {
	case len(cands) == 0 && len(els) == 0 && skipped > 0:
		return refuse("I leave that window alone."), nil
	case len(cands) == 0 && len(els) == 0:
		return refuse("I can't see anything to click here."), nil
	case len(cands) == 0:
		say := "I can't find that here."
		if truncated {
			say = "I can't find that in the first controls of this window."
		}
		return EditReply{Say: say, Refused: true}, nil
	}
	if cmd.Nth != 0 {
		n := cmd.Nth
		if n == nthLast {
			n = len(cands)
		}
		if n < 1 || n > len(cands) {
			return refuse(fmt.Sprintf("There are only %s.", countWord(len(cands)))), nil
		}
		return e.perform(ctx, env, cands[n-1], cmd)
	}
	if len(cands) == 1 && tier != textedit.TierFuzzy {
		return e.perform(ctx, env, cands[0], cmd)
	}
	p := &clickPending{cmd: cmd, cands: cands, exp: env.now().Add(env.ttl())}
	if len(cands) == 1 {
		p.fuzzy = true
		e.setPending(p)
		return EditReply{Say: "Did you mean " + short(cands[0].Name) + "?", Asks: true, Safe: "One close match; asked to confirm.", Matches: 1}, nil
	}
	hits := make([]textedit.Hit, len(cands))
	for i := range cands {
		hits[i] = textedit.Hit{Range: platform.TextRange{Start: i, End: i + 1}, Tier: tier}
	}
	p.list = textedit.NewCandidates(hits, 0) // nearest to 0 is reading order
	e.setPending(p)
	return EditReply{Say: which(cands), Asks: true, Safe: fmt.Sprintf("%d matches; asked which.", len(cands)), Matches: len(cands)}, nil
}

// Answer handles a word said into the open question: "the second one", "the
// last one", yes, no, cancel. It returns false when nothing is open.
func (e *ClickEngine) Answer(ctx context.Context, env ClickEnv, r Reply) (EditReply, bool, error) {
	e.doMu.Lock()
	defer e.doMu.Unlock()
	p := e.takePending(env.now())
	if p == nil {
		return EditReply{}, false, nil
	}
	if r.Kind == ReplyNo || r.Kind == ReplyCancel {
		e.setPending(nil)
		return EditReply{Say: "OK."}, true, nil
	}
	if env.A11y == nil {
		e.setPending(nil)
		return refuse("I can't see the screen on this desktop yet."), true, nil
	}
	again := func() (EditReply, bool, error) {
		p.exp = env.now().Add(env.ttl())
		e.setPending(p)
		return EditReply{Say: which(p.cands), Asks: true, Safe: "Asked which."}, true, nil
	}
	if p.fuzzy {
		if r.Kind != ReplyYes {
			p.exp = env.now().Add(env.ttl())
			e.setPending(p)
			return EditReply{Say: "Say yes or no.", Asks: true}, true, nil
		}
		e.setPending(nil)
		rep, err := e.perform(ctx, env, p.cands[0], p.cmd)
		return rep, true, err
	}
	var (
		h  textedit.Hit
		ok bool
	)
	switch r.Kind {
	case ReplyNth:
		h, ok = p.list.Nth(r.N)
	case ReplyLast:
		h, ok = p.list.Last()
	default:
		return again()
	}
	if !ok {
		p.exp = env.now().Add(env.ttl())
		e.setPending(p)
		return EditReply{Say: fmt.Sprintf("There are only %s. Which one?", countWord(len(p.cands))), Asks: true, Safe: "Out of range; asked which."}, true, nil
	}
	e.setPending(nil)
	rep, err := e.perform(ctx, env, p.cands[h.Range.Start], p.cmd)
	return rep, true, err
}

// clickActions are the action names preferred for a click, in order.
var clickActions = []string{"click", "press", "activate", "open", "jump"}

// perform acts on el after checking it is still what was found: the same
// name, bounds and state (an element can go away between "which one?" and the
// answer), and not sensitive. A risky label asks first.
func (e *ClickEngine) perform(ctx context.Context, env ClickEnv, el platform.Element, cmd ClickCommand) (EditReply, error) {
	fresh, err := env.A11y.Element(ctx, el.Ref)
	if err != nil {
		return clickFailure(err)
	}
	if clickForbidden(env, fresh) {
		return refuse("That's a sensitive control, so I leave it alone."), nil
	}
	if fresh.Name != el.Name || !fresh.States.Has(platform.StateShowing|platform.StateEnabled) ||
		(!el.Bounds.Empty() && fresh.Bounds != el.Bounds) {
		return refuse("The window changed. Say it again."), nil
	}
	name := short(fresh.Name)
	noun := roleNoun(fresh.Role)
	if cmd.Action == ActTick || cmd.Action == ActUntick {
		checked := fresh.States.Has(platform.StateChecked)
		if checked == (cmd.Action == ActTick) {
			return EditReply{Say: fmt.Sprintf("%s is already %sed.", name, cmd.Action), Safe: "Already " + string(cmd.Action) + "ed."}, nil
		}
	}
	if cmd.Action != ActFocus {
		if risk := env.Config.Risky.Classify(fresh.Name); risk != RiskNone {
			if env.Confirm == nil {
				return refuse("I need to ask first, and I can't ask here."), nil
			}
			ok, err := env.Confirm(ctx, ClickConfirmation{Risk: risk, Action: cmd.Action, Label: fresh.Name,
				Role: string(fresh.Role), App: fresh.App, Window: fresh.Window})
			if err != nil {
				return EditReply{}, err
			}
			if !ok {
				return EditReply{Say: "OK, I didn't click it.", Refused: true}, nil
			}
		}
	}
	focus := cmd.Action == ActFocus
	if !focus && !fresh.Caps.Has(platform.CapAction) {
		// A text field has nothing to press; clicking it means focusing it.
		focus = fresh.Caps.Has(platform.CapComponent) && editableRole(fresh.Role)
	}
	if focus {
		if err := env.A11y.Focus(ctx, fresh.Ref); err != nil {
			return clickFailure(err)
		}
		return EditReply{Say: "Focused " + name + ".", Safe: "Focused " + noun + "."}, nil
	}
	if !fresh.Caps.Has(platform.CapAction) {
		return refuse("That has no click action. Try 'show numbers'."), nil
	}
	acts, err := env.A11y.Actions(ctx, fresh.Ref)
	if err != nil {
		return clickFailure(err)
	}
	act := ""
	for _, want := range clickActions {
		if slices.Contains(acts, want) {
			act = want
			break
		}
	}
	if act == "" && len(acts) > 0 {
		act = acts[0]
	}
	if act == "" {
		return refuse("That has no click action. Try 'show numbers'."), nil
	}
	if err := env.A11y.Do(ctx, fresh.Ref, act); err != nil {
		return clickFailure(err)
	}
	verb := map[ClickAction]string{ActClick: "Clicked", ActOpen: "Opened", ActTick: "Ticked", ActUntick: "Unticked"}[cmd.Action]
	return EditReply{Say: verb + " " + name + ".", Safe: verb + " " + noun + "."}, nil
}

func editableRole(r platform.Role) bool {
	return r == platform.RoleTextField || r == platform.RoleTextArea || r == platform.RoleComboBox
}

// short is an element name made fit to speak: one line, at most 40 characters.
func short(name string) string {
	name = strings.Join(strings.Fields(name), " ")
	if r := []rune(name); len(r) > 40 {
		return string(r[:40]) + "..."
	}
	return name
}

// roleNoun is the word for a role, with its article, for replies that must
// not carry screen text.
func roleNoun(r platform.Role) string {
	switch r {
	case platform.RoleButton:
		return "a button"
	case platform.RoleLink:
		return "a link"
	case platform.RoleCheckBox:
		return "a checkbox"
	case platform.RoleRadio:
		return "a radio button"
	case platform.RoleComboBox:
		return "a drop-down"
	case platform.RoleMenu, platform.RoleMenuItem:
		return "a menu item"
	case platform.RoleTab:
		return "a tab"
	case platform.RoleTextField, platform.RoleTextArea:
		return "a text field"
	}
	return "an item"
}

func pluralNoun(r platform.Role) string {
	noun := strings.TrimPrefix(strings.TrimPrefix(roleNoun(r), "an "), "a ")
	if strings.HasSuffix(noun, "box") {
		return noun + "es"
	}
	return noun + "s"
}

var countWords = []string{"none", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten"}

func countWord(n int) string {
	if n >= 0 && n < len(countWords) {
		return countWords[n]
	}
	return fmt.Sprint(n)
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	r := []rune(s)
	r[0] = []rune(strings.ToUpper(string(r[0])))[0]
	return string(r)
}

// which is the question spoken for several matches: "Send, or Send later?"
// when the names differ, "Two Reply buttons. The first one or the second
// one?" when they are the same. It always ends in a question mark, which opens
// the follow-up window.
func which(cands []platform.Element) string {
	n := len(cands)
	if n > 4 {
		return capitalize(countWord(n)) + " matches. Which one, like the third?"
	}
	same := true
	for _, c := range cands[1:] {
		if !strings.EqualFold(strings.Join(strings.Fields(c.Name), " "), strings.Join(strings.Fields(cands[0].Name), " ")) {
			same = false
		}
	}
	if same {
		ords := []string{"the first one", "the second one", "the third one", "the fourth one"}
		last := len(ords[:n]) - 1
		return fmt.Sprintf("%s %s %s. %s or %s?", capitalize(countWord(n)), short(cands[0].Name), pluralNoun(cands[0].Role),
			capitalize(strings.Join(ords[:last], ", ")), ords[last])
	}
	names := make([]string, n)
	for i, c := range cands {
		names[i] = short(c.Name)
	}
	return strings.Join(names[:n-1], ", ") + ", or " + names[n-1] + "?"
}
