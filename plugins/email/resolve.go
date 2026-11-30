package main

import (
	"fmt"
	"strings"
	"unicode"
)

// person is someone the owner corresponds with, learned from mail headers.
type person struct {
	Display string   // the best name to show, or the address
	Addr    string   // lowercase address
	Names   []string // every display name seen with this address
	// Known: the owner has sent mail to this address. People who have only
	// written in are less trusted as recipients (anyone can put any name in
	// a From header).
	Known bool
}

// Match tiers, best first, as in the Signal plugin.
const (
	tierFull   = 1 // the same words in the same order, or the same address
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
	return fmt.Sprintf("More than one person matches %q: %s. Ask the user which one they mean, then call again with the full name or the address. Nothing was sent.",
		e.Spoken, strings.Join(e.Options, "; "))
}

// notFoundError: nobody fits.
type notFoundError struct{ Spoken string }

func (e *notFoundError) Error() string {
	return fmt.Sprintf("No recent correspondent matches %q. Ask the user to repeat the name or to spell out the email address, then call again with the address. Nothing was sent.", e.Spoken)
}

// suggestError: one person is close, but not close enough to send to
// without the user confirming the name.
type suggestError struct {
	Spoken  string
	Suggest string
}

func (e *suggestError) Error() string {
	return fmt.Sprintf("Nobody is called %q exactly; the closest is %q. Ask the user whether they mean %s, then call again with %q. Nothing was sent.",
		e.Spoken, e.Suggest, e.Suggest, e.Suggest)
}

// unknownRecipientError: the person has written to the owner but the owner
// has never written to them. A name in a From header proves nothing, so the
// address must be confirmed (and is then read back in the confirmation).
type unknownRecipientError struct {
	Spoken string
	P      person
}

func (e *unknownRecipientError) Error() string {
	return fmt.Sprintf("%s (%s) has written to the user, but the user has never emailed them, and a sender's name can be faked. Tell the user the address and ask them to confirm it, then call again with the address %s as the recipient. Nothing was sent.",
		e.P.Display, e.P.Addr, e.P.Addr)
}

// candidates are the people the spoken name fits at the best tier. With
// preferKnown, people the owner has emailed beat people who only wrote in at
// the same tier (for sending); without it they are equal (for reading, where
// "mail from Kate" should include every Kate). The tier is returned too.
func candidates(spoken string, pool []person, preferKnown bool) ([]person, int) {
	sn := normalize(spoken)
	if sn == "" {
		return nil, 0
	}
	best, bestRank, bestTier := []person(nil), 1<<30, 0
	for _, p := range pool {
		t := personTier(sn, spoken, p)
		if t == 0 {
			continue
		}
		rank := t * 2
		if preferKnown && !p.Known {
			rank++
		}
		switch {
		case rank < bestRank:
			best, bestRank, bestTier = []person{p}, rank, t
		case rank == bestRank:
			best = append(best, p)
		}
	}
	return best, bestTier
}

// resolveRecipient finds who the owner means to send to. Only whole-word
// matches are accepted (a prefix or a typo comes back as a suggestion), so
// the name read back in the confirmation is made of words the owner said.
func resolveRecipient(spoken string, pool []person) (person, error) {
	spoken = strings.TrimSpace(spoken)
	if normalize(spoken) == "" {
		return person{}, fmt.Errorf("recipient is required: say who to send to")
	}
	best, tier := candidates(spoken, pool, true)
	switch {
	case len(best) == 0:
		return person{}, &notFoundError{Spoken: spoken}
	case len(best) > 1:
		return person{}, &ambiguousError{Spoken: spoken, Options: options(best)}
	case tier > tierWords:
		return person{}, &suggestError{Spoken: spoken, Suggest: best[0].Display}
	case !best[0].Known:
		return person{}, &unknownRecipientError{Spoken: spoken, P: best[0]}
	}
	return best[0], nil
}

func options(ps []person) []string {
	var out []string
	for _, p := range ps {
		o := p.Display
		if p.Display != p.Addr {
			o += " <" + p.Addr + ">"
		}
		if !p.Known {
			o += " (has written to you)"
		}
		out = append(out, o)
	}
	return out
}

// personTier is the best tier of the spoken name against any of the
// person's names, or 0 for no match.
func personTier(spoken, raw string, p person) int {
	best := 0
	consider := func(t int) {
		if t != 0 && (best == 0 || t < best) {
			best = t
		}
	}
	if strings.Contains(raw, "@") && strings.EqualFold(strings.TrimSpace(raw), p.Addr) {
		consider(tierFull)
	}
	st := strings.Fields(spoken)
	names := append([]string{p.Display}, p.Names...)
	local := ""
	if i := strings.LastIndex(p.Addr, "@"); i > 0 {
		local = normalize(p.Addr[:i]) // kate.park@... is "kate park"
	}
	for _, n := range append(names, local) {
		nn := normalize(n)
		if nn == "" {
			continue
		}
		if nn == spoken {
			if n == local && n != "" {
				consider(tierWords) // an address's first part is a weaker clue than a name
			} else {
				consider(tierFull)
			}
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
// or "Katy" and "Katie", are no distance apart.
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

// normalize lowercases, folds common accents and keeps only letters,
// digits and single spaces.
func normalize(s string) string {
	var b strings.Builder
	space := true
	for _, r := range strings.ToLower(s) {
		r = fold(r)
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
			space = false
		case !space:
			b.WriteByte(' ')
			space = true
		}
	}
	return strings.TrimSpace(b.String())
}

var accents = map[rune]rune{
	'à': 'a', 'á': 'a', 'â': 'a', 'ã': 'a', 'ä': 'a', 'å': 'a', 'ç': 'c', 'è': 'e', 'é': 'e', 'ê': 'e', 'ë': 'e',
	'ì': 'i', 'í': 'i', 'î': 'i', 'ï': 'i', 'ñ': 'n', 'ò': 'o', 'ó': 'o', 'ô': 'o', 'õ': 'o', 'ö': 'o', 'ø': 'o',
	'ù': 'u', 'ú': 'u', 'û': 'u', 'ü': 'u', 'ý': 'y', 'ÿ': 'y',
}

func fold(r rune) rune {
	if f, ok := accents[r]; ok {
		return f
	}
	return r
}
