package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/irobinson010/footman/internal/handsfree"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/plugins"
)

// Spoken key chords (ADR-0046 section 5): "press control T", "press alt tab",
// "press control shift T then escape", "press down five times".

// UIPressTool is the name of the built-in tool that presses key chords for
// the AI, for requests the fast path did not recognize as said.
const UIPressTool = "ui_press"

// KeysConfig is the settings of the spoken key commands (config keys.deny).
type KeysConfig struct {
	// Deny lists the chords never pressed by voice, as
	// handsfree.NewDenyList reads them. Nil means handsfree.DefaultDeny.
	// Footman's own hotkeys are always denied as well.
	Deny []string
}

// SetKeys changes the key command settings while running.
func (p *Pipeline) SetKeys(c KeysConfig) {
	p.mu.Lock()
	p.cfg.Keys = c
	p.mu.Unlock()
}

// denyList is the chords never pressed by voice: the configured list, and
// always Footman's own hotkeys, which would start or stop listening.
func (p *Pipeline) denyList() handsfree.DenyList {
	p.mu.Lock()
	deny := p.cfg.Keys.Deny
	p.mu.Unlock()
	if deny == nil {
		deny = handsfree.DefaultDeny
	}
	all := append([]string(nil), deny...)
	for _, h := range []string{p.cfg.DictateHotkey, p.cfg.CommandHotkey, p.cfg.StopHotkey} {
		if h != "" {
			all = append(all, h)
		}
	}
	return handsfree.NewDenyList(all)
}

// PressRule matches "press <keys>" and "hit <keys>", such as "press control
// shift T then escape" or "press down five times". Only a phrase that starts
// with the verb and is wholly keys is matched, so "press the Save button" and
// ordinary questions fall through to the next rule or the AI.
func PressRule() FastRule {
	return FastRule{Name: "press", Permission: plugins.Act, Match: func(text string) (FastAction, bool) {
		seq, err := handsfree.ParseCommand(text)
		if err != nil {
			return nil, false
		}
		return func(ctx context.Context, p *Pipeline) (string, error) {
			reply, _, err := p.pressKeys(ctx, seq, false)
			return reply, err
		}, true
	}}
}

// pressPlan is what pressing a sequence can cause, as the permission gate and
// the speaker policy weigh it (ADR-0046 section 5).
type pressPlan struct {
	// level is Act, Outward or Destructive.
	level plugins.Permission
	// why says what the keys would do, for the confirmation.
	why string
	// note is said after the press when a risk could not be checked.
	note string
}

// planPress classifies seq by its chords and, where the accessibility layer
// knows it, by the focused app: a send chord or a run dialog is Outward; a
// closing chord is Destructive when the focused window has unsaved changes,
// and Act with a note when that cannot be told; a plain Enter in a known chat
// or mail compose field is Outward when the AI presses it (byAI), and Act when
// the owner said "press enter" themselves. Everything else is Act.
func (p *Pipeline) planPress(ctx context.Context, seq handsfree.Sequence, byAI bool) pressPlan {
	plan := pressPlan{level: plugins.Act}
	switch seq.Classify() {
	case handsfree.ChordSend:
		plan.level, plan.why = plugins.Outward, "This sends what is being written."
	case handsfree.ChordRun:
		plan.level, plan.why = plugins.Outward, "This opens a run dialog, which starts programs."
	case handsfree.ChordClose:
		if u, ok := p.d.Platform.(platform.UnsavedChanges); ok {
			if unsaved, known := u.FocusedUnsaved(ctx); known {
				if unsaved {
					plan.level, plan.why = plugins.Destructive, "This closes a window that has unsaved changes."
				}
				return plan
			}
		}
		plan.note = " I can't tell whether there was unsaved work."
	}
	if plan.level == plugins.Act && byAI && seq.HasPlainEnter() {
		switch {
		case seq.MovesFocus():
			// The focus read now says nothing about where a later Enter lands.
			plan.level, plan.why = plugins.Outward, "Enter after a key that may change the focus could send a message."
		case p.composeFocused(ctx):
			plan.level, plan.why = plugins.Outward, "Enter sends the message in this chat or mail field."
		}
	}
	return plan
}

// composeFocused reports whether the focused element is a text field of a
// known chat or mail app, where Enter sends. It reads metadata only.
func (p *Pipeline) composeFocused(ctx context.Context) bool {
	a, ok := p.d.Platform.(platform.Accessibility)
	if !ok {
		return false
	}
	el, err := a.Focused(ctx)
	if err != nil || el.Sensitive {
		return false
	}
	p.mu.Lock()
	c := p.cfg.HandsFree.Compose
	p.mu.Unlock()
	return c.Compose(el.App, el.Window, string(el.Role))
}

