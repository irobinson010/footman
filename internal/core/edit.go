package core

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/irobinson010/footman/internal/dictation"
	"github.com/irobinson010/footman/internal/handsfree"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/plugins"
)

// Hands-free text editing on the pipeline (ADR-0046 section 3, ADR-0060): the
// fast-path rules for "replace brown with red", "select the last sentence",
// "the second one" and the rest, the text_* tools the AI can call, and the
// dictation.TextEditor seam of ADR-0045. The grammar and the engine live in
// internal/handsfree; this file only plugs them into the pipeline.

// HandsFreeConfig is the settings of hands-free text editing (config
// handsfree.*).
type HandsFreeConfig struct {
	// Edit is the large-edit limit, the replace-all limit and the edit mode.
	Edit handsfree.EditConfig
	// Click is the risky-label list of click by name (handsfree.risky_labels).
	Click handsfree.ClickConfig
	// Compose lists the chat and mail apps where a plain Enter in the message
	// field sends, so the AI's press of it asks (ADR-0046 section 5). The zero
	// value uses handsfree.DefaultComposeApps.
	Compose handsfree.ComposeConfig
	// Numbers is handsfree.max_numbers and handsfree.numbers_timeout.
	Numbers handsfree.NumbersConfig
	// Scroll is handsfree.scroll_lines and the "keep scrolling" timing.
	Scroll handsfree.ScrollConfig
	// Fallback is the recipes and the clipboard apps of editing without
	// accessibility (ADR-0069).
	Fallback handsfree.FallbackConfig
	// Guard decides which elements, windows and apps are sensitive:
	// permissions.NewGuard(cfg). Without one only the platform's own
	// password flag counts, which is never enough in a real daemon.
	Guard handsfree.Guard
	// IsTerminal says whether an app or role is a terminal, whose text is
	// never read: permissions.IsTerminal.
	IsTerminal func(app, role string) bool
	// AIScreen is whether the AI's context policy includes the `screen`
	// item: without it the screen_* tools give structure only (ADR-0046
	// section 9.3).
	AIScreen bool
	// Redact hides secret-shaped strings in what the screen_* tools give the
	// AI (permissions.Redact).
	Redact func(string) string
}

// SetHandsFree changes the text-editing settings while running.
func (p *Pipeline) SetHandsFree(c HandsFreeConfig) {
	p.mu.Lock()
	p.cfg.HandsFree = c
	p.mu.Unlock()
}

// TextEditContext is the open follow-up context of the text editor (a
// candidate list or a question), or nil. The follow-up window (#120) asks it
// which words to accept without the wake word.
func (p *Pipeline) TextEditContext() handsfree.FollowContext { return p.edit.Context() }

// editEnv is what the engine needs for one command.
func (p *Pipeline) editEnv() handsfree.Env {
	p.mu.Lock()
	hc := p.cfg.HandsFree
	p.mu.Unlock()
	env := handsfree.Env{
		Input:      p.d.Platform.Input(),
		Config:     hc.Edit,
		Guard:      hc.Guard,
		IsTerminal: hc.IsTerminal,
		Now:        p.cfg.Now,
		Format: func(text string) string {
			return p.formatter.Format(text, dictation.FormatState{}).Text
		},
		Insert:  p.insertAtCaret,
		Confirm: p.confirmEdit,
	}
	if a, ok := p.d.Platform.(platform.Accessibility); ok {
		env.A11y = a
	}
	return env
}

// insertAtCaret types or pastes text over the selection as dictation does
// (ADR-0022), so the app's own undo stack sees the edit. The typed record no
// longer matches the screen afterwards.
func (p *Pipeline) insertAtCaret(ctx context.Context, text string) error {
	if err := p.typeInto(ctx, text); err != nil {
		return err
	}
	p.fb.Invalidate()
	return nil
}

// typeInto is insertAtCaret without touching the typed record, for the
// fallbacks, which keep it right themselves.
func (p *Pipeline) typeInto(ctx context.Context, text string) error {
	m := dictation.ChooseInsert(p.cfg.Insert, text, p.d.Layout, p.cfg.TypeMax)
	if err := dictation.Insert(ctx, p.d.Platform.Input(), m, text); err != nil {
		return err
	}
	p.mu.Lock()
	p.scratchLen = 0 // "scratch that" must not backspace over an edit it did not type
	p.mu.Unlock()
	return nil
}

