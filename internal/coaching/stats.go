// Package coaching is opt-in speech coaching (ADR-0086): statistics on how
// the owner dictates (words, pace, filler words, corrections, long pauses
// and sentence length), a weekly summary with one tip, and short read-aloud
// exercises. Only numbers are kept, never the dictated text or audio: the
// text is looked at once, in memory, when a dictation is measured.
package coaching

import (
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/irobinson010/footman/internal/dictation"
	"github.com/irobinson010/footman/internal/speech"
)

// DefaultFillers are the filler words counted when coaching.fillers is not
// set (English). Spelling variants of a vocal filler count as it ("umm" is
// "um").
var DefaultFillers = []string{"um", "uh", "like", "you know", "sort of"}

// Pauses.
const (
	// LongPause is the shortest silence counted as a long pause.
	LongPause = 2 * time.Second
	// MaxPause is the longest: a longer silence is a break, not a pause.
	MaxPause = 30 * time.Second
)

// Stats are the numbers kept for one dictation. They never hold its text.
type Stats struct {
	// Words is how many words were dictated, not counting fillers or
	// spoken commands ("new line", "scratch that").
	Words int `json:"words"`
	// Speaking is how long the speech took.
	Speaking time.Duration `json:"speaking"`
	// Fillers counts filler words, and FillerCounts each one by its
	// entry in the list ("um", "you know").
	Fillers      int            `json:"fillers"`
	FillerCounts map[string]int `json:"filler_counts,omitempty"`
	// Corrections counts "scratch that" in the dictation and the
	// corrections made right after it (undo, replace, delete).
	Corrections int `json:"corrections"`
	// LongPauses counts silences of LongPause to MaxPause within the
	// dictation (from word timings) or before it in a dictation session.
	LongPauses int `json:"long_pauses"`
	// PausesKnown is true when pauses could be measured: the speech
	// engine gave word timings, or the dictation followed another in a
	// session. Otherwise LongPauses is 0 and says nothing.
	PausesKnown bool `json:"pauses_known"`
	// Sentences counts sentences (ended by . ? or !, and an unfinished
	// last one).
	Sentences int `json:"sentences"`
}

// WPM is the pace in words per minute, or 0 when nothing was timed.
func (s Stats) WPM() float64 {
	if s.Speaking <= 0 {
		return 0
	}
	return float64(s.Words) / s.Speaking.Minutes()
}

// Options are what Analyze counts.
type Options struct {
	// Fillers are the filler words and phrases (coaching.fillers). Nil
	// means DefaultFillers.
	Fillers []string
}

// vocal reports whether a filler is a sound rather than a word ("um", "uh"):
// such fillers always count. Other fillers ("like", "you know") are also
// ordinary words, and count only where they are set off as fillers.
func vocal(f string) bool { return slices.Contains(dictation.DefaultFillers, squeeze(f)) }

// squeeze drops repeated letters, so "ummm" and "uhh" match "um" and "uh".
func squeeze(w string) string {
	var b strings.Builder
	var last rune
	for i, r := range w {
		if i > 0 && r == last {
			continue
		}
		b.WriteRune(r)
		last = r
	}
	return b.String()
}

// determiners before "sort of" or "kind of" make it a noun ("what sort of
// day"), not a filler ("it's sort of done").
var determiners = []string{"a", "an", "the", "this", "that", "what", "which", "some", "any", "one", "every", "each", "no", "same", "my", "your", "our", "their", "his", "her", "its"}

// token is one word of a transcript, normalized, with whether punctuation
// sets it off: a comma or dash before it, or a comma, dash or sentence end
// after it.
type token struct {
	w             string
	before, after bool
	pause         bool // a comma or dash after it
}

func tokens(text string) []token {
	var out []token
	for _, f := range strings.Fields(text) {
		n := dictation.Norm(f)
		if n == "" {
			// A lone dash or ellipsis sets off the word before it.
			if len(out) > 0 {
				out[len(out)-1].after, out[len(out)-1].pause = true, true
			}
			continue
		}
		lead := f[:strings.IndexFunc(f, func(r rune) bool { return !unicode.IsPunct(r) })]
		t := token{w: n, pause: strings.ContainsAny(trail(f), ",;:-\u2014\u2026")}
		t.after = t.pause || strings.ContainsAny(trail(f), ".?!")
		t.before = strings.ContainsAny(lead, "-\u2014\u2026") || (len(out) > 0 && out[len(out)-1].pause)
		out = append(out, t)
	}
	return out
}