// pressKeys presses seq in the focused app. byAI is whether the AI's ui_press
// asked: its gate has already weighed the chords (uiPressTool.CallSpec), while
// the owner's own spoken "press ..." is never asked about, only held to the
// speaker policy at the chords' level. refused says the keys were not sent on
// purpose (a denied chord, a voice that may not, a "no" to Enter in a
// terminal, a desktop that cannot press keys); reply then says why, in words
// to speak.
func (p *Pipeline) pressKeys(ctx context.Context, seq handsfree.Sequence, byAI bool) (reply string, refused bool, err error) {
	p.fb.Invalidate() // pressed keys move the caret or change the text
	if combo, denied := p.denyList().FirstDenied(seq); denied {
		return "I never press " + handsfree.SpokenCombo(combo) + " by voice.", true, nil
	}
	in := p.d.Platform.Input()
	k, ok := in.(platform.InputKeys)
	if !ok {
		return "This desktop can't press keys for me yet.", true, nil
	}
	plan := p.planPress(ctx, seq, byAI)
	if !byAI {
		if err := p.voiceAllows(ctx, plan.level, false); err != nil {
			if isVoiceRefusal(err) {
				return voiceRefusal(err), true, nil
			}
			return "", false, err
		}
	}
	// Enter runs the command in a terminal (ADR-0032), so it is asked about
	// first, whatever the permission policy says; a voice "yes" is enough.
	if ed, ok := in.(platform.InputEditing); ok && seq.HasEnter() && ed.FocusedTerminal(ctx) {
		spec := plugins.ToolSpec{Name: UIPressTool, Permission: plugins.Outward, AlwaysConfirm: true}
		args, _ := json.Marshal(map[string]string{"command": "press enter in the terminal"})
		if _, err := p.decide(ctx, spec, args, false); err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return "", false, cerr
			}
			return "Not sent: Enter would run a command in the terminal.", true, nil
		}
	}
	if err := handsfree.Send(ctx, k, seq); err != nil {
		if errors.Is(err, context.Canceled) {
			return "", false, err
		}
		return "", false, fmt.Errorf("press %s: %w", seq.Spoken(), err)
	}
	return "Pressed " + strings.ToLower(seq.Spoken()) + "." + plan.note, false, nil
}

// uiPressTool exposes key chords to the AI.
type uiPressTool struct{ p *Pipeline }

func (uiPressTool) Spec() plugins.ToolSpec {
	return plugins.ToolSpec{
		Name: UIPressTool,
		Description: "Press keys in the focused app, such as \"control T\", \"alt tab\", \"escape\", \"page down\" or " +
			"\"control shift T then escape\". Modifiers are control, shift, alt and super. Separate chords with \"then\". " +
			"Add a count to repeat one: \"down five times\". Use it for key presses the user asks for; do not use it to type text.",
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"keys":{"type":"string","description":"The keys as the user would say them after \"press\", such as \"control shift T then escape\"."}},"required":["keys"]}`),
		Permission: plugins.Act,
		Drives:     true, // screen-driving: asks again once untrusted content is in the task (ADR-0046 §9)
	}
}

// CallSpec implements CallSpecer: the spec the permission gate sees for one
// call. Chords that send or open a run dialog are Outward, and a closing chord
// is Destructive when the focused window has unsaved changes (see planPress),
// so the owner is asked, with what the keys would do in the confirmation. A
// press that cannot be classified is the plain Act spec.
func (t uiPressTool) CallSpec(args json.RawMessage, _ bool) plugins.ToolSpec {
	spec := t.Spec()
	var a struct {
		Keys string `json:"keys"`
	}
	if json.Unmarshal(args, &a) != nil {
		return spec
	}
	seq, err := handsfree.Parse(a.Keys)
	if err != nil {
		return spec
	}
	// The gate has no context to give: reading the focused element's
	// metadata is quick, but never let it hold up the turn.
	ctx, cancel := context.WithTimeout(context.Background(), planTimeout)
	defer cancel()
	plan := t.p.planPress(ctx, seq, true)
	if plan.level == plugins.Act {
		return spec
	}
	spec.Permission = plan.level
	spec.Ask = &plugins.AskText{
		Title:     "Press these keys?",
		Detail:    "Press " + seq.Spoken() + " in the focused app. " + plan.why,
		Reason:    plan.why,
		Question:  "Shall I press " + strings.ToLower(seq.Spoken()) + "?",
		ClickLine: "That key press needs a click. It's on screen for you to check.",
	}
	return spec
}

// planTimeout bounds the accessibility read that classifies a press for the
// gate.
const planTimeout = 2 * time.Second

func (t uiPressTool) Run(ctx context.Context, args json.RawMessage) (plugins.Result, error) {
	var a struct {
		Keys string `json:"keys"`
	}
	if err := json.Unmarshal(args, &a); err != nil || strings.TrimSpace(a.Keys) == "" {
		return plugins.Result{Text: "keys is required", IsError: true}, nil
	}
	seq, err := handsfree.Parse(a.Keys)
	if err != nil {
		return plugins.Result{Text: err.Error(), IsError: true}, nil
	}
	reply, refused, err := t.p.pressKeys(ctx, seq, true)
	if err != nil {
		return plugins.Result{}, err
	}
	return plugins.Result{Text: reply, IsError: refused}, nil
}
