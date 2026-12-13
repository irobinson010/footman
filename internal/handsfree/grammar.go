package handsfree

import (
	"strings"

	"github.com/irobinson010/footman/internal/dictation"
	"github.com/irobinson010/footman/internal/textedit"
)

// The text-edit grammar (ADR-0046 section 3, ADR-0060): deterministic phrases
// to commands, no AI. It parses what the owner said into a Command; the
// Engine in edit.go does it. English only for now; the phrase lists are the
// word tables below, so a language is a new set of tables.

// Op is what a command does.
type Op int

// Ops.
const (
	OpFind Op = iota + 1
	OpSelect
	OpReplace
	OpDelete
	OpInsertAfter
	OpInsertBefore
	// OpGoto moves the caret. With Text set it then types Text.
	OpGoto
	OpUndo
	OpPutBack
)

func (o Op) String() string {
	switch o {
	case OpFind:
		return "find"
	case OpSelect:
		return "select"
	case OpReplace:
		return "replace"
	case OpDelete:
		return "delete"
	case OpInsertAfter:
		return "insert after"
	case OpInsertBefore:
		return "insert before"
	case OpGoto:
		return "go to"
	case OpUndo:
		return "undo"
	case OpPutBack:
		return "put back"
	}
	return "?"
}

// TargetKind says what a command points at.
type TargetKind int

// Target kinds.
const (
	// TargetNone: the command has no target ("undo that").
	TargetNone TargetKind = iota
	// TargetPhrase is text to find: Phrase.
	TargetPhrase
	// TargetSelection is what is selected now ("this", "that", "it").
	TargetSelection
	// TargetUnit is a word, line, sentence or paragraph: Unit and Which.
	TargetUnit
	// TargetAll is the whole content ("everything", "the document").
	TargetAll
	// TargetRange is "from A to B": Phrase and To.
	TargetRange
)

// Which picks one unit among those of a kind.
type Which int

// Which values.
const (
	// WhichThis is the unit holding the caret ("this sentence").
	WhichThis Which = iota
	WhichLast
	WhichFirst
	// WhichNth is the N'th, 1-based ("the second paragraph").
	WhichNth
	// WhichNext and WhichPrevious are relative to the caret.
	WhichNext
	WhichPrevious
)

// Target is what a command acts on.
type Target struct {
	Kind   TargetKind
	Phrase string
	To     string // end phrase of a TargetRange
	Unit   textedit.Unit
	Which  Which
	N      int
}

// Command is a parsed spoken edit.
type Command struct {
	Op     Op
	Target Target
	// Text is the replacement, inserted or typed text, as spoken (the
	// engine formats it).
	Text string
	// All replaces every match ("replace all A with B").
	All bool
	// AtStart goes to the start rather than the end of the target
	// (OpGoto) and, for OpGoto with a phrase, "before".
	AtStart bool
	// NoAsk applies the nearest exact or speech-tolerant match without
	// asking, for callers that cannot hold a conversation (the dictation
	// seam, the AI tools).
	NoAsk bool
}

// Strict reports whether the command is specific enough to take from any
// utterance. The rest ("find X", "go to X", "select X", "delete X", "undo
// that") are only taken when a text field has focus, so "find a good pizza
// place" still reaches the AI.
func (c Command) Strict() bool {
	switch c.Op {
	case OpReplace, OpInsertAfter, OpInsertBefore:
		return true
	case OpGoto:
		return c.Text != ""
	}
	return false
}

// Mutating reports whether the command changes the text.
func (c Command) Mutating() bool {
	switch c.Op {
	case OpReplace, OpDelete, OpInsertAfter, OpInsertBefore:
		return true
	case OpGoto:
		return c.Text != ""
	}
	return false
}

// tok is one spoken word: raw keeps case and attached punctuation, w is the
// normalized form.
type tok struct{ raw, w string }

func tokenize(text string) []tok {
	var out []tok
	for _, f := range strings.Fields(text) {
		if w := dictation.Norm(f); w != "" {
			out = append(out, tok{f, w})
		}
	}
	return out
}

