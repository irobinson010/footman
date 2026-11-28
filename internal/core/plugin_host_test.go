package core_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/llm"
	lfake "github.com/irobinson010/footman/internal/llm/fake"
	"github.com/irobinson010/footman/internal/plugins/host"
	"github.com/irobinson010/footman/internal/plugins/testplugin"
)

func TestMain(m *testing.M) {
	// The plugin host tests start this test binary as the fixture plugin.
	testplugin.RunIfChild()
	os.Exit(m.Run())
}

// pluginRig builds a plugin host over a fixture plugin in a development
// folder and a pipeline that offers its tools to the AI.
func pluginRig(t *testing.T, idle string, conf *askRecorder) (*rig, *host.Host) {
	t.Helper()
	dev, state := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(dev, "fx"), 0o755); err != nil {
		t.Fatal(err)
	}
	var cmd []string
	for _, c := range testplugin.Command() {
		cmd = append(cmd, strconv.Quote(c))
	}
	toml := fmt.Sprintf("[plugin]\nid = \"fx\"\nname = \"Fixture\"\nversion = \"1.0.0\"\n[run]\ncommand = [%s]\nidle_timeout = %q\n", strings.Join(cmd, ", "), idle)
	if err := os.WriteFile(filepath.Join(dev, "fx", "footman.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}
	h, err := host.New(host.Config{
		DevDir: dev, Enabled: []string{"fx"}, StateDir: state, CoreVersion: "0.1.0",
		ExtraEnv: []string{"GORACE=atexit_sleep_ms=0"}, StopGrace: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = h.Close() })
	if err := h.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := newRig(t, func(d *core.Deps, _ *core.Config) {
		d.Tools = append(d.Tools, h.Tools()...)
		d.Gate = gateFor(t, "", conf)
	})
	return r, h
}

func running(h *host.Host) bool {
	for _, s := range h.Status() {
		if s.ID == "fx" {
			return s.Running
		}
	}
	return false
}

// The AI is offered the plugin's tools, and a call to one goes through the
// permission gate (a click, although permissions.act is auto), starts the
// plugin on demand, and comes back as untrusted output. After the idle
// timeout the plugin stops, and the next call starts it again.
func TestPluginToolThroughThePipeline(t *testing.T) {
	conf := &askRecorder{answer: true}
	r, h := pluginRig(t, "200ms", conf)
	if running(h) {
		t.Fatal("the plugin runs before anything called it")
	}

	call := func(say string) []llm.Message {
		t.Helper()
		r.ai.Queue(
			lfake.Reply{ToolCalls: []llm.ToolCall{{ID: "c1", Name: "fx__echo", Args: json.RawMessage(`{"text":"hello"}`)}}},
			lfake.Reply{Text: "Done."},
		)
		r.submit(core.TriggerWake, say)
		reqs := r.ai.Requests()
		return reqs[len(reqs)-1].Messages
	}

	msgs := call("Footman, echo hello through the plugin")
	var offered bool
	for _, d := range r.ai.Requests()[0].Tools {
		if d.Name == "fx__echo" {
			offered = true
		}
	}
	if !offered {
		t.Error("the AI was not offered fx__echo")
	}
	last := msgs[len(msgs)-1]
	if last.Role != llm.ToolResult || last.IsError || last.Text != "echo: hello" {
		t.Errorf("tool result = %+v", last)
	}
	reqs := conf.requests()
	if len(reqs) != 1 || reqs[0].Title != "Allow fx__echo (act)?" {
		t.Fatalf("confirmations = %+v, want one for fx__echo", reqs)
	}
	if !running(h) {
		t.Error("the plugin did not start on the call")
	}

	deadline := time.Now().Add(5 * time.Second)
	for running(h) && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if running(h) {
		t.Fatal("the plugin did not stop after its idle timeout")
	}
	msgs = call("Footman, echo hello again")
	if last := msgs[len(msgs)-1]; last.Text != "echo: hello" {
		t.Errorf("after the idle stop: %+v", last)
	}
	if n := len(conf.requests()); n != 2 {
		t.Errorf("confirmations = %d, want one per call", n)
	}
}

// A refused click stops the call before the plugin is ever started.
func TestPluginToolRefusedDoesNotStartThePlugin(t *testing.T) {
	conf := &askRecorder{answer: false}
	r, h := pluginRig(t, "5m", conf)
	r.ai.Queue(
		lfake.Reply{ToolCalls: []llm.ToolCall{{ID: "c1", Name: "fx__echo", Args: json.RawMessage(`{"text":"hello"}`)}}},
		lfake.Reply{Text: "Okay."},
	)
	r.submit(core.TriggerWake, "Footman, echo hello through the plugin")
	reqs := r.ai.Requests()
	last := reqs[len(reqs)-1].Messages
	if m := last[len(last)-1]; m.Role != llm.ToolResult || !m.IsError || !strings.Contains(m.Text, "refused") {
		t.Errorf("tool result = %+v, want a refusal", m)
	}
	if running(h) {
		t.Error("a refused call started the plugin")
	}
}
