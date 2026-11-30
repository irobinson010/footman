package core_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/bus"
	"github.com/irobinson010/footman/internal/core"
	"github.com/irobinson010/footman/internal/llm"
	lfake "github.com/irobinson010/footman/internal/llm/fake"
	"github.com/irobinson010/footman/internal/platform"
	pfake "github.com/irobinson010/footman/internal/platform/fake"
)

type fileRig struct {
	*rig
}

func newFileRig(t *testing.T, entries ...string) *fileRig {
	t.Helper()
	r := &fileRig{rig: newRig(t, nil)}
	f := r.plat.Files()
	f.Folders = map[string]string{"home": "/h", "documents": "/h/Documents", "downloads": "/h/Downloads"}
	for _, p := range entries {
		f.All = append(f.All, platform.FileEntry{Path: p, Modified: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)})
	}
	return r
}

func (r *fileRig) say(s string) string {
	r.t.Helper()
	n := len(spoken(r.tts))
	r.submit(core.TriggerWake, "Footman, "+s)
	return strings.Join(spoken(r.tts)[n:], " ")
}

func (r *fileRig) follow(s string) string {
	r.t.Helper()
	n := len(spoken(r.tts))
	r.submit(core.TriggerFollowUp, s)
	return strings.Join(spoken(r.tts)[n:], " ")
}

func (r *fileRig) opened() []string {
	var out []string
	for _, o := range r.plat.Launcher().(*pfake.Launcher).Opened() {
		out = append(out, o.Kind+":"+o.Target)
	}
	return out
}

func (r *fileRig) noAI() {
	r.t.Helper()
	if n := len(r.ai.Requests()); n != 0 {
		r.t.Errorf("the AI was asked %d times", n)
	}
}

func TestFilesOpenOneAndTwoByVoice(t *testing.T) {
	r := newFileRig(t, "/h/Documents/budget.ods", "/h/Documents/notes.txt")
	done := bus.Subscribe(r.bus, core.FastPathDone, 8)
	got := r.say("open my budget spreadsheet")
	if !strings.Contains(got, "budget.ods") || !slices.Equal(r.opened(), []string{"file:/h/Documents/budget.ods"}) {
		t.Fatalf("spoke %q, opened %v", got, r.opened())
	}
	select {
	case ev := <-done.C():
		if strings.Contains(ev.Data.Reply, "budget") || ev.Data.Reply == "" {
			t.Errorf("the event reply carries a name: %q", ev.Data.Reply)
		}
	case <-time.After(time.Second):
		t.Fatal("no fast-path event")
	}

	r.plat.Files().All = append(r.plat.Files().All, platform.FileEntry{Path: "/h/Downloads/budget 2024.xlsx"})
	got = r.say("open my budget spreadsheet")
	if !strings.Contains(got, "2 files match") || !strings.Contains(got, "Which one?") {
		t.Fatalf("spoke %q", got)
	}
	if r.p.FilesContext() == nil {
		t.Fatal("no follow-up context after the list")
	}
	r.follow("the second one")
	if o := r.opened(); len(o) != 2 || o[1] != "file:/h/Downloads/budget 2024.xlsx" {
		t.Errorf("opened %v", o)
	}
	if r.p.FilesContext() != nil {
		t.Error("context still open after the pick")
	}
	r.noAI()
}

func TestFilesRecentLastAndFolder(t *testing.T) {
	r := newFileRig(t, "/h/Downloads/old.pdf", "/h/Documents/a.txt")
	r.plat.Files().All[0].Modified = time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	r.plat.Files().Recent = []platform.FileEntry{{Path: "/h/Documents/a.txt"}}
	if got := r.say("show recent files"); !strings.Contains(got, "a.txt") {
		t.Errorf("recent: %q", got)
	}
	r.say("open the last PDF I downloaded")
	r.say("open the Downloads folder")
	if o := r.opened(); !slices.Equal(o, []string{"file:/h/Downloads/old.pdf", "file:/h/Downloads"}) {
		t.Errorf("opened %v", o)
	}
	r.noAI()
}

// Other open commands are not taken.
func TestFilesRuleLeavesOtherOpens(t *testing.T) {
	r := newFileRig(t, "/h/Documents/brave.txt")
	r.say("open Brave")
	if o := r.opened(); !slices.Equal(o, []string{"app:Brave"}) && !slices.Equal(o, []string{"app:brave"}) {
		t.Errorf("opened %v", o)
	}
}

func TestFilesRefusesScriptsByVoice(t *testing.T) {
	r := newFileRig(t, "/h/Downloads/install.sh")
	got := r.say("open install dot s h")
	if len(r.opened()) != 0 || !strings.Contains(got, "program or script") {
		t.Errorf("spoke %q, opened %v", got, r.opened())
	}
}

func TestFilesToolsGiveNamesOnly(t *testing.T) {
	r := newFileRig(t, "/h/Documents/invoice march.pdf", "/h/Documents/invoice april.pdf")
	r.ai.Queue(
		lfake.Reply{ToolCalls: []llm.ToolCall{{ID: "t1", Name: core.FilesFindTool, Args: json.RawMessage(`{"name":"invoice"}`)}}},
		lfake.Reply{Text: "Two."},
	)
	r.submit(core.TriggerWake, "Footman, which invoices do I have")
	names := map[string]bool{}
	for _, d := range r.ai.Requests()[0].Tools {
		names[d.Name] = true
	}
	for _, want := range []string{core.FilesFindTool, core.FilesOpenTool} {
		if !names[want] {
			t.Errorf("tool %s is not offered", want)
		}
	}
	var sawResult bool
	for _, req := range r.ai.Requests() {
		for _, m := range req.Messages {
			if strings.Contains(m.Text, "/h/") || strings.Contains(m.Text, "Documents") {
				t.Errorf("a path reached the AI: %q", m.Text)
			}
			if strings.Contains(m.Text, "invoice march.pdf") {
				sawResult = true
			}
		}
	}
	if !sawResult {
		t.Error("the AI got no names")
	}
	if len(r.opened()) != 0 {
		t.Error("files_find opened something")
	}
}

func TestFilesNotFoundByVoice(t *testing.T) {
	r := newFileRig(t)
	got := r.say("open the zebra spreadsheet")
	if !strings.Contains(got, "couldn't find") {
		t.Errorf("spoke %q", got)
	}
	r.noAI()
}