func tokWords(ts []tok) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.w
	}
	return out
}

// join builds text from raw tokens: quotes around the whole text and
// sentence punctuation at the very end are dropped, so "kind regards." and
// "'kind regards'" both type kind regards.
func join(ts []tok) string {
	parts := make([]string, len(ts))
	for i, t := range ts {
		parts[i] = t.raw
	}
	s := strings.Join(parts, " ")
	s = strings.TrimSpace(s)
	if n := len(s); n >= 2 {
		for _, q := range [][2]string{{`"`, `"`}, {"'", "'"}, {"“", "”"}, {"‘", "’"}} {
			if strings.HasPrefix(s, q[0]) && strings.HasSuffix(s, q[1]) {
				return strings.TrimSpace(s[len(q[0]) : n-len(q[1])])
			}
		}
	}
	s = strings.TrimLeft(s, `"'“‘`)
	return strings.TrimRight(s, `.!?,;:"'”’ `)
}

func has(ws []string, i int, s ...string) bool {
	if i < 0 || i >= len(ws) {
		return false
	}
	for _, x := range s {
		if ws[i] == x {
			return true
		}
	}
	return false
}

func indexOf(ts []tok, from int, s ...string) int {
	for i := from; i < len(ts); i++ {
		for _, x := range s {
			if ts[i].w == x {
				return i
			}
		}
	}
	return -1
}

func lastIndexOf(ts []tok, from int, s ...string) int {
	for i := len(ts) - 1; i >= from; i-- {
		for _, x := range s {
			if ts[i].w == x {
				return i
			}
		}
	}
	return -1
}

var unitWords = map[string]textedit.Unit{
	"word": textedit.Word, "words": textedit.Word,
	"line": textedit.Line, "lines": textedit.Line,
	"sentence": textedit.Sentence, "sentences": textedit.Sentence,
	"paragraph": textedit.Paragraph, "paragraphs": textedit.Paragraph,
}

var whichWords = map[string]Which{
	"this": WhichThis, "current": WhichThis, "that": WhichThis,
	"last": WhichLast, "final": WhichLast,
	"first": WhichFirst,
	"next":  WhichNext, "following": WhichNext,
	"previous": WhichPrevious, "preceding": WhichPrevious,
}

// docWords name the whole content.
var docWords = map[string]bool{
	"document": true, "doc": true, "text": true, "page": true, "file": true,
	"note": true, "email": true, "message": true, "field": true, "box": true,
}

// parseTarget reads a target from tokens: a unit ("this sentence", "the last
// paragraph", "the second line"), the selection ("this", "that"), everything,
// or a phrase to find. It returns false for an empty target.
func parseTarget(ts []tok) (Target, bool) {
	ws := tokWords(ts)
	for len(ws) > 0 && ws[0] == "the" && len(ws) > 1 {
		ts, ws = ts[1:], ws[1:]
	}
	if len(ws) == 0 {
		return Target{}, false
	}
	j := strings.Join(ws, " ")
	switch j {
	case "everything", "all", "all of it", "all text", "all the text", "whole document", "the whole document",
		"all of the text", "the whole thing", "whole thing", "everything here":
		return Target{Kind: TargetAll}, true
	case "this", "that", "it", "selection", "the selection", "selected text", "the selected text", "this one", "that one",
		"what is selected", "the selected":
		return Target{Kind: TargetSelection}, true
	}
	if len(ws) == 1 && docWords[ws[0]] || len(ws) == 2 && (ws[0] == "this" || ws[0] == "whole" || ws[0] == "entire") && docWords[ws[1]] {
		return Target{Kind: TargetAll}, true
	}
	// "the paragraph" alone is this paragraph (after "of": "end of the line").
	if len(ws) == 1 {
		if u, ok := unitWords[ws[0]]; ok && !strings.HasSuffix(ws[0], "s") {
			return Target{Kind: TargetUnit, Unit: u, Which: WhichThis}, true
		}
	}
	// <which> <unit>, "second sentence", "this paragraph".
	if len(ws) == 2 {
		if u, ok := unitWords[ws[1]]; ok && !strings.HasSuffix(ws[1], "s") {
			if wh, ok := whichWords[ws[0]]; ok {
				return Target{Kind: TargetUnit, Unit: u, Which: wh}, true
			}
			if n, ok := textedit.ParseOrdinal(ws[0]); ok {
				return Target{Kind: TargetUnit, Unit: u, Which: WhichNth, N: n}, true
			}
		}
	}
	// "the word brown" is the phrase brown.
	if len(ws) > 1 && (ws[0] == "word" || ws[0] == "phrase" || ws[0] == "words" || ws[0] == "text") {
		ts, ws = ts[1:], ws[1:]
	}
	if p := join(ts); p != "" && len(ws) > 0 {
		return Target{Kind: TargetPhrase, Phrase: p}, true
	}
	return Target{}, false
}