// TextEditTool is the name the gate and the log know a destructive text edit
// by.
const TextEditTool = "text_edit"

// confirmEdit asks about a destructive edit through the permission gate
// (Destructive, so a voice yes is not enough: ADR-0047). A refusal for any
// reason is a no.
func (p *Pipeline) confirmEdit(ctx context.Context, c handsfree.Confirmation) (bool, error) {
	spec := plugins.ToolSpec{Name: TextEditTool, Permission: plugins.Destructive, Drives: true}
	args, _ := json.Marshal(map[string]string{
		"op": c.Op, "app": c.App, "window": c.Window, "target": c.Target, "text": c.Text, "reason": c.Reason,
	})
	if _, err := p.decide(ctx, spec, args, false); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return false, cerr
		}
		return false, nil
	}
	return true, nil
}

// editSay makes the reply to speak. A reply that quotes screen text is kept out of
// the log and the events (ADR-0054), and a question opens the follow-up window
// by ending in "?".
func (p *Pipeline) editSay(ctx context.Context, r handsfree.EditReply) string {
	if r.Safe != "" {
		if f, _ := ctx.Value(replyFlagsKey{}).(*replyFlags); f != nil {
			f.private = true
		}
	}
	return r.Say
}

// runEdit does a parsed command.
func (p *Pipeline) runEdit(ctx context.Context, cmd handsfree.Command) (string, error) {
	p.click.Reset() // a click question left open must not take the next "yes"
	rep, err := p.doEdit(ctx, cmd)
	if err != nil {
		return "", err
	}
	switch cmd.Op {
	case handsfree.OpReplace, handsfree.OpDelete, handsfree.OpUndo:
		p.coachCorrection(ctx, 0, cmd.Op.String()) // a correction of the last dictation (ADR-0086)
	}
	return p.editSay(ctx, rep), nil
}

// focusedText reports whether the focused element holds text, so the loose
// edit phrases ("find X", "select all") are taken. It reads the element's
// metadata only, never its content.
func (p *Pipeline) focusedText() bool {
	a, ok := p.d.Platform.(platform.Accessibility)
	if !ok {
		return false
	}
	ctx, cancel := context.WithTimeout(p.ctx, 300*time.Millisecond)
	defer cancel()
	el, err := a.Focused(ctx)
	return err == nil && el.Caps.Has(platform.CapText)
}

// EditRule matches the edit commands that cannot mean anything else:
// "replace brown with red", "after thanks write see you soon", "insert kind
// regards after thanks", "go to the end and write see you soon".
func EditRule() FastRule {
	return FastRule{Name: "text_edit", Permission: plugins.Act, Match: func(text string) (FastAction, bool) {
		cmd, ok := handsfree.ParseEdit(text)
		if !ok || !cmd.Strict() || cmd.Describes() {
			return nil, false // "the sentence about the budget" is for the AI
		}
		return func(ctx context.Context, p *Pipeline) (string, error) { return p.runEdit(ctx, cmd) }, true
	}}
}

// EditLooseRule matches the edit commands that are ordinary words outside a
// text field: "find brown", "select this sentence", "delete that", "go to the
// end of the paragraph", "undo that". It applies only while a text element has
// focus, so "find a good pizza place" elsewhere still reaches the AI.
func EditLooseRule() FastRule {
	return FastRule{Name: "text_edit", Permission: plugins.Act,
		When: func(p *Pipeline) bool { return p.focusedText() },
		// EditFallbackRule takes the few of these that work without
		// seeing the text.
		Match: func(text string) (FastAction, bool) {
			cmd, ok := handsfree.ParseEdit(text)
			if !ok || cmd.Strict() || cmd.Describes() {
				return nil, false
			}
			return func(ctx context.Context, p *Pipeline) (string, error) { return p.runEdit(ctx, cmd) }, true
		}}
}

