package main

import (
	"context"
	"crypto/tls"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
)

// source is where an account's events come from.
type source interface {
	// events returns the raw events that may touch [from, to). A feed
	// returns all of its events.
	events(ctx context.Context, from, to time.Time) ([]vevent, error)
	// calendars names the calendars in the account (a feed: its own name,
	// if it has one).
	calendars(ctx context.Context) ([]string, error)
}

// account is one calendar account at run time.
type account struct {
	name string
	kind string
	src  source
	// err is why the account cannot be used; the others still work.
	err error
}

// newAccount wires an Account to its source. Nothing is fetched until a
// tool asks.
func newAccount(a Account, st Settings, loc *time.Location, now func() time.Time, tlsCfg *tls.Config, logf func(string, ...any)) *account {
	c := &account{name: a.Name, kind: a.Kind, err: a.Err}
	if c.err != nil {
		return c
	}
	u, err := normalizeURL(a.URL)
	if err != nil {
		c.err = err
		return c
	}
	client := newHTTPClient(tlsCfg)
	if a.Kind == kindCalDAV {
		c.src = &caldavSource{base: u, user: a.Username, pass: a.Password, client: client, local: loc, now: now, account: a.Name, logf: logf}
	} else {
		c.src = &icsSource{url: u, client: client, local: loc, refresh: st.Refresh, now: now, account: a.Name}
	}
	return c
}

// usable says why the account cannot be used, in words for the AI.
func (c *account) usable() error {
	if c.err != nil {
		return fmt.Errorf("the calendar %q is not set up: %w", c.name, c.err)
	}
	return nil
}

// app is the plugin's state: the accounts (the first is the main one), the
// owner's zone and the clock.
type app struct {
	accounts []*account
	loc      *time.Location
	now      func() time.Time
	logf     func(string, ...any)
}

func (a *app) multi() bool { return len(a.accounts) > 1 }

func (a *app) accountNames() string {
	var names []string
	for _, c := range a.accounts {
		names = append(names, c.name)
	}
	return strings.Join(names, ", ")
}

// accountNote is added to the tool descriptions when there is more than one
// account, so the AI knows the names.
func (a *app) accountNote() string {
	if !a.multi() {
		return ""
	}
	return fmt.Sprintf(" The user has %d calendar accounts: %s. Leave calendar out to look at all of them.", len(a.accounts), a.accountNames())
}

// target is what a calendar filter picked: an account, and maybe one
// calendar inside it.
type target struct {
	acct     *account
	calendar string // "" for the whole account
}

// genericWords are said around a calendar's name and mean nothing.
var genericWords = map[string]bool{"calendar": true, "calendars": true, "cal": true, "my": true, "the": true, "account": true, "on": true, "in": true, "agenda": true, "schedule": true}

// words splits a name into lowercase words of letters and digits.
func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
}

func meaningful(s string) []string {
	var out []string
	for _, w := range words(s) {
		if !genericWords[w] {
			out = append(out, w)
		}
	}
	return out
}

// matchTier is how well the spoken words fit a name: 1 the same words, 2
// every spoken word is a word of the name, 3 every spoken word starts a
// word of the name; 0 no fit.
func matchTier(spoken, name []string) int {
	if len(spoken) == 0 || len(name) == 0 {
		return 0
	}
	if strings.Join(spoken, " ") == strings.Join(name, " ") {
		return 1
	}
	all := func(fits func(s, n string) bool) bool {
		for _, s := range spoken {
			found := false
			for _, n := range name {
				if fits(s, n) {
					found = true
					break
				}
			}
			if !found {
				return false
			}
		}
		return true
	}
	if all(func(s, n string) bool { return s == n }) {
		return 2
	}
	if all(func(s, n string) bool { return len(s) >= 3 && strings.HasPrefix(n, s) }) {
		return 3
	}
	return 0
}

