package readaloud

import (
	"strings"
	"testing"
)

func TestIsPrompt(t *testing.T) {
	for line, want := range map[string]bool{
		"$ ls":                           true,
		"$":                              true,
		"sam@box:~/src$ make test":       true,
		"sam@box:~/src$":                 true,
		"[sam@box src]$ ls":              true,
		"~/src (main) $ git status":      true,
		"(venv) sam@box:~$ python":       true,
		"root@box:/etc# ls":              true,
		"sam@box ~/src % ls":             true,
		"~/src % ls":                     true,
		"❯ git push":                     true,
		"➜  src git:(main) ls":           true,
		"# a comment in a script":        false,
		"100% done":                      false,
		"cost is $ 5":                    false,
		"total 48":                       false,
		"-rw-r--r-- 1 sam sam 12 a.txt":  false,
		"echo $HOME":                     false,
		"see /etc/fstab for the # field": false,
		"":                               false,
	} {
		if got := isPrompt(line); got != want {
			t.Errorf("isPrompt(%q) = %v, want %v", line, got, want)
		}
	}
}

func TestTerminalLastCommand(t *testing.T) {
	screen := strings.Join([]string{
		"sam@box:~/src$ ls",
		"a.txt  b.txt",
		"sam@box:~/src$ make test",
		"--- FAIL: TestKate (0.00s)",
		"    kate_test.go:12: got 1, want 2",
		"FAIL",
		"sam@box:~/src$ ",
		"",
	}, "\n")
	out, scope, trunc := Terminal(screen, 15)
	want := "--- FAIL: TestKate (0.00s)\nkate_test.go:12: got 1, want 2\nFAIL"
	if out != want || scope != ScopeLastCommand || trunc {
		t.Errorf("got %q scope %v truncated %v, want %q ScopeLastCommand", out, scope, trunc, want)
	}
}

func TestTerminalNoWaitingPrompt(t *testing.T) {
	screen := "sam@box:~$ make\nbuilding\nstill building"
	out, scope, _ := Terminal(screen, 15)
	if out != "building\nstill building" || scope != ScopeLastCommand {
		t.Errorf("got %q scope %v", out, scope)
	}
}

func TestTerminalNoOutput(t *testing.T) {
	out, scope, _ := Terminal("sam@box:~$ true\nsam@box:~$ ", 15)
	if out != "" || scope != ScopeNoOutput {
		t.Errorf("got %q scope %v, want nothing and ScopeNoOutput", out, scope)
	}
}

func TestTerminalLastLinesWithoutAPrompt(t *testing.T) {
	var lines []string
	for i := 1; i <= 30; i++ {
		lines = append(lines, "line number "+string(rune('a'+i%26)))
	}
	out, scope, trunc := Terminal(strings.Join(lines, "\n"), 5)
	got := strings.Split(out, "\n")
	if scope != ScopeLastLines || !trunc || len(got) != 5 {
		t.Fatalf("scope %v truncated %v lines %d", scope, trunc, len(got))
	}
	if got[4] != lines[29] || got[0] != lines[25] {
		t.Errorf("not the last five lines: %q", got)
	}
}

func TestTerminalLongOutputKeepsTheEnd(t *testing.T) {
	var b strings.Builder
	b.WriteString("sam@box:~$ build\n")
	for i := range 40 {
		b.WriteString("step " + string(rune('A'+i%26)) + "\n")
	}
	b.WriteString("sam@box:~$ ")
	out, scope, trunc := Terminal(b.String(), 10)
	if scope != ScopeLastCommand || !trunc || len(strings.Split(out, "\n")) != 10 {
		t.Errorf("scope %v truncated %v out %q", scope, trunc, out)
	}
}

func TestTerminalEmptyAndDefaults(t *testing.T) {
	if out, scope, _ := Terminal("  \n\n", 15); out != "" || scope != ScopeNone {
		t.Errorf("blank screen gave %q %v", out, scope)
	}
	// A max of 0 means the default of 15 lines.
	var lines []string
	for range 40 {
		lines = append(lines, "x y")
	}
	if out, _, _ := Terminal(strings.Join(lines, "\n"), 0); len(strings.Split(out, "\n")) != 15 {
		t.Errorf("default lines = %d, want 15", len(strings.Split(out, "\n")))
	}
}

func TestTerminalStripsEscapesAndBorders(t *testing.T) {
	screen := "sam@box:~$ ls\n\x1b[34mdocs\x1b[0m  ┃ src\nsam@box:~$ "
	out, _, _ := Terminal(screen, 15)
	if out != "docs ┃ src" && out != "docs src" {
		t.Errorf("got %q", out)
	}
}
