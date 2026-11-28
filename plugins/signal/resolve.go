package main

import (
	"fmt"
	"strings"
	"unicode"
)

// Match tiers, best first. A spoken name is compared with every name a
// person has, and the person gets the best tier.
const (
	tierFull   = 1 // the same words in the same order, or the same phone number
	tierWords  = 2 // every spoken word is a whole word of the name ("Kate" for "Kate Park")
	tierPrefix = 3 // every spoken word starts a word of the name ("Ell")
	tierTypo   = 4 // every spoken word is a small typo away from a word of the name ("Cate")
)

// ambiguousError: more than one person fits. The text is written for the AI
// to turn into a question for the user.
type ambiguousError struct {
	Spoken  string
	Options []string
}

func (e *ambiguousError) Error() string {
	return fmt.Sprintf("More than one person matches %q: %s. Ask the user which one they mean, then call again with the full name. Nothing was sent.",
		e.Spoken, strings.Join(e.Options, "; "))
}

// notFoundError: nobody fits.
type notFoundError struct{ Spoken string }

func (e *notFoundError) Error() string {
	return fmt.Sprintf("No contact matches %q. Use list_contacts to see who is available, or ask the user to repeat the name. Nothing was sent.", e.Spoken)
}

// suggestError: one person is close, but not close enough to send to
// without the user confirming the name.
type suggestError struct {
	Spoken  string
	Suggest string
}

func (e *suggestError) Error() string {
	return fmt.Sprintf("No contact is called %q exactly; the closest is %q. Ask the user whether they mean %s, then call again with %q. Nothing was sent.",
		e.Spoken, e.Suggest, e.Suggest, e.Suggest)
}

// resolve finds who the spoken name means in pool.
//
// For reading (exact=false) any tier may match. For sending (exact=true)
// only tiers full and words do, so the name the user hears read back is a
// name they actually said; a closer-but-not-exact match is returned as a
// suggestion to confirm. People who are saved contacts win over strangers at
// the same tier, which are only in the pool for reading.
func resolve(spoken string, pool []who, exact bool) (who, error) {
	spoken = strings.TrimSpace(spoken)
	sn := normalize(spoken)
	if sn == "" {
		return who{}, fmt.Errorf("contact is required: say whose messages or who to send to")
	}
	best, bestRank := []who(nil), 1<<30
	bestTier := 0
	for _, w := range pool {
		t := personTier(sn, w)
		if t == 0 {
			continue
		}
		rank := t * 2
		if !w.Contact {
			rank++
		}
		switch {
		case rank < bestRank:
			best, bestRank, bestTier = []who{w}, rank, t
		case rank == bestRank:
			best = append(best, w)
		}
	}
	switch {
	case len(best) == 0:
		return who{}, &notFoundError{Spoken: spoken}
	case len(best) > 1:
		return who{}, &ambiguousError{Spoken: spoken, Options: options(best)}
	case exact && bestTier > tierWords:
		return who{}, &suggestError{Spoken: spoken, Suggest: best[0].Display}
	}
	return best[0], nil
}

func options(ws []who) []string {
	var out []string
	for _, w := range ws {
		o := w.Display
		if !w.Contact {
			o += " (not in your contacts)"
		}
		out = append(out, o)
	}
	return out
}

// personTier is the best tier of the spoken (normalized) name against any
// of the person's names, or 0 for no match.
func personTier(spoken string, w who) int {
	best := 0
	consider := func(t int) {
		if t != 0 && (best == 0 || t < best) {
			best = t
		}
	}
	if digits(spoken) != "" && digits(spoken) == digits(w.Number) && len(digits(spoken)) >= 4 && onlyDigits(spoken) {
		consider(tierFull)
	}
	st := strings.Fields(spoken)
	for _, n := range append([]string{w.Display}, w.Names...) {
		nn := normalize(n)
		if nn == "" {
			continue
		}
		if nn == spoken {
			consider(tierFull)
			continue
		}
		nt := strings.Fields(nn)
		switch {
		case allMatch(st, nt, func(a, b string) bool { return a == b }):
			consider(tierWords)
		case allMatch(st, nt, func(a, b string) bool { return len([]rune(a)) >= 2 && strings.HasPrefix(b, a) }):
			consider(tierPrefix)
		case allMatch(st, nt, typo):
			consider(tierTypo)
		}
	}
	return best
}

// allMatch reports whether each spoken word matches a different word of the
// name.
func allMatch(spoken, name []string, ok func(spoken, name string) bool) bool {
	used := make([]bool, len(name))
	for _, s := range spoken {
		found := false
		for i, n := range name {
			if !used[i] && ok(s, n) {
				used[i], found = true, true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// typo: a word of three or more letters within one edit (two for long
// words) of the name's word.
func typo(spoken, name string) bool {
	r := []rune(spoken)
	if len(r) < 3 {
		return false
	}
	limit := 1
	if len(r) >= 7 {
		limit = 2
	}
	return editDistance(soundFold(spoken), soundFold(name)) <= limit
}

// soundFold maps spellings that sound alike to one, so "Cate" and "Kate",
// or "Katy" and "Katie", are no distance apart: y becomes i, ph becomes f,
// c and ck become k, z becomes s, and doubled letters are one.
func soundFold(s string) []rune {
	s = strings.NewReplacer("ph", "f", "ck", "k", "c", "k", "y", "i", "z", "s").Replace(s)
	var out []rune
	for _, r := range s {
		if len(out) == 0 || out[len(out)-1] != r {
			out = append(out, r)
		}
	}
	return out
}

func editDistance(a, b []rune) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(b)]
}

func digits(s string) string {
	var b strings.Builder
	for _, r := range s {
		if unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func onlyDigits(normalized string) bool {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsDigit(r) {
			return -1
		}
		return r
	}, normalized)) == ""
}
