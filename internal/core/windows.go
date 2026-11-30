package core

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/irobinson010/footman/internal/handsfree"
	"github.com/irobinson010/footman/internal/platform"
	"github.com/irobinson010/footman/internal/plugins"
)

// Window and app control on the pipeline (ADR-0064, ADR-0046 section 5): the
// fast-path rules for "switch to Brave", "next window", "minimize this",
// "close this window" and "move this to desktop 2", and the window_* tools
// the AI can call. The grammar, the matching and the engine live in
// internal/handsfree; this file plugs them into the pipeline.

// WindowsConfig is the settings of window control.
type WindowsConfig struct {
	// KeepsState lists the applications (desktop file names) that close
	// without asking, because they restore their own state. Nil means
	// handsfree.DefaultKeepsState.
	KeepsState []string
}

// SetWindows changes the window control settings while running.
func (p *Pipeline) SetWindows(c WindowsConfig) {
	if c.KeepsState == nil {
		p.win.SetKeepsState(nil)
		return
	}
	p.win.SetKeepsState(handsfree.KeepsStateList(c.KeepsState))
}

// WindowsContext is the open follow-up context of window control (a candidate
// list or the close question), or nil. The follow-up window (#120) asks it
// which words to accept without the wake word.
func (p *Pipeline) WindowsContext() handsfree.FollowContext { return p.win.ContextAt(p.winNow()) }

func (p *Pipeline) winNow() time.Time {
	if p.cfg.Now != nil {
		return p.cfg.Now()
	}
	return time.Now()
}

func (p *Pipeline) winEnv() handsfree.WindowEnv {
	w := p.d.Platform.Windows()
	env := handsfree.WindowEnv{Windows: w, Launcher: p.d.Platform.Launcher(), Now: p.winNow}
	if c, ok := w.(platform.WindowControl); ok {
		env.Control = c
	}
	return env
}

// winSay makes the reply to speak. A reply that carries window titles is kept
// out of the log and the events (ADR-0054, ADR-0064).
func (p *Pipeline) winSay(ctx context.Context, r handsfree.WindowReply) string {
	if r.Private() {
		if f, _ := ctx.Value(replyFlagsKey{}).(*replyFlags); f != nil {
			f.private = true
		}
	}
	return r.Say
}

func (p *Pipeline) runWindow(ctx context.Context, cmd handsfree.WindowCommand) (string, error) {
	rep, err := p.win.Do(ctx, p.winEnv(), cmd)
	if err != nil {
		return "", err
	}
	return p.winSay(ctx, rep), nil
}

// WindowsRule matches the window commands that cannot mean anything else:
// "switch to Brave", "go to Konsole", "next window", "minimize this",
// "close this window", "go to desktop 2", "move this to desktop 2". "Switch
// to" starts the app when it has no window; "go to" does not. Closing asks
// first unless the app keeps its own state.
func WindowsRule() FastRule {
	return FastRule{Name: "windows", Permission: plugins.Act, Match: func(text string) (FastAction, bool) {
		cmd, ok := handsfree.ParseWindow(text)
		if !ok {
			return nil, false
		}
		return func(ctx context.Context, p *Pipeline) (string, error) { return p.runWindow(ctx, cmd) }, true
	}}
}

// WindowsReplyRule matches the answers to an open window list or the close
// question: "the second one", "cancel", "yes", "no". It applies only while one
// is open, ahead of the rules these words would otherwise belong to.
func WindowsReplyRule() FastRule {
	return FastRule{Name: "windows_reply", Permission: plugins.Act,
		When: func(p *Pipeline) bool { return p.WindowsContext() != nil },
		Match: func(text string) (FastAction, bool) {
			r, ok := handsfree.ParseReply(text)
			if !ok {
				return nil, false
			}
			return func(ctx context.Context, p *Pipeline) (string, error) {
				rep, ok, err := p.win.Answer(ctx, p.winEnv(), r)
				if err != nil || !ok {
					return "", err
				}
				return p.winSay(ctx, rep), nil
			}, true
		}}
}

// The window_* tools. Results carry app names and counts, never window titles:
// a title is screen content and may be written by an attacker (ADR-0054).

const (
	// WindowSwitchTool and WindowControlTool are the names the gate and the
	// log know the window tools by.
	WindowSwitchTool  = "window_switch"
	WindowControlTool = "window_control"
	WindowListTool    = "window_list"
)

type windowTool struct {
	p    *Pipeline
	spec plugins.ToolSpec
	cmd  func(json.RawMessage) (handsfree.WindowCommand, string)
}

func (t windowTool) Spec() plugins.ToolSpec { return t.spec }