// EditReplyRule matches the answers to an open candidate list or question:
// "next", "the second one", "yes", "no", "cancel". It applies only while one
// is open, ahead of the rules these words would otherwise belong to ("next"
// is also a media command). With the follow-up window (#120) they need no
// wake word.
func EditReplyRule() FastRule {
	return FastRule{Name: "text_edit_reply", Permission: plugins.Act,
		When: func(p *Pipeline) bool { return p.edit.Context() != nil },
		Match: func(text string) (FastAction, bool) {
			r, ok := handsfree.ParseReply(text)
			if !ok {
				return nil, false
			}
			return func(ctx context.Context, p *Pipeline) (string, error) {
				rep, ok, err := p.edit.Answer(ctx, p.editEnv(), r)
				if err != nil || !ok {
					return "", err
				}
				return p.editSay(ctx, rep), nil
			}, true
		}}
}

// handsfreeEditor is the dictation.TextEditor of ADR-0045 backed by the
// accessibility layer.
type handsfreeEditor struct{ p *Pipeline }

func (e handsfreeEditor) Replace(ctx context.Context, old, repl string) error {
	err := e.p.edit.Replace(ctx, e.p.editEnv(), old, repl)
	return e.p.seamFallback(ctx, err, handsfree.Command{Op: handsfree.OpReplace, Target: handsfree.Target{Kind: handsfree.TargetPhrase, Phrase: old}, Text: repl, NoAsk: true})
}

func (e handsfreeEditor) InsertAfter(ctx context.Context, anchor, text string) error {
	err := e.p.edit.InsertAfter(ctx, e.p.editEnv(), anchor, text)
	return e.p.seamFallback(ctx, err, handsfree.Command{Op: handsfree.OpInsertAfter, Target: handsfree.Target{Kind: handsfree.TargetPhrase, Phrase: anchor}, Text: text, NoAsk: true})
}

// The text_* tools. They share the engine, and so the open candidate list, with
// the fast path: after "text_replace" finds two matches the owner answers "yes"
// or "next". Their results never carry the document's text, only counts and
// what was done: the AI reads the screen through the screen_* tools, and sees
// text only with the `screen` context item (screen.go).

type textTool struct {
	p    *Pipeline
	spec plugins.ToolSpec
	cmd  func(a textArgs) (handsfree.Command, string)
}

type textArgs struct {
	Target string `json:"target"`
	Text   string `json:"text"`
	Op     string `json:"op"`
	Unit   string `json:"unit"`
	All    bool   `json:"all"`
}

func (t textTool) Spec() plugins.ToolSpec { return t.spec }

func (t textTool) Run(ctx context.Context, args json.RawMessage) (plugins.Result, error) {
	var a textArgs
	if err := json.Unmarshal(args, &a); err != nil {
		return plugins.Result{Text: "bad arguments: " + err.Error(), IsError: true}, nil
	}
	cmd, bad := t.cmd(a)
	if bad != "" {
		return plugins.Result{Text: bad, IsError: true}, nil
	}
	t.p.click.Reset()
	rep, err := t.p.doEdit(ctx, cmd)
	if err != nil {
		return plugins.Result{}, err
	}
	say := rep.Say
	if rep.Safe != "" {
		say = rep.Safe
	}
	return plugins.Result{Text: say, IsError: rep.Refused}, nil
}

const targetHelp = `What to act on: words to find in the text, or "this sentence", "the last paragraph", "the second line", "this word", "everything", "the selection".`

func textSchema(props string, required ...string) json.RawMessage {
	req, _ := json.Marshal(required)
	return json.RawMessage(`{"type":"object","properties":{` + props + `},"required":` + string(req) + `}`)
}

func targetOf(s string) (handsfree.Target, string) {
	t, ok := handsfree.ParseTarget(s)
	if !ok {
		return t, "target is required"
	}
	return t, ""
}

