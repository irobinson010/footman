package main

import (
	"fmt"
	"strings"
	"unicode"
)

// A spoken session name is compared with each name a session goes by: its
// own name, its AI title and its project folder (with "-" and "_" read as
// spaces). The best tier wins; two sessions at the best tier is an error
// that names them, for the AI to turn into a question.
const (
	tierFull   = 1 // the same words
	tierWords  = 2 // every spoken word is a whole word of the name ("footman" for "footman web")
	tierPrefix = 3 // every spoken word starts a word of the name ("foot")
	tierTypo   = 4 // every spoken word is a small slip away from a word of the name ("footmen")
)

// fillers are words said around a name that are not part of it: "the
// footman session", "my Claude session for demo".
var fillers = map[string]bool{
	"the": true, "a": true, "my": true, "session": true, "sessions": true, "claude": true,
	"code": true, "one": true, "for": true, "in": true, "on": true, "of": true, "project": true,
	"folder": true, "that": true, "is": true, "called": true, "named": true,
}

// normalize lowercases, folds separators and punctuation to spaces and
// keeps letters and digits.
func normalize(s string) []string {
	s = strings.ToLower(s)
	s = strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return ' '
	}, s)
	return strings.Fields(s)
}

// spokenWords is the name the owner said, without the filler words. When
// every word is a filler ("the claude session"), the words are kept.
func spokenWords(s string) []string {
	all := normalize(s)
	var out []string
	for _, w := range all {
		if !fillers[w] {
			out = append(out, w)
		}
	}
	if len(out) == 0 {
		return all
	}
	return out
}

// names are the names a session goes by, as word lists.
func (s *Session) names() [][]string {
	var out [][]string
	for _, n := range []string{s.Name, s.Title, s.folder(), s.Branch} {
		if w := normalize(n); len(w) > 0 {
			out = append(out, w)
		}
	}
	return out
}

// tierOf is how well spoken matches name (0: not at all).
func tierOf(spoken, name []string) int {
	if len(spoken) == 0 || len(name) == 0 {
		return 0
	}
	if strings.Join(spoken, " ") == strings.Join(name, " ") || strings.Join(spoken, "") == strings.Join(name, "") {
		return tierFull
	}
	tier := tierWords
	for _, sw := range spoken {
		best := 0
		for _, nw := range name {
			t := 0
			switch {
			case sw == nw:
				t = tierWords
			case len(sw) >= 2 && strings.HasPrefix(nw, sw):
				t = tierPrefix
			case nearWord(sw, nw):
				t = tierTypo
			}
			if t != 0 && (best == 0 || t < best) {
				best = t
			}
		}
		if best == 0 {
			return 0
		}
		tier = max(tier, best)
	}
	return tier
}

// nearWord reports a small slip: one edit for short words, two for long ones.
func nearWord(a, b string) bool {
	if len(a) < 4 || len(b) < 4 {
		return false
	}
	limit := 1
	if len(a) >= 8 {
		limit = 2
	}
	return editDistance(a, b) <= limit
}

func editDistance(a, b string) int {
	ar, br := []rune(a), []rune(b)
	prev := make([]int, len(br)+1)
	cur := make([]int, len(br)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ar); i++ {
		cur[0] = i
		for j := 1; j <= len(br); j++ {
			cost := 1
			if ar[i-1] == br[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev, cur = cur, prev
	}
	return prev[len(br)]
}

// findSession picks the session the owner named. With no name and one
// session, that one; with no name and several, an error that lists them.
func findSession(spoken string, all []*Session) (*Session, error) {
	if len(all) == 0 {
		return nil, errNoSessions
	}
	words := spokenWords(spoken)
	if len(words) == 0 {
		if len(all) == 1 {
			return all[0], nil
		}
		return nil, spokenf("There are %s: %s. Ask the user which one they mean.", count(len(all), "session", "sessions"), labelList(all))
	}
	var best []*Session
	bestTier := 1 << 30
	for _, s := range all {
		t := 0
		for _, n := range s.names() {
			if nt := tierOf(words, n); nt != 0 && (t == 0 || nt < t) {
				t = nt
			}
		}
		switch {
		case t == 0:
		case t < bestTier:
			best, bestTier = []*Session{s}, t
		case t == bestTier:
			best = append(best, s)
		}
	}
	switch len(best) {
	case 0:
		return nil, spokenf("No Claude session matches %q. The sessions running are: %s.", strings.Join(words, " "), labelList(all))
	case 1:
		return best[0], nil
	}
	return nil, spokenf("More than one Claude session matches %q: %s. Ask the user which one they mean.", strings.Join(words, " "), labelList(best))
}

// labelList names sessions for an error or a question: "footman (in
// footman), demo (in demo)".
func labelList(ss []*Session) string {
	var parts []string
	for _, s := range ss {
		l := s.label()
		if f := speakableLabel(s.folder()); f != "" && !strings.EqualFold(f, l) {
			l += " (in " + f + ")"
		}
		parts = append(parts, l)
	}
	return joinAnd(parts)
}

// spoken is an error written as a sentence for the owner or the AI.
type spoken string

func (e spoken) Error() string { return string(e) }

func spokenf(format string, a ...any) error { return spoken(fmt.Sprintf(format, a...)) }