func (t windowTool) Run(ctx context.Context, args json.RawMessage) (plugins.Result, error) {
	cmd, bad := t.cmd(args)
	if bad != "" {
		return plugins.Result{Text: bad, IsError: true}, nil
	}
	rep, err := t.p.win.Do(ctx, t.p.winEnv(), cmd)
	if err != nil {
		return plugins.Result{}, err
	}
	text := rep.SafeText()
	if rep.Asks && cmd.Op == handsfree.WinClose {
		text = "Asked the user to confirm closing the window; they answer by voice."
	}
	return plugins.Result{Text: text, IsError: rep.Refused}, nil
}

// windowTools returns the window tools the platform supports.
func windowTools(p *Pipeline) []plugins.Tool {
	w := p.d.Platform.Windows()
	if w == nil {
		return nil
	}
	tools := []plugins.Tool{
		windowTool{p: p, spec: plugins.ToolSpec{
			Name: WindowListTool, Permission: plugins.Read,
			Description: "Say which apps have windows open, as a count and app names. Window titles are not available.",
			Schema:      json.RawMessage(`{"type":"object","properties":{}}`),
		}, cmd: func(json.RawMessage) (handsfree.WindowCommand, string) {
			return handsfree.WindowCommand{Op: handsfree.WinList}, ""
		}},
		windowTool{p: p, spec: plugins.ToolSpec{
			Name: WindowSwitchTool, Permission: plugins.Act, Drives: true,
			Description: "Bring an app's window to the front, or start the app when it has no window. With several windows it asks the user which one. " +
				"Give app for an application name such as \"Brave\" or \"Konsole\", or title for words in the window's title.",
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"app":{"type":"string","description":"The app's name as the user says it."},` +
				`"title":{"type":"string","description":"Words in the window title, when the user names a window rather than an app."}}}`),
		}, cmd: func(args json.RawMessage) (handsfree.WindowCommand, string) {
			var a struct{ App, Title string }
			if err := json.Unmarshal(args, &a); err != nil {
				return handsfree.WindowCommand{}, "bad arguments: " + err.Error()
			}
			switch {
			case strings.TrimSpace(a.App) != "":
				return handsfree.WindowCommand{Op: handsfree.WinSwitch, Query: strings.TrimSpace(a.App), Launch: true}, ""
			case strings.TrimSpace(a.Title) != "":
				return handsfree.WindowCommand{Op: handsfree.WinSwitch, Query: strings.TrimSpace(a.Title), ByTitle: true}, ""
			}
			return handsfree.WindowCommand{}, "app or title is required"
		}},
	}
	if _, ok := w.(platform.WindowControl); ok {
		tools = append(tools, windowTool{p: p, spec: plugins.ToolSpec{
			Name: WindowControlTool, Permission: plugins.Act, Drives: true,
			Description: "Control the focused window or the virtual desktops: op is one of next, previous, minimize, maximize, restore, fullscreen, " +
				"close, desktop (show desktop number) or move_to_desktop (number). Close asks the user first unless the app keeps its own state.",
			Schema: json.RawMessage(`{"type":"object","properties":{` +
				`"op":{"type":"string","enum":["next","previous","minimize","maximize","restore","fullscreen","close","desktop","move_to_desktop"]},` +
				`"number":{"type":"integer","description":"The desktop number, from 1, for desktop and move_to_desktop."}},"required":["op"]}`),
		}, cmd: func(args json.RawMessage) (handsfree.WindowCommand, string) {
			var a struct {
				Op     string `json:"op"`
				Number int    `json:"number"`
			}
			if err := json.Unmarshal(args, &a); err != nil {
				return handsfree.WindowCommand{}, "bad arguments: " + err.Error()
			}
			ops := map[string]handsfree.WindowOp{
				"next": handsfree.WinNext, "previous": handsfree.WinPrevious, "minimize": handsfree.WinMinimize,
				"maximize": handsfree.WinMaximize, "restore": handsfree.WinRestore, "fullscreen": handsfree.WinFullScreen,
				"close": handsfree.WinClose, "desktop": handsfree.WinGoDesktop, "move_to_desktop": handsfree.WinMoveDesktop,
			}
			op, ok := ops[strings.ToLower(a.Op)]
			if !ok {
				return handsfree.WindowCommand{}, "op must be next, previous, minimize, maximize, restore, fullscreen, close, desktop or move_to_desktop"
			}
			if (op == handsfree.WinGoDesktop || op == handsfree.WinMoveDesktop) && a.Number < 1 {
				return handsfree.WindowCommand{}, "number is required, from 1"
			}
			return handsfree.WindowCommand{Op: op, Desktop: a.Number}, ""
		}})
	}
	return tools
}