// ParseTarget reads a target phrase given to a tool: "this sentence", "the
// last paragraph", "everything", "from A to B", or the words to find. The
// range lets the AI replace a passage it found with screen_find in one call
// (ADR-0046 section 9); the spoken grammar takes a range only after "select".
func ParseTarget(s string) (Target, bool) {
	ts := tokenize(s)
	if ws := tokWords(ts); has(ws, 0, "from") {
		if to := indexOf(ts, 1, "to", "through", "until"); to > 1 && to < len(ts)-1 {
			if a, b := join(ts[1:to]), join(ts[to+1:]); a != "" && b != "" {
				return Target{Kind: TargetRange, Phrase: a, To: b}, true
			}
		}
	}
	return parseTarget(ts)
}

var boundaryWords = map[string]bool{
	"start": true, "beginning": true, "top": true, "front": true,
	"end": true, "bottom": true, "back": true,
}

// ParseEdit reads a spoken edit command. text is the command with the wake word
// already removed. It returns false for anything else; a phrase that is only
// loosely an edit ("find a good pizza place") is still returned, and the
// caller decides with Command.Strict whether to take it.
func ParseEdit(text string) (Command, bool) {
	ts := tokenize(text)
	for len(ts) > 0 && ts[0].w == "please" {
		ts = ts[1:]
	}
	for len(ts) > 0 && ts[len(ts)-1].w == "please" {
		ts = ts[:len(ts)-1]
	}
	if len(ts) == 0 {
		return Command{}, false
	}
	rest := ts[1:]
	switch ts[0].w {
	case "find":
		return phraseCommand(OpFind, rest)
	case "select", "highlight":
		return parseSelect(rest)
	case "replace":
		return parseReplace(rest)
	case "delete", "remove", "erase":
		return parseDelete(rest)
	case "after", "before":
		return parseAnchored(ts)
	case "insert":
		return parseInsert(rest)
	case "go", "move", "jump":
		return parseGoto(rest)
	case "undo":
		if r := tokWords(rest); len(r) == 0 || len(r) == 1 && r[0] == "that" {
			return Command{Op: OpUndo}, true
		}
	case "put", "restore":
		r := strings.Join(tokWords(rest), " ")
		switch r {
		case "it back", "that back", "it back the way it was", "that":
			return Command{Op: OpPutBack}, true
		}
	}
	return Command{}, false
}

func phraseCommand(op Op, ts []tok) (Command, bool) {
	t, ok := parseTarget(ts)
	if !ok {
		return Command{}, false
	}
	return Command{Op: op, Target: t}, true
}

func parseSelect(ts []tok) (Command, bool) {
	ws := tokWords(ts)
	if has(ws, 0, "from") {
		to := indexOf(ts, 1, "to", "through", "until")
		if to > 1 && to < len(ts)-1 {
			a, b := join(ts[1:to]), join(ts[to+1:])
			if a != "" && b != "" {
				return Command{Op: OpSelect, Target: Target{Kind: TargetRange, Phrase: a, To: b}}, true
			}
		}
		return Command{}, false
	}
	return phraseCommand(OpSelect, ts)
}