// trail returns the punctuation at the end of w.
func trail(w string) string {
	return w[len(strings.TrimRightFunc(w, unicode.IsPunct)):]
}

// commands are spoken commands in dictation, not dictated words.
func commands() [][]string {
	var out [][]string
	for _, c := range dictation.DefaultDictationCommands {
		out = append(out, strings.Fields(c.Phrase))
	}
	return out
}

// Analyze measures one dictation from its transcript, as heard (before
// fillers were removed), how long the speech took, and the word timings
// when the engine gave them. The text is not kept.
func Analyze(text string, speaking time.Duration, words []speech.Word, o Options) Stats {
	fillers := o.Fillers
	if fillers == nil {
		fillers = DefaultFillers
	}
	type phrase struct {
		name  string
		words []string
		vocal bool
	}
	var ps []phrase
	for _, f := range fillers {
		w := dictation.NormWords(f)
		if len(w) == 0 {
			continue
		}
		ps = append(ps, phrase{name: strings.Join(w, " "), words: w, vocal: len(w) == 1 && vocal(w[0])})
	}
	// Longer phrases first, so "you know" is not also "know".
	slices.SortStableFunc(ps, func(a, b phrase) int { return len(b.words) - len(a.words) })
	cmds := commands()

	s := Stats{}
	toks := tokens(text)
	matchAt := func(i int, want []string, sq bool) bool {
		if i+len(want) > len(toks) {
			return false
		}
		for j, w := range want {
			got := toks[i+j].w
			if sq {
				got = squeeze(got)
			}
			if got != w {
				return false
			}
		}
		return true
	}
	for i := 0; i < len(toks); {
		if k := slices.IndexFunc(cmds, func(c []string) bool { return matchAt(i, c, false) }); k >= 0 {
			if strings.Join(cmds[k], " ") == "scratch that" {
				s.Corrections++
			}
			i += len(cmds[k])
			continue
		}
		found := false
		for _, p := range ps {
			if p.vocal {
				if !matchAt(i, []string{squeeze(p.words[0])}, true) {
					continue
				}
			} else if !matchAt(i, p.words, false) || !setOff(toks, i, len(p.words)) {
				continue
			}
			s.Fillers++
			if s.FillerCounts == nil {
				s.FillerCounts = map[string]int{}
			}
			s.FillerCounts[p.name]++
			i += len(p.words)
			found = true
			break
		}
		if found {
			continue
		}
		s.Words++
		i++
	}
	s.Sentences = sentences(text, s.Words)

	s.Speaking = speaking
	if len(words) > 0 {
		if d := words[len(words)-1].End - words[0].Start; d > 0 {
			s.Speaking = d
		}
		s.PausesKnown = true
		for i := 1; i < len(words); i++ {
			if gap := words[i].Start - words[i-1].End; gap >= LongPause && gap <= MaxPause {
				s.LongPauses++
			}
		}
	}
	return s
}

// setOff reports whether the n words at i are used as a filler: set off by
// punctuation (", like,"), or, for "sort of" and "kind of", not after a
// determiner ("it's sort of done", not "what sort of day").
func setOff(toks []token, i, n int) bool {
	last := toks[i+n-1]
	if toks[i].before || last.after {
		return true
	}
	if n > 1 && last.w == "of" {
		return i == 0 || !slices.Contains(determiners, toks[i-1].w)
	}
	return false
}

// sentences counts the sentences of text: each . ? or ! after a word, and
// an unfinished last sentence. A dictation of words has at least one.
func sentences(text string, words int) int {
	if words == 0 {
		return 0
	}
	n := 0
	open := false
	for _, f := range strings.Fields(text) {
		if dictation.Norm(f) != "" {
			open = true
		}
		if open && strings.ContainsAny(trail(f), ".?!") && !strings.HasSuffix(f, "...") {
			n++
			open = false
		}
	}
	if open || n == 0 {
		n++
	}
	return n
}
