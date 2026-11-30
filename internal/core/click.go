package core

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/irobinson010/footman/internal/handsfree"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/plugins"
)

// Click by accessible name on the pipeline (ADR-0046 section 4, ADR-0063):
// the fast-path rules for "click Send", "press the Save button", "focus the
// search box", "click the second Reply" and the answers to "Send, or Send
// later?", and the ui_click tool the AI can call. The grammar and the engine
// live in internal/handsfree; this file plugs them into the pipeline.

// UIClickTool is the name the permission gate, the action log and the AI know
// a click by name by.
const UIClickTool = "ui_click"

// hasAccessibility says whether the platform can click by name at all. Without
// it the click phrases are left to the AI, which says it cannot.
func (p *Pipeline) hasAccessibility() bool {
	_, ok := p.d.Platform.(platform.Accessibility)
	return ok
}

// clickEnv is what the engine needs for one command.
func (p *Pipeline) clickEnv() handsfree.ClickEnv {
	p.mu.Lock()
	hc := p.cfg.HandsFree
	p.mu.Unlock()
	env := handsfree.ClickEnv{
		Config:     hc.Click,
		Guard:      hc.Guard,
		IsTerminal: hc.IsTerminal,
		Confirm:    p.confirmClick,
		Now:        p.cfg.Now,
	}
	if a, ok := p.d.Platform.(platform.Accessibility); ok {
		env.A11y = a
	}
	return env
}

// confirmClick asks about a click whose label is risky through the permission
// gate: Outward for send, submit, post and the like (a voice yes is allowed),
// Destructive for delete, remove and the like (click only). Whatever the
// policy, the gate sees the level of this label, not of the rule. A refusal
// for any reason is a no.
func (p *Pipeline) confirmClick(ctx context.Context, c handsfree.ClickConfirmation) (bool, error) {
	level := plugins.Outward
	if c.Risk == handsfree.RiskDestructive {
		level = plugins.Destructive
	}
	spec := plugins.ToolSpec{Name: UIClickTool, Permission: level, Drives: true}
	m := map[string]any{
		"action": string(c.Action), "name": c.Label, "role": c.Role, "app": c.App, "window": c.Window,
	}
	if c.Number > 0 {
		m["number"] = c.Number
	}
	args, _ := json.Marshal(m)
	if _, err := p.decide(ctx, spec, args, false); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return false, cerr
		}
		return false, nil
	}
	return true, nil
}

// runClick does a parsed command. Starting a click drops an open text-edit
// list, so a later "yes" cannot answer the wrong question.
func (p *Pipeline) runClick(ctx context.Context, cmd handsfree.ClickCommand) (string, error) {
	p.edit.Reset()
	p.fb.Invalidate() // the click may move the caret
	rep, err := p.click.Do(ctx, p.clickEnv(), cmd)
	if err != nil {
		return "", err
	}
	return p.editSay(ctx, rep), nil
}

// SetClick changes the click-by-name settings while running.
func (p *Pipeline) SetClick(c handsfree.ClickConfig) {
	p.mu.Lock()
	p.cfg.HandsFree.Click = c
	p.mu.Unlock()
}

// ClickContext is the open follow-up context of click by name (a list of
// candidates or a close match to confirm), or nil. The follow-up window (#120)
// asks it which words to accept without the wake word.
func (p *Pipeline) ClickContext() handsfree.FollowContext { return p.click.Context() }

// ClickRule matches "click Send", "press the Save button", "tap the second
// Reply", "focus the search box", "open the File menu", "tick Remember me".
// It sits after PressRule, so a phrase that is wholly keys ("press control T",
// "press tab") is a key chord and "press the Save button" is not (ADR-0063),
// and before OpenRule, so "open the File menu" is not an app called that.
func ClickRule() FastRule {
	return FastRule{Name: "click", Permission: plugins.Act,
		When: func(p *Pipeline) bool { return p.hasAccessibility() },
		Match: func(text string) (FastAction, bool) {
			cmd, ok := handsfree.ParseClick(text)
			if !ok {
				return nil, false
			}
			return func(ctx context.Context, p *Pipeline) (string, error) { return p.runClick(ctx, cmd) }, true
		}}
}

