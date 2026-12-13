package main

import (
	"context"
	"strings"
	"time"
)

// reminder announces timed events a set time before they start ("Team sync
// in 10 minutes"). It is off unless the owner sets reminders, and runs only
// when the core's handshake offers footman/notify (ADR-0079 section 6).
type reminder struct {
	app  *app
	lead time.Duration
	// tick is how often the events are looked at; refresh how often they
	// are fetched again.
	tick    time.Duration
	refresh time.Duration
	say     func(string)

	fetchedAt time.Time
	upcoming  []event
	told      map[string]time.Time // event key -> its start
}

func newReminder(a *app, lead, tick, refresh time.Duration, say func(string)) *reminder {
	return &reminder{app: a, lead: lead, tick: tick, refresh: refresh, say: say, told: map[string]time.Time{}}
}

// run looks at the events every tick until ctx ends. The first look waits
// settle: the host also starts a plugin for a moment just to list its tools
// (ADR-0053), and that short-lived copy must not fetch or speak.
func (r *reminder) run(ctx context.Context, settle time.Duration) {
	select {
	case <-ctx.Done():
		return
	case <-time.After(settle):
	}
	t := time.NewTicker(r.tick)
	defer t.Stop()
	for {
		r.look(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func eventKey(e event) string {
	return e.Account + "\x00" + e.UID + "\x00" + e.Start.UTC().Format(time.RFC3339) + "\x00" + e.Title
}

// look fetches the coming events when the copy is old, and announces every
// event whose reminder time has come and that has not been announced. An
// event that starts within the lead time when Footman starts is announced
// too: that is when the owner wants to hear it.
func (r *reminder) look(ctx context.Context) {
	now := r.app.now()
	if r.fetchedAt.IsZero() || now.Sub(r.fetchedAt) >= r.refresh {
		var targets []target
		for _, c := range r.app.accounts {
			targets = append(targets, target{acct: c})
		}
		fctx, cancel := context.WithTimeout(ctx, callTimeout)
		evs, _, err := r.app.collect(fctx, targets, now, now.Add(r.lead+2*r.refresh+r.tick))
		cancel()
		if err == nil {
			r.upcoming, r.fetchedAt = evs, now
		} else if r.app.logf != nil {
			r.app.logf("reminders: could not read the calendars: %s", kindOf(err))
			r.fetchedAt = now // try again after the refresh time, not every tick
		}
	}
	var items []string
	for _, e := range r.upcoming {
		if e.AllDay || !e.Start.After(now) || e.Start.Sub(now) > r.lead {
			continue
		}
		k := eventKey(e)
		if _, done := r.told[k]; done {
			continue
		}
		r.told[k] = e.Start
		name := clean(e.Title, 60)
		if name == "" {
			name = "An event with no title"
		}
		items = append(items, name+" "+inText(e.Start.Sub(now)))
	}
	for k, start := range r.told {
		if now.Sub(start) > time.Hour {
			delete(r.told, k)
		}
	}
	if len(items) == 0 {
		return
	}
	text := strings.Join(items, ", and ") + "."
	r.say(capital(text))
}
