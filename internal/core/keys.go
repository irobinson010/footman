package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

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
			reply, _, err := p.pressKeys(ctx, seq)
			return reply, err
		}, true
	}}
}

// pressKeys presses seq in the focused app. refused says the keys were not
// sent on purpose (a denied chord, a "no" to Enter in a terminal, a desktop
// that cannot press keys); reply then says why, in words to speak.
func (p *Pipeline) pressKeys(ctx context.Context, seq handsfree.Sequence) (reply string, refused bool, err error) {
	p.fb.Invalidate() // pressed keys move the caret or change the text
	if combo, denied := p.denyList().FirstDenied(seq); denied {
		return "I never press " + handsfree.SpokenCombo(combo) + " by voice.", true, nil
	}
	in := p.d.Platform.Input()
	k, ok := in.(platform.InputKeys)
	if !ok {
		return "This desktop can't press keys for me yet.", true, nil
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
	return "Pressed " + strings.ToLower(seq.Spoken()) + ".", false, nil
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
	reply, refused, err := t.p.pressKeys(ctx, seq)
	if err != nil {
		return plugins.Result{}, err
	}
	return plugins.Result{Text: reply, IsError: refused}, nil
}
