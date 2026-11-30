package main

import (
	"errors"
	"strings"
	"testing"
)

func pool() []person {
	return []person{
		{Addr: "sam.lee@example.com", Display: "Sam Lee", Names: []string{"Sam Lee", "Samuel"}, Known: true},
		{Addr: "kate@example.com", Display: "Kate Park", Names: []string{"Kate Park"}, Known: true},
		{Addr: "kate.wong@example.org", Display: "Kate Wong", Names: []string{"Kate Wong"}, Known: true},
		{Addr: "mom@example.org", Display: "Mom", Names: []string{"Mom", "Maria Ng"}, Known: true},
		{Addr: "jose@example.org", Display: "José Núñez", Names: []string{"José Núñez"}, Known: true},
		{Addr: "noah@example.net", Display: "noah@example.net"}, // wrote in; the owner never wrote back
		{Addr: "stranger@example.net", Display: "Stranger Sam", Names: []string{"Stranger Sam"}},
	}
}

func TestResolveRecipient(t *testing.T) {
	for _, tc := range []struct {
		spoken string
		want   string // an address, or ""
		kind   string // "ambiguous", "notfound", "suggest", "unknown"
	}{
		{"Sam Lee", "sam.lee@example.com", ""},
		{"sam lee", "sam.lee@example.com", ""},
		{"Lee Sam", "sam.lee@example.com", ""}, // words in another order
		{"Sam", "sam.lee@example.com", ""},     // a whole word; the stranger Sam has only written in
		{"Mom", "mom@example.org", ""},         // a nickname
		{"maria", "mom@example.org", ""},       // another name the same address was seen with
		{"jose nunez", "jose@example.org", ""}, // accents folded
		{"Kate", "", "ambiguous"},
		{"Kate Park", "kate@example.com", ""},
		{"Cate Park", "", "suggest"},
		{"Sa", "", "suggest"}, // a prefix is only a suggestion
		{"Zed", "", "notfound"},
		{"noah", "", "unknown"}, // only an address-part match, and never written to
		{"Stranger Sam", "", "unknown"},
		{"kate@example.com", "kate@example.com", ""},
	} {
		got, err := resolveRecipient(tc.spoken, pool())
		switch tc.kind {
		case "":
			if err != nil || got.Addr != tc.want {
				t.Errorf("resolveRecipient(%q) = %q, %v; want %q", tc.spoken, got.Addr, err, tc.want)
			}
		case "ambiguous":
			var e *ambiguousError
			if !errors.As(err, &e) || len(e.Options) != 2 {
				t.Errorf("resolveRecipient(%q) = %q, %v; want ambiguous", tc.spoken, got.Addr, err)
			}
		case "notfound":
			var e *notFoundError
			if !errors.As(err, &e) {
				t.Errorf("resolveRecipient(%q) = %q, %v; want not found", tc.spoken, got.Addr, err)
			}
		case "suggest":
			var e *suggestError
			if !errors.As(err, &e) {
				t.Errorf("resolveRecipient(%q) = %q, %v; want a suggestion", tc.spoken, got.Addr, err)
			}
		case "unknown":
			var e *unknownRecipientError
			if !errors.As(err, &e) {
				t.Errorf("resolveRecipient(%q) = %q, %v; want unknown recipient", tc.spoken, got.Addr, err)
			}
		}
	}
	if _, err := resolveRecipient("  ", pool()); err == nil {
		t.Error("an empty name resolved")
	}
}

func TestCandidatesForReading(t *testing.T) {
	// Reading takes every Kate, a typo, and a prefix.
	for _, tc := range []struct {
		spoken string
		n      int
	}{
		{"Kate", 2},
		{"Cate Wong", 1},
		{"Ell", 0},
		{"stran", 1},
	} {
		best, _ := candidates(tc.spoken, pool(), false)
		if len(best) != tc.n {
			t.Errorf("candidates(%q) = %d people, want %d: %+v", tc.spoken, len(best), tc.n, best)
		}
	}
	// For sending, a person the owner has emailed beats one who only wrote in.
	p := pool()
	p = append(p, person{Addr: "kate.imposter@example.net", Display: "Kate Park", Names: []string{"Kate Park"}})
	best, _ := candidates("Kate Park", p, true)
	if len(best) != 1 || best[0].Addr != "kate@example.com" {
		t.Errorf("known person did not win: %+v", best)
	}
	best, _ = candidates("Kate Park", p, false)
	if len(best) != 2 {
		t.Errorf("reading should see both: %+v", best)
	}
}

func TestMessageErrorsAreWrittenForTheAI(t *testing.T) {
	_, err := resolveRecipient("Kate", pool())
	for _, want := range []string{"More than one person", "Kate Park <kate@example.com>", "Kate Wong <kate.wong@example.org>", "Nothing was sent"} {
		if !contains(err.Error(), want) {
			t.Errorf("missing %q in %q", want, err)
		}
	}
	_, err = resolveRecipient("Stranger Sam", pool())
	for _, want := range []string{"never emailed them", "stranger@example.net", "faked"} {
		if !contains(err.Error(), want) {
			t.Errorf("missing %q in %q", want, err)
		}
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }
