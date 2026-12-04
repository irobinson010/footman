package readaloud

import (
	"strings"
	"unicode/utf8"
)

// Scope says what Terminal picked out of the screen text.
type Scope int

const (
	// ScopeLastCommand: the output of the last command that ran, found by the
	// shell prompts around it.
	ScopeLastCommand Scope = iota + 1
	// ScopeLastLines: no prompt was found, so the last lines of the screen.
	ScopeLastLines
	// ScopeNone: the screen holds no text.
	ScopeNone
	// ScopeNoOutput: the last command printed nothing.
	ScopeNoOutput
)

// Terminal picks what to read from a terminal's screen text: the output of the
// last command (the lines between the last two shell prompts, or after the
// last prompt when no new prompt waits), else the last lines. At most maxLines lines come back, the last ones; truncated
// reports that earlier ones were left out. A maxLines of 0 or less means 15.
//
// The prompt is found by a heuristic, not by asking the shell: see isPrompt.
// A shell with an unusual prompt falls back to the last lines.
func Terminal(screen string, maxLines int) (out string, scope Scope, truncated bool) {
	if maxLines <= 0 {
		maxLines = 15
	}
	lines := trimBlank(strings.Split(strings.ReplaceAll(screen, "\r\n", "\n"), "\n"))
	if len(lines) == 0 {
		return "", ScopeNone, false
	}
	scope = ScopeLastLines
	body := lines
	end := len(lines)
	// A prompt on the last line is where the shell waits, with nothing typed
	// or with a command not yet run: the output worth reading is above it.
	if isPrompt(lines[end-1]) {
		end--
	}
	for i := end - 1; i >= 0; i-- {
		if isPrompt(lines[i]) {
			body, scope = lines[i+1:end], ScopeLastCommand
			break
		}
	}
	if scope == ScopeLastLines {
		body = lines[:end] // no prompt seen: the last lines, without a waiting prompt
	}
	body = trimBlank(body)
	if len(body) > maxLines {
		body, truncated = body[len(body)-maxLines:], true
	}
	out = CleanOutput(strings.Join(body, "\n"))
	if out == "" {
		if scope == ScopeLastCommand {
			return "", ScopeNoOutput, false
		}
		return "", ScopeNone, false
	}
	return out, scope, truncated
}

// trimBlank drops blank lines from both ends.
func trimBlank(lines []string) []string {
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// promptMarks end a shell prompt: "$" for a user, "#" for root, "%" for zsh,
// and the arrows and chevrons of prompt themes.
const promptMarks = "$#%"

// themeMarks start a prompt of a theme that draws no "$".
const themeMarks = "❯➜»λ➤"

// isPrompt guesses whether line is a shell prompt, with or without a command
// after it: it starts with a theme mark, or has a "$", "#" or "%" followed by
// a space (or ending the line) after a short prefix that looks like a prompt,
// meaning it is empty for "$", and for "#" and "%" names a user, host, path
// or bracket ("user@host:~/src$", "~/src %", "[sam@box src]#"). A "#" or "%"
// alone, as in a comment or "100% done", is not a prompt.
func isPrompt(line string) bool {
	t := strings.TrimSpace(line)
	if t == "" {
		return false
	}
	if r, _ := utf8.DecodeRuneInString(t); strings.ContainsRune(themeMarks, r) {
		return true
	}
	if i, ok := promptMark(t); ok {
		prefix := strings.TrimSpace(t[:i])
		switch {
		case len(prefix) > 90:
			return false
		case prefix == "":
			return t[i] == '$'
		case t[i] == '$':
			return strings.ContainsAny(prefix, "@~/])")
		}
		// "#" and "%" are common in text: only after a user, host or path.
		return strings.Contains(prefix, "@") || strings.ContainsRune("~/[(", rune(prefix[0]))
	}
	return false
}

// promptMark finds the first prompt mark that is followed by a space or the
// end of the line, and returns its index.
func promptMark(t string) (int, bool) {
	for i := 0; i < len(t); i++ {
		if strings.IndexByte(promptMarks, t[i]) < 0 {
			continue
		}
		if i+1 == len(t) || t[i+1] == ' ' || t[i+1] == '\t' {
			return i, true
		}
	}
	return 0, false
}
