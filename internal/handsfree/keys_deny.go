package handsfree

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/irobinson010/footman/internal/platform"
)

// DefaultDeny are the chords never pressed by voice unless the user changes
// keys.deny (ADR-0046 section 5): the ones that log out, switch to a text
// console or open Footman's own launcher. A pattern lists modifiers and a key
// ("Ctrl+Alt+Delete"); a chord is denied when it has at least those
// modifiers and that key. The key may be "F*" (any function key) or "*" (any
// key).
var DefaultDeny = []string{"Ctrl+Alt+Delete", "Ctrl+Alt+F*", "Super+Space"}

// DenyList is a set of chords that are never pressed by voice.
type DenyList struct{ rules []denyRule }

type denyRule struct {
	mods map[string]bool
	key  string // canonical name, "F*" or "*"
}

// NewDenyList reads patterns such as "Ctrl+Alt+Delete". Modifier and key
// names are spelled as in the spoken form's results, with the usual
// aliases (Control, Del, Win, Return) and any case. An empty pattern is
// ignored.
func NewDenyList(patterns []string) DenyList {
	var d DenyList
	for _, p := range patterns {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		parts := strings.Split(p, "+")
		r := denyRule{mods: map[string]bool{}}
		for i, part := range parts {
			part = strings.ToLower(strings.TrimSpace(part))
			if i < len(parts)-1 {
				if m, ok := modifiers[part]; ok {
					r.mods[m] = true
				}
				continue
			}
			r.key = canonKey(part)
		}
		d.rules = append(d.rules, r)
	}
	return d
}

// canonKey is the canonical name of a key written in a pattern.
func canonKey(k string) string {
	switch k {
	case "*", "f*":
		return strings.ToUpper(k)
	}
	if n, ok := keyNames[k]; ok {
		return n
	}
	if n, ok := resolveKey([]string{k}); ok {
		return n
	}
	return k
}

// Denied reports whether combo (as in Step.Combo) matches a pattern.
func (d DenyList) Denied(combo string) bool {
	mods, key := splitCombo(combo)
	have := map[string]bool{}
	for _, m := range mods {
		have[m] = true
	}
	for _, r := range d.rules {
		if !r.matchesKey(key) {
			continue
		}
		all := true
		for m := range r.mods {
			if !have[m] {
				all = false
				break
			}
		}
		if all {
			return true
		}
	}
	return false
}

func (r denyRule) matchesKey(key string) bool {
	switch r.key {
	case "*":
		return true
	case "F*":
		n, err := strconv.Atoi(strings.TrimPrefix(key, "F"))
		return strings.HasPrefix(key, "F") && err == nil && n >= 1
	}
	return strings.EqualFold(r.key, key)
}

// FirstDenied returns the first chord of s the list denies.
func (d DenyList) FirstDenied(s Sequence) (combo string, denied bool) {
	for _, st := range s {
		if d.Denied(st.Combo) {
			return st.Combo, true
		}
	}
	return "", false
}

// SpokenCombo is a chord in words, for a reply.
func SpokenCombo(combo string) string { return spokenCombo(combo) }

// StepGap is the pause between presses, so an app that opens something on a
// chord (a new tab) is ready for the next one.
var StepGap = 25 * time.Millisecond

// Send presses the sequence through in, each chord Count times, and stops at
// the first error or when ctx ends. It does not check the deny list or the
// terminal rule: the caller does (see DenyList and Sequence.HasEnter).
func Send(ctx context.Context, in platform.InputKeys, s Sequence) error {
	first := true
	for _, st := range s {
		for range st.Count {
			if !first && StepGap > 0 {
				select {
				case <-time.After(StepGap):
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			first = false
			if err := in.Key(ctx, st.Combo); err != nil {
				return err
			}
		}
	}
	return nil
}