// textEditTools returns the five tools; the caller checks that the platform
// has accessibility.
func textEditTools(p *Pipeline) []plugins.Tool {
	tgt := `"target":{"type":"string","description":` + jsonString(targetHelp) + `}`
	txt := `"text":{"type":"string","description":"The text to write, as the user would say it."}`
	return []plugins.Tool{
		textTool{p: p, spec: plugins.ToolSpec{
			Name: "text_find", Permission: plugins.Read, Drives: true,
			Description: "Find words in the focused text field and select the one nearest the cursor. Says how many matches there are; the user then says next or the second one. Only for the field the user is looking at.",
			Schema:      textSchema(tgt, "target"),
		}, cmd: func(a textArgs) (handsfree.Command, string) {
			t, bad := targetOf(a.Target)
			return handsfree.Command{Op: handsfree.OpFind, Target: t}, bad
		}},
		textTool{p: p, spec: plugins.ToolSpec{
			Name: "text_select", Permission: plugins.Act, Drives: true,
			Description: "Select text in the focused field: words to find, a unit such as \"the last sentence\" or \"this paragraph\", \"from <first words> to <last words>\", or \"everything\".",
			Schema:      textSchema(tgt, "target"),
		}, cmd: func(a textArgs) (handsfree.Command, string) {
			t, bad := targetOf(a.Target)
			return handsfree.Command{Op: handsfree.OpSelect, Target: t}, bad
		}},
		textTool{p: p, spec: plugins.ToolSpec{
			Name: "text_replace", Permission: plugins.Act, Drives: true,
			Description: "Replace text in the focused field with new text, or delete it when text is empty. Matches whole words. With several matches it selects the nearest and asks the user. Removing a lot of text or everything asks for confirmation. " +
				"To replace a whole passage, such as a sentence found with screen_find, pass target \"from <its first words> to <its last words>\".",
			Schema: textSchema(tgt+","+txt+`,"all":{"type":"boolean","description":"Replace every match."}`, "target"),
		}, cmd: func(a textArgs) (handsfree.Command, string) {
			t, bad := targetOf(a.Target)
			if a.Text == "" {
				return handsfree.Command{Op: handsfree.OpDelete, Target: t}, bad
			}
			return handsfree.Command{Op: handsfree.OpReplace, Target: t, Text: a.Text, All: a.All}, bad
		}},
		textTool{p: p, spec: plugins.ToolSpec{
			Name: "text_insert", Permission: plugins.Act, Drives: true,
			Description: "Write text in the focused field after or before something (op \"after\" or \"before\"), or at the end or start of the document (op \"end\" or \"start\", no target needed).",
			Schema:      textSchema(`"op":{"type":"string","enum":["after","before","end","start"]},`+tgt+","+txt, "op", "text"),
		}, cmd: func(a textArgs) (handsfree.Command, string) {
			if a.Text == "" {
				return handsfree.Command{}, "text is required"
			}
			switch strings.ToLower(a.Op) {
			case "end", "start":
				return handsfree.Command{Op: handsfree.OpGoto, Target: handsfree.Target{Kind: handsfree.TargetAll}, AtStart: a.Op == "start", Text: a.Text}, ""
			case "after", "before":
				t, bad := targetOf(a.Target)
				op := handsfree.OpInsertAfter
				if a.Op == "before" {
					op = handsfree.OpInsertBefore
				}
				return handsfree.Command{Op: op, Target: t, Text: a.Text}, bad
			}
			return handsfree.Command{}, `op must be "after", "before", "end" or "start"`
		}},
		textTool{p: p, spec: plugins.ToolSpec{
			Name: "text_goto", Permission: plugins.Act, Drives: true,
			Description: "Move the cursor in the focused field: to the start or end (op) of a unit (\"line\", \"sentence\", \"paragraph\", \"word\" or \"document\"), or just after or before some words (op \"after\" or \"before\" with target).",
			Schema:      textSchema(`"op":{"type":"string","enum":["start","end","after","before"]},"unit":{"type":"string","enum":["line","sentence","paragraph","word","document"]},`+tgt, "op"),
		}, cmd: func(a textArgs) (handsfree.Command, string) {
			switch strings.ToLower(a.Op) {
			case "after", "before":
				t, bad := targetOf(a.Target)
				return handsfree.Command{Op: handsfree.OpGoto, Target: t, AtStart: a.Op == "before"}, bad
			case "start", "end":
				t := handsfree.Target{Kind: handsfree.TargetAll}
				if u := strings.ToLower(a.Unit); u != "" && u != "document" {
					var bad string
					if t, bad = targetOf("this " + u); bad != "" || t.Kind != handsfree.TargetUnit {
						return handsfree.Command{}, "unit must be line, sentence, paragraph, word or document"
					}
				}
				return handsfree.Command{Op: handsfree.OpGoto, Target: t, AtStart: a.Op == "start"}, ""
			}
			return handsfree.Command{}, `op must be "start", "end", "after" or "before"`
		}},
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
