package main

import (
	"fmt"
	"strings"
	"unicode"
)

// A spoken chat or team name is compared with each name it goes by. The
// tiers follow the Claude sessions and email plugins (ADR-0057, ADR-0075):
// the same words, then whole words, then word prefixes, then small slips.
// The best tier wins; two names at the best tier is an error that names
// them, for the AI to turn into a question. Sending takes only the first two
// tiers.
const (
	tierFull   = 1 // the same words
	tierWords  = 2 // every spoken word is a whole word of the name ("Sam" for "Sam Lee")
	tierPrefix = 3 // every spoken word starts a word of the name ("Sa")
	tierTypo   = 4 // every spoken word is a small slip away from a word of the name ("Noa")
)

// fillers are words said around a name that are not part of it: "my chat
// with Sam", "the design channel".
var fillers = map[string]bool{
	"the": true, "a": true, "my": true, "chat": true, "chats": true, "teams": true, "team": true,
	"with": true, "in": true, "on": true, "of": true, "channel": true, "group": true, "conversation": true,
	"to": true, "from": true, "called": true, "named": true,
}

// normalize lowercases, folds punctuation to spaces and keeps letters and
// digits.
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

// spokenWords is the name said, without filler words; when every word is a
// filler the words are kept.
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
	if len(a) < 3 || len(b) < 3 {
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

// named is something that can be picked by name: a chat, a team, a channel.
type named interface{ displayName() string }

// pick returns the one item spoken names best. maxTier limits how loose a
// match may be (tierWords for sending). what is "chat" or "team", for the
// errors.
func pick[T named](spoken string, items []T, maxTier int, what string) (T, int, error) {
	var zero T
	words := spokenWords(spoken)
	best, bestTier := []T(nil), 0
	for _, it := range items {
		t := tierOf(words, normalize(it.displayName()))
		switch {
		case t == 0:
		case bestTier == 0 || t < bestTier:
			best, bestTier = []T{it}, t
		case t == bestTier:
			best = append(best, it)
		}
	}
	switch {
	case len(best) == 0:
		return zero, 0, fmt.Errorf("no %s matches %q", what, clean(spoken, 60))
	case len(best) > 1:
		var names []string
		for _, b := range best[:min(len(best), 4)] {
			names = append(names, fmt.Sprintf("%q", clean(b.displayName(), 60)))
		}
		return zero, 0, fmt.Errorf("more than one %s matches %q: %s. Ask the user which one", what, clean(spoken, 60), join(names))
	case bestTier > maxTier:
		return best[0], bestTier, fmt.Errorf("no %s is called %q; the closest is %q. Ask the user, and call again with that name if it is the one", what, clean(spoken, 60), clean(best[0].displayName(), 60))
	}
	return best[0], bestTier, nil
}