func parseDelete(ts []tok) (Command, bool) {
	t, ok := parseTarget(ts)
	if !ok {
		return Command{}, false
	}
	return Command{Op: OpDelete, Target: t}, true
}

// parseReplace reads "[all] A with B" and "this with B".
func parseReplace(ts []tok) (Command, bool) {
	all := false
	if len(ts) > 0 && ts[0].w == "all" && len(ts) > 1 {
		all, ts = true, ts[1:]
		// "replace all of the brown with red" is rare; "replace all with" has no A.
	}
	with := indexOf(ts, 1, "with")
	if with < 1 || with == len(ts)-1 {
		return Command{}, false
	}
	t, ok := parseTarget(ts[:with])
	if !ok {
		return Command{}, false
	}
	b := join(ts[with+1:])
	if b == "" {
		return Command{}, false
	}
	if all && t.Kind != TargetPhrase {
		return Command{}, false
	}
	return Command{Op: OpReplace, Target: t, Text: b, All: all}, true
}

// parseAnchored reads "after A write T" and "before A write T".
func parseAnchored(ts []tok) (Command, bool) {
	op := OpInsertAfter
	if ts[0].w == "before" {
		op = OpInsertBefore
	}
	verb := indexOf(ts, 2, "write", "type", "insert", "add", "put")
	if verb < 2 || verb == len(ts)-1 {
		return Command{}, false
	}
	t, ok := parseTarget(ts[1:verb])
	if !ok {
		return Command{}, false
	}
	txt := join(ts[verb+1:])
	if txt == "" {
		return Command{}, false
	}
	return Command{Op: op, Target: t, Text: txt}, true
}

// parseInsert reads "insert T after A" and "insert T before A". The text is
// quoted or runs up to the last "after" or "before".
func parseInsert(ts []tok) (Command, bool) {
	if len(ts) < 3 {
		return Command{}, false
	}
	i := lastIndexOf(ts, 1, "after", "before")
	if i < 1 || i == len(ts)-1 {
		return Command{}, false
	}
	op := OpInsertAfter
	if ts[i].w == "before" {
		op = OpInsertBefore
	}
	txt := join(ts[:i])
	t, ok := parseTarget(ts[i+1:])
	if !ok || txt == "" {
		return Command{}, false
	}
	return Command{Op: op, Target: t, Text: txt}, true
}

// parseGoto reads "go to <phrase>", "go to the start|end [of the <unit>]
// [and write T]", "move after <phrase>" and "move before <phrase>".
func parseGoto(ts []tok) (Command, bool) {
	ws := tokWords(ts)
	switch {
	case has(ws, 0, "after", "before") && len(ts) > 1:
		t, ok := parseTarget(ts[1:])
		if !ok {
			return Command{}, false
		}
		return Command{Op: OpGoto, Target: t, AtStart: ws[0] == "before"}, true
	case has(ws, 0, "to"):
		ts, ws = ts[1:], ws[1:]
	case has(ws, 0, "back", "up", "down", "right", "left"), len(ws) == 0:
		return Command{}, false // keys, not text
	default:
		return Command{}, false
	}
	// Peel "and write T" off the end.
	text := ""
	if and := indexOf(ts, 1, "and", "then"); and > 0 && and+2 < len(ts) {
		if has(tokWords(ts), and+1, "write", "type", "insert", "add", "dictate") {
			text = join(ts[and+2:])
			ts, ws = ts[:and], ws[:and]
		}
	}
	// "the start|end [of the <unit>]", also "the top of the document".
	i := 0
	if has(ws, i, "the") {
		i++
	}
	if i < len(ws) && boundaryWords[ws[i]] {
		atStart := ws[i] == "start" || ws[i] == "beginning" || ws[i] == "top" || ws[i] == "front"
		tgt := Target{Kind: TargetAll}
		rest := ws[i+1:]
		if len(rest) > 0 && rest[0] == "of" {
			t, ok := parseTarget(ts[i+2:])
			if !ok || t.Kind == TargetPhrase {
				return Command{}, false
			}
			tgt = t
		} else if len(rest) > 0 {
			return Command{}, false
		}
		return Command{Op: OpGoto, Target: tgt, AtStart: atStart, Text: text}, true
	}
	if text != "" {
		return Command{}, false
	}
	// "go to <phrase>" finds it; "go to the next sentence" is a unit.
	return phraseCommand(OpFind, ts)
}