// pick finds the accounts and calendars the owner named. An empty name is
// every account. Nothing is guessed: no fit and two equal fits are errors
// for the AI to turn into a question.
func (a *app) pick(ctx context.Context, spoken string) ([]target, error) {
	said := meaningful(spoken)
	if len(said) == 0 {
		var all []target
		for _, c := range a.accounts {
			all = append(all, target{acct: c})
		}
		return all, nil
	}
	var cands []pickCand
	for i, c := range a.accounts {
		names := [][]string{meaningful(c.name)}
		if i == 0 {
			names = append(names, []string{mainAccountName})
		}
		best := 0
		for _, n := range names {
			if t := matchTier(said, n); t > 0 && (best == 0 || t < best) {
				best = t
			}
		}
		if best > 0 {
			cands = append(cands, pickCand{target{acct: c}, c.name, best})
		}
	}
	// Calendars inside the accounts are looked at only when no account
	// name fits as well as the same words.
	if !hasTier(cands, 1) {
		for _, c := range a.accounts {
			if c.src == nil {
				continue
			}
			names, err := c.src.calendars(ctx)
			if err != nil {
				continue
			}
			for _, n := range names {
				if t := matchTier(said, meaningful(n)); t > 0 {
					cands = append(cands, pickCand{target{acct: c, calendar: n}, n, t})
				}
			}
		}
	}
	best := 0
	for _, c := range cands {
		if best == 0 || c.tier < best {
			best = c.tier
		}
	}
	var out []target
	var labels []string
	seen := map[string]bool{}
	for _, c := range cands {
		k := c.t.acct.name + "\x00" + c.t.calendar
		if c.tier != best || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, c.t)
		labels = append(labels, c.label)
	}
	switch {
	case len(out) == 0:
		return nil, fmt.Errorf("there is no calendar called %q. The calendars are: %s. Ask the user which one they mean, then call again", clean(spoken, 60), a.allCalendarNames(ctx))
	case len(out) > 1:
		return nil, fmt.Errorf("more than one calendar fits %q: %s. Ask the user which one they mean, then call again with its exact name", clean(spoken, 60), strings.Join(labels, ", "))
	}
	return out, nil
}

// pickCand is an account or calendar that fits a spoken name.
type pickCand struct {
	t     target
	label string
	tier  int
}

func hasTier(cs []pickCand, tier int) bool {
	for _, c := range cs {
		if c.tier == tier {
			return true
		}
	}
	return false
}

// allCalendarNames lists the accounts and, where known, their calendars.
func (a *app) allCalendarNames(ctx context.Context) string {
	var parts []string
	for _, c := range a.accounts {
		if c.src == nil {
			parts = append(parts, c.name)
			continue
		}
		names, err := c.src.calendars(ctx)
		if err != nil || len(names) == 0 || (len(names) == 1 && strings.EqualFold(names[0], c.name)) {
			parts = append(parts, c.name)
			continue
		}
		parts = append(parts, fmt.Sprintf("%s (%s)", c.name, strings.Join(names, ", ")))
	}
	return strings.Join(parts, "; ")
}

// collect fetches and expands the events of the targets in [from, to).
// problems names accounts that could not be read; err is set only when
// none could.
func (a *app) collect(ctx context.Context, targets []target, from, to time.Time) (evs []event, problems []string, err error) {
	type res struct {
		evs []event
		cut int // recurring events not worked out in full
		err error
	}
	results := make([]res, len(targets))
	var wg sync.WaitGroup
	for i, t := range targets {
		if uerr := t.acct.usable(); uerr != nil {
			results[i] = res{err: uerr}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			raw, err := t.acct.src.events(ctx, from, to)
			if err != nil {
				results[i] = res{err: err}
				return
			}
			occ, cut := expandAll(raw, from, to, a.loc)
			var keep []event
			for _, e := range occ {
				if t.calendar != "" && !strings.EqualFold(e.Calendar, t.calendar) && t.acct.kind != kindICS {
					continue
				}
				e.Account = t.acct.name
				keep = append(keep, e)
			}
			results[i] = res{evs: keep, cut: cut}
		}()
	}
	wg.Wait()
	failed := 0
	var firstErr error
	for i, r := range results {
		if r.err != nil {
			failed++
			if firstErr == nil {
				firstErr = r.err
			}
			problems = append(problems, fmt.Sprintf("the %s calendar could not be read: %s", targets[i].acct.name, userError(r.err)))
			if a.logf != nil {
				a.logf("account %d: %s", i+1, kindOf(r.err))
			}
			continue
		}
		evs = append(evs, r.evs...)
		if r.cut > 0 {
			problems = append(problems, fmt.Sprintf("%d repeating event(s) on the %s calendar repeat too often for too long to be worked out in full, so some of their times may be missing", r.cut, targets[i].acct.name))
		}
	}
	if failed == len(results) && firstErr != nil {
		if len(results) == 1 {
			return nil, nil, firstErr
		}
		return nil, problems, firstErr
	}
	sortEvents(evs)
	return dedupe(evs), problems, nil
}
