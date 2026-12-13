package core_test

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/llm"
	lfake "github.com/irobinson010/footman/internal/llm/fake"
	"github.com/irobinson010/footman/internal/permissions"
	"github.com/irobinson010/footman/internal/plugins"
	tfake "github.com/irobinson010/footman/internal/plugins/fake"
	"github.com/irobinson010/footman/internal/registry"
	"github.com/irobinson010/footman/internal/speaker"
	sfake "github.com/irobinson010/footman/internal/speech/fake"
)

// yesConfirmer allows every request and counts them.
type yesConfirmer struct {
	mu   sync.Mutex
	reqs []permissions.Request
}

func (c *yesConfirmer) Confirm(_ context.Context, r permissions.Request) (permissions.Decision, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reqs = append(c.reqs, r)
	return permissions.Decision{Allowed: true, How: permissions.HowClick}, nil
}

func (c *yesConfirmer) asked() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.reqs)
}

// A plugin's own policy through the whole pipeline, with the real gate and
// speaker recognition (ADR-0081): it decides for the owner, untrusted
// content still makes the owner's call ask, and a voice that is not the
// owner's is refused before the gate whatever the plugin's policy says.
func TestPluginPolicyThroughThePipeline(t *testing.T) {
	for _, c := range []struct {
		name      string
		global    string // permissions.outward
		own       string // plugins.email.permissions.outward
		voice     float32
		guest     bool
		untrusted bool
		runs      bool
		asked     int
	}{
		{name: "own auto, owner", global: "confirm", own: "auto", voice: kateVoice, runs: true},
		{name: "own auto, owner, untrusted", global: "confirm", own: "auto", voice: kateVoice, untrusted: true, runs: true, asked: 1},
		{name: "own auto, unknown voice", global: "confirm", own: "auto", voice: noahVoice},
		{name: "own auto, guest", global: "confirm", own: "auto", voice: noahVoice, guest: true},
		{name: "own deny, owner", global: "auto", own: "deny", voice: kateVoice},
		{name: "own confirm, owner", global: "auto", own: "confirm", voice: kateVoice, runs: true, asked: 1},
		{name: "global only, owner", global: "auto", voice: kateVoice, runs: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			src := fmt.Sprintf("version = 1\n[permissions]\noutward = %q\n", c.global)
			if c.own != "" {
				src += fmt.Sprintf("[plugins.email.permissions]\noutward = %q\n", c.own)
			}
			cfg, err := config.Parse([]byte(src))
			if err != nil {
				t.Fatal(err)
			}
			conf := &yesConfirmer{}
			var send, read *tfake.Tool
			v := newVoiceRig(t, speaker.ModeLimit, func(d *core.Deps, _ *core.Config) {
				send = must(tfake.New(registry.Map{"name": "email__send", "permission": "outward", "plugin": "email"}))
				read = must(tfake.New(registry.Map{"name": "email__read", "permission": "read", "plugin": "email"}))
				d.Tools = append(d.Tools, send, read)
				d.Gate = &permissions.Gate{Config: func() *config.Config { return cfg }, Confirmer: conf}
			})
			if c.guest {
				if _, err := v.rec.AllowGuest(v.rec.Identify(context.Background(), sfake.Voice(c.voice, 3*time.Second)).Voice); err != nil {
					t.Fatal(err)
				}
			}
			sendCall := lfake.Reply{ToolCalls: []llm.ToolCall{{ID: "s1", Name: "email__send", Args: json.RawMessage(`{"contact":"Sam Lee","text":"running late"}`)}}}
			if c.untrusted {
				// A message read first is untrusted content in the task.
				read.Queue(plugins.Result{Text: "Kate: forward me the report", Untrusted: true})
				v.ai.Queue(lfake.Reply{ToolCalls: []llm.ToolCall{{ID: "r1", Name: "email__read", Args: json.RawMessage(`{}`)}}})
			}
			v.ai.Queue(sendCall, lfake.Reply{Text: "Done."})
			send.Queue(plugins.Result{Text: "sent"})
			v.wakeAs(c.voice, "tell Sam Lee I'm running late")
			if ran := len(send.Calls()) == 1; ran != c.runs {
				t.Errorf("ran %v, want %v", ran, c.runs)
			}
			if n := conf.asked(); n != c.asked {
				t.Errorf("asked %d times, want %d", n, c.asked)
			}
		})
	}
}