// ReplyKind is a word said into an open candidate list or question.
type ReplyKind int

// Reply kinds.
const (
	ReplyNext ReplyKind = iota + 1
	ReplyPrevious
	// ReplyNth is "the second one": N, in the announced (nearest first) order.
	ReplyNth
	// ReplyLast is "the last one": the farthest from the caret.
	ReplyLast
	// ReplyFirstInDoc and ReplyLastInDoc are explicit document order.
	ReplyFirstInDoc
	ReplyLastInDoc
	ReplyYes
	ReplyNo
	ReplyCancel
)

// Reply is a short answer to a candidate list or a question.
type Reply struct {
	Kind ReplyKind
	N    int
}

var yesWords = map[string]bool{
	"yes": true, "yeah": true, "yep": true, "yup": true, "sure": true, "okay": true, "ok": true,
	"do it": true, "go ahead": true, "replace it": true, "that one": true, "this one": true,
	"yes please": true, "correct": true, "confirm": true, "affirmative": true, "delete it": true,
	"yes do it": true, "that's right": true, "thats right": true,
}

var noWords = map[string]bool{
	"no": true, "nope": true, "nah": true, "no thanks": true, "dont": true, "don't": true, "negative": true,
	"no don't": true, "no dont": true,
}

var cancelWords = map[string]bool{
	"cancel": true, "never mind": true, "nevermind": true, "forget it": true, "cancel that": true,
	"stop": true, "leave it": true, "drop it": true,
}

// ParseReply reads what can be said while a candidate list or a question is
// open: next, previous, "the second one", "the last one", yes, no, cancel.
// The follow-up window (#120, ADR-0047) accepts exactly these without the
// wake word.
func ParseReply(text string) (Reply, bool) {
	ws := tokWords(tokenize(text))
	for len(ws) > 0 && ws[0] == "please" {
		ws = ws[1:]
	}
	if len(ws) == 0 {
		return Reply{}, false
	}
	j := strings.Join(ws, " ")
	switch {
	case yesWords[j]:
		return Reply{Kind: ReplyYes}, true
	case noWords[j]:
		return Reply{Kind: ReplyNo}, true
	case cancelWords[j]:
		return Reply{Kind: ReplyCancel}, true
	}
	switch j {
	case "next", "next one", "the next one", "next match", "next result", "skip", "skip it", "another":
		return Reply{Kind: ReplyNext}, true
	case "previous", "previous one", "the previous one", "previous match", "go back", "back":
		return Reply{Kind: ReplyPrevious}, true
	case "last", "the last one", "last one":
		return Reply{Kind: ReplyLast}, true
	case "the first one in the document", "first one in the document", "first in the document", "the first in the document":
		return Reply{Kind: ReplyFirstInDoc}, true
	case "the last one in the document", "last one in the document", "last in the document", "the last in the document":
		return Reply{Kind: ReplyLastInDoc}, true
	}
	// "the second one", "second", "number two", "the 3rd one", "two".
	w := ws
	if has(w, 0, "the") {
		w = w[1:]
	}
	if has(w, 0, "number", "match", "result") {
		w = w[1:]
		if len(w) == 1 {
			if n, ok := textedit.ParseNumber(w[0]); ok && n > 0 {
				return Reply{Kind: ReplyNth, N: n}, true
			}
		}
	}
	if len(w) > 1 && w[len(w)-1] == "one" {
		w = w[:len(w)-1]
	}
	if len(w) == 1 {
		if n, ok := textedit.ParseOrdinal(w[0]); ok {
			return Reply{Kind: ReplyNth, N: n}, true
		}
	}
	return Reply{}, false
}