// ClickReplyRule matches the answers to an open click question: "the second
// one", "the last one", yes, no, cancel. It applies only while one is open,
// ahead of the rules these words would otherwise belong to.
func ClickReplyRule() FastRule {
	return FastRule{Name: "click_reply", Permission: plugins.Act,
		When: func(p *Pipeline) bool { return p.click.Context() != nil },
		Match: func(text string) (FastAction, bool) {
			r, ok := handsfree.ParseReply(text)
			// Only words the open question takes: "next" still means next
			// track, and "the first one in the document" is for the editor.
			if !ok || !slices.Contains([]handsfree.ReplyKind{handsfree.ReplyYes, handsfree.ReplyNo, handsfree.ReplyCancel,
				handsfree.ReplyNth, handsfree.ReplyLast}, r.Kind) {
				return nil, false
			}
			return func(ctx context.Context, p *Pipeline) (string, error) {
				rep, ok, err := p.click.Answer(ctx, p.clickEnv(), r)
				if err != nil || !ok {
					return "", err
				}
				return p.editSay(ctx, rep), nil
			}, true
		}}
}

// uiClickTool exposes click by name to the AI. It shares the engine, and so
// the open candidate list, with the fast path: after "which one?" the owner
// answers "the second one". Its results never carry element names.
type uiClickTool struct{ p *Pipeline }

func (uiClickTool) Spec() plugins.ToolSpec {
	return plugins.ToolSpec{
		Name: UIClickTool,
		Description: "Click or focus a control in the active window by its accessible name, such as the \"Send\" button, " +
			"the \"File\" menu or the search box. With several matches it asks the user which one. " +
			"Buttons that send, submit, post, pay, delete or remove ask the user to confirm first. " +
			"Use it only for what the user asked for.",
		Schema: json.RawMessage(`{"type":"object","properties":{` +
			`"name":{"type":"string","description":"The control's name as the user said it, without the role word, such as \"Save\"."},` +
			`"action":{"type":"string","enum":["click","focus","open","tick","untick"],"description":"Default click. Use focus for a text field, open for a menu or tab, tick or untick for a check box."},` +
			`"role":{"type":"string","enum":["button","link","tab","menu","menu item","checkbox","radio","combo box","text box","list item"],"description":"The kind of control, if the user said it."},` +
			`"number":{"type":"integer","description":"Which one when several share the name, counting from 1 in reading order, or -1 for the last."}},` +
			`"required":["name"]}`),
		Permission: plugins.Act,
		Drives:     true, // screen-driving: asks again once untrusted content is in the task (ADR-0046 section 9)
	}
}

func (t uiClickTool) Run(ctx context.Context, args json.RawMessage) (plugins.Result, error) {
	var a struct {
		Name   string `json:"name"`
		Action string `json:"action"`
		Role   string `json:"role"`
		Number int    `json:"number"`
	}
	if err := json.Unmarshal(args, &a); err != nil || strings.TrimSpace(a.Name) == "" {
		return plugins.Result{Text: "name is required", IsError: true}, nil
	}
	cmd := handsfree.ClickCommand{Action: handsfree.ClickAction(strings.ToLower(a.Action)), Name: strings.TrimSpace(a.Name), Role: strings.ToLower(a.Role), Nth: a.Number}
	switch cmd.Action {
	case "":
		cmd.Action = handsfree.ActClick
	case handsfree.ActClick, handsfree.ActFocus, handsfree.ActOpen, handsfree.ActTick, handsfree.ActUntick:
	default:
		return plugins.Result{Text: "action must be click, focus, open, tick or untick", IsError: true}, nil
	}
	p := t.p
	p.edit.Reset()
	p.fb.Invalidate() // the click may move the caret
	rep, err := p.click.Do(ctx, p.clickEnv(), cmd)
	if err != nil {
		return plugins.Result{}, err
	}
	say := rep.Say
	if rep.Safe != "" {
		say = rep.Safe
	}
	return plugins.Result{Text: say, IsError: rep.Refused}, nil
}
