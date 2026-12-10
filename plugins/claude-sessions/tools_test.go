package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestListSessions(t *testing.T) {
	r := testApp(t, fixture).list()
	want := "You have 4 Claude sessions running. footman is working, for a minute. Kate report is waiting for you, since 2 minutes ago. " +
		"Fix the login page is idle, last active just now. notes is in an unknown state, last active 5 minutes ago."
	if r.Err || r.Text != want {
		t.Errorf("list =\n%s\nwant\n%s", r.Text, want)
	}
	if strings.Contains(r.Text, "old work") {
		t.Error("a dead session was listed")
	}
}

func TestSessionStatus(t *testing.T) {
	a := testApp(t, fixture)
	for name, want := range map[string]string{
		"footman": "footman is working, for a minute. Branch feature-x. It linked pull request 42. Its last message: I added background mode to host.go: (it showed some code) The tests pass.",
		// The AI title and the folder are names too.
		"the demo session": "Fix the login page is idle, last active just now. It is in the demo folder. Branch main. Its last message: Done. Footer checked. Nothing else broke. (it showed a table)",
		"login page":       "Fix the login page is idle",
		"Kate":             "Kate report is waiting for you",
		"repot":            "Kate report is waiting for you", // a slip of the tongue
		"foot":             "footman is working",             // the start of a word
	} {
		r := a.status(name)
		if r.Err || !strings.HasPrefix(r.Text, want) {
			t.Errorf("status(%q) = %+v\nwant prefix %q", name, r, want)
		}
	}
}

func TestStatusNeverSpeaksSidechainsOrSecrets(t *testing.T) {
	a := testApp(t, fixture)
	r := a.status("footman")
	if strings.Contains(r.Text, "Sidechain") || strings.Contains(r.Text, "func keepRunning") || strings.Contains(r.Text, "```") {
		t.Errorf("status = %q", r.Text)
	}
	// The demo transcript's earlier reply held a token and a password. The
	// latest reply is spoken; make the earlier one the latest to check.
	dir := copyFixture(t)
	p := filepath.Join(dir, "projects", "-home-sam-projects-demo", "aaaaaaaa-1111-4111-8111-000000000003.jsonl")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(b), "\n")
	var keep []string
	for _, l := range lines {
		if strings.Contains(l, `"d2"`) || strings.Contains(l, "also check the footer") {
			continue
		}
		keep = append(keep, l)
	}
	if err := os.WriteFile(p, []byte(strings.Join(keep, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	r = testApp(t, dir).status("demo")
	for _, bad := range []string{"sk-ant", "hunter2", "PASSWORD", "https://"} {
		if strings.Contains(r.Text, bad) {
			t.Errorf("status spoke %q: %s", bad, r.Text)
		}
	}
	if !strings.Contains(r.Text, "Fixed the CSS in login.css, see a link.") {
		t.Errorf("status = %s", r.Text)
	}
}

func TestStatusNameErrors(t *testing.T) {
	a := testApp(t, fixture)
	if r := a.status(""); !r.Err || !strings.Contains(r.Text, "There are 4 sessions") {
		t.Errorf("no name with several sessions = %+v", r)
	}
	if r := a.status("spreadsheet"); !r.Err || !strings.Contains(r.Text, "No Claude session matches") || !strings.Contains(r.Text, "footman") {
		t.Errorf("unknown name = %+v", r)
	}
	// Two sessions in folders called api: ask which.
	dir := copyFixture(t)
	editSession(t, dir, 1003, func(m map[string]any) { m["cwd"] = "/home/sam/projects/shop/api"; m["name"] = "" })
	editSession(t, dir, 1004, func(m map[string]any) { m["cwd"] = "/home/sam/projects/blog/api"; m["name"] = "" })
	if r := testApp(t, dir).status("api"); !r.Err || !strings.Contains(r.Text, "More than one Claude session matches \"api\"") {
		t.Errorf("ambiguous = %+v", r)
	}
	// With only one session running, no name is needed.
	one := testApp(t, fixture)
	one.st.alive = livePIDs(1004)
	if r := one.status(""); r.Err || !strings.HasPrefix(r.Text, "notes is") {
		t.Errorf("only session = %+v", r)
	}
}

func TestFuzzyTiers(t *testing.T) {
	for _, c := range []struct {
		spoken, name string
		tier         int
	}{
		{"footman", "footman", tierFull},
		{"foot man", "footman", tierFull},
		{"footman", "footman web", tierWords},
		{"foot", "footman web", tierPrefix},
		{"footmen", "footman", tierTypo},
		{"noah", "footman", 0},
		{"a", "api", 0}, // one letter is not a prefix
	} {
		if got := tierOf(normalize(c.spoken), normalize(c.name)); got != c.tier {
			t.Errorf("tierOf(%q, %q) = %d, want %d", c.spoken, c.name, got, c.tier)
		}
	}
	if w := spokenWords("the Claude session"); strings.Join(w, " ") != "the claude session" {
		t.Errorf("all fillers = %q", w)
	}
}

func TestDispatch(t *testing.T) {
	a := testApp(t, fixture)
	r := a.call(context.Background(), "session_status", json.RawMessage(`{"name":"notes"}`))
	if r.Err || !strings.HasPrefix(r.Text, "notes is") {
		t.Errorf("call = %+v", r)
	}
	if r := a.call(context.Background(), "session_status", json.RawMessage(`{bad`)); !r.Err {
		t.Errorf("bad JSON = %+v", r)
	}
	if r := a.call(context.Background(), "nope", nil); !r.Err {
		t.Errorf("unknown tool = %+v", r)
	}
}

func TestSpeakable(t *testing.T) {
	for in, want := range map[string]string{
		"Plain sentence":                               "Plain sentence.",
		"**Bold** and _it_ and ~~gone~~":               "Bold and it and gone.",
		"Run `go test` then `x := f(y)`":               "Run go test then some code.",
		"# Title\n\n1. one\n2. two":                    "Title. one. two.",
		"```\na\n```\n```\nb\n```":                     "(it showed some code)",
		"See [the docs](https://x.example/d)":          "See the docs.",
		"> quoted":                                     "quoted.",
		"token ghp_abcdefghijklmnopqrstuvwxyz0123\nok": "ok.",
		"api_key: abcd1234\nfine":                      "fine.",
	} {
		if got := speakable(in, 400); got != want {
			t.Errorf("speakable(%q) = %q, want %q", in, got, want)
		}
	}
	long := strings.Repeat("This is a sentence. ", 40)
	if got := speakable(long, 100); len(got) > 120 || !strings.HasSuffix(got, "And more.") {
		t.Errorf("cut = %q", got)
	}
}
