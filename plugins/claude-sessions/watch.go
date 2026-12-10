package main

import (
	"context"
	"os"
	"strings"
	"sync"
	"time"
)

// The watcher looks at the sessions folder every few seconds (a directory
// listing, a few small JSON files and a signal-0 check per process) and
// tells the owner, through footman/notify, when a session starts waiting
// for them or finishes a long turn. The core decides whether to speak it
// (quiet mode, quiet hours, a muted microphone and Do Not Disturb are its
// rules) or only show it.

// alertConfig says what to announce.
type alertConfig struct {
	Waiting  bool
	Finished bool
	// MinRun: a turn shorter than this finishing is not announced.
	MinRun time.Duration
	// Settle: a session must stay idle this long before its turn counts
	// as finished, so busy, idle, busy a second later is one turn.
	Settle time.Duration
	// WaitSettle: a session must stay waiting this long before it is
	// announced, so a question answered at once is not.
	WaitSettle time.Duration
	// Cooldown: the least time between two alerts about one session.
	Cooldown time.Duration
}

func defaultAlerts() alertConfig {
	return alertConfig{
		Waiting: true, Finished: true, MinRun: time.Minute,
		Settle: 10 * time.Second, WaitSettle: 4 * time.Second, Cooldown: time.Minute,
	}
}

// parseAlerts reads the alerts setting: "on" (waiting and finished), "waiting",
// "finished" or "off".
func parseAlerts(v string) (alertConfig, bool) {
	c := defaultAlerts()
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "", "on", "all", "true", "yes":
	case "waiting":
		c.Finished = false
	case "finished":
		c.Waiting = false
	case "off", "none", "false", "no":
		c.Waiting, c.Finished = false, false
	default:
		return c, false
	}
	return c, true
}

// track is what the watcher remembers about one session.
type track struct {
	state     State
	label     string
	missed    int       // looks in a row the session was not seen
	runStart  time.Time // when the current turn began
	running   bool      // a turn is under way (working or waiting)
	idleAt    time.Time // when it went idle; zero while running
	idleCheck bool      // an idle that may be the end of a turn
	waitAt    time.Time // when it started waiting; zero otherwise
	waitSaid  bool      // this wait was announced
	lastAlert time.Time

	// The transcript's size and time when it was last read, and what it
	// said, so an unchanged transcript is not read again.
	tsize  int64
	tmod   time.Time
	asking bool
}

// alert is one thing to tell the owner.
type alert struct {
	Label   string
	Waiting bool
	Run     time.Duration // for a finished turn
}

func (a alert) phrase() string {
	if a.Waiting {
		return a.Label + " is waiting for you"
	}
	return a.Label + " finished, after " + spokenDuration(a.Run)
}

// alertText puts the alerts of one look into one line.
func alertText(as []alert) string {
	if len(as) == 0 {
		return ""
	}
	if len(as) == 1 {
		return "Claude session " + as[0].phrase() + "."
	}
	parts := make([]string, len(as))
	for i, a := range as {
		parts[i] = a.phrase()
	}
	return "Claude sessions: " + strings.Join(parts, "; ") + "."
}

// watcher turns successive looks at the sessions into alerts.
type watcher struct {
	st  *store
	cfg alertConfig

	mu     sync.Mutex
	tracks map[string]*track
	primed bool // the first look only records what is there
}

func newWatcher(st *store, cfg alertConfig) *watcher {
	return &watcher{st: st, cfg: cfg, tracks: map[string]*track{}}
}

// asking reports whether a working session's transcript ends in a question
// to the owner. The transcript is read again only when it changed.
func (w *watcher) asking(s *Session, tr *track) bool {
	p := w.st.transcriptPath(s)
	if p == "" {
		return false
	}
	fi, err := os.Stat(p)
	if err != nil {
		return false
	}
	if fi.Size() == tr.tsize && fi.ModTime().Equal(tr.tmod) {
		return tr.asking
	}
	t, err := readTail(p, tailWant{last: true, limit: firstTail})
	if err != nil {
		return false
	}
	tr.tsize, tr.tmod, tr.asking = fi.Size(), fi.ModTime(), t.Asking
	return t.Asking
}

// missedLooks is how many looks in a row a session must be missing before
// its track is dropped.
const missedLooks = 3

// look takes one look at the sessions and returns what to announce.
func (w *watcher) look(now time.Time) []alert {
	all, err := w.st.sessions()
	if err != nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	present := map[string]bool{}
	var out []alert
	for _, s := range all {
		present[s.ID] = true
		tr := w.tracks[s.ID]
		if tr != nil {
			tr.missed = 0
		}
		if tr == nil {
			tr = &track{state: StateUnknown}
			w.tracks[s.ID] = tr
		}
		state := s.State
		if state == StateWorking && w.cfg.Waiting && w.asking(s, tr) {
			state = StateWaiting
		}
		tr.label = s.label()
		a, ok := w.step(tr, state, s.StatusSince, now)
		switch {
		case !w.primed && state == StateWaiting:
			tr.waitSaid = true // it was waiting before Footman looked
		case ok && w.primed:
			// Named as the tools name it; the transcript is read for the
			// title only when there is something to say.
			if s.Name == "" {
				w.st.enrich(s)
				a.Label = s.label()
			}
			out = append(out, a)
		}
	}
	for id := range w.tracks {
		if !present[id] {
			// A session file being rewritten can fail to parse for one
			// look; forget the session (and its alert history) only after
			// several looks without it, so it is not announced again.
			tr := w.tracks[id]
			tr.missed++
			if tr.missed >= missedLooks {
				delete(w.tracks, id) // the session ended: nothing to say
			}
		}
	}
	w.primed = true
	return out
}

// step moves one session's track to its new state and says whether that
// makes an alert. since is when the status last changed, when known.
func (w *watcher) step(tr *track, state State, since, now time.Time) (alert, bool) {
	c := w.cfg
	if since.IsZero() || since.After(now) {
		since = now
	}
	if tr.state == StateWaiting && state == StateWorking {
		// The owner answered: the time spent waiting on them is not work,
		// so "finished after" counts from here.
		tr.runStart = since
	}
	tr.state = state
	switch state {
	case StateWorking, StateWaiting:
		if !tr.running {
			if tr.idleCheck {
				// Idle for a moment, then busy again: the same turn.
				tr.idleCheck = false
			} else {
				tr.runStart = since
			}
			tr.running = true
		}
		tr.idleAt = time.Time{}
	case StateIdle:
		if tr.running {
			tr.running = false
			tr.idleAt = since
			tr.idleCheck = true
		}
	case StateShell, StateUnknown:
		// Neither the end of a turn nor work: wait for a state we know.
	}

	// Waiting for the owner.
	if state == StateWaiting {
		if tr.waitAt.IsZero() {
			tr.waitAt = now
		}
		if c.Waiting && !tr.waitSaid && now.Sub(tr.waitAt) >= c.WaitSettle && now.Sub(tr.lastAlert) >= c.Cooldown {
			tr.waitSaid = true
			tr.lastAlert = now
			return alert{Label: tr.label, Waiting: true}, true
		}
		if tr.waitSaid || !c.Waiting {
			return alert{}, false
		}
	} else {
		tr.waitAt, tr.waitSaid = time.Time{}, false
	}

	// A finished turn: idle for the settle time after a turn long enough.
	// A turn's end that falls in the cooldown is told when it is over, if
	// the session is still idle then.
	if state == StateIdle && tr.idleCheck && now.Sub(tr.idleAt) >= c.Settle && now.Sub(tr.lastAlert) >= c.Cooldown {
		tr.idleCheck = false
		run := tr.idleAt.Sub(tr.runStart)
		if c.Finished && !tr.runStart.IsZero() && run >= c.MinRun {
			tr.lastAlert = now
			return alert{Label: tr.label, Run: run}, true
		}
	}
	return alert{}, false
}

// watch looks every interval until ctx ends, and hands each look's alerts
// to send as one line.
func (w *watcher) watch(ctx context.Context, every time.Duration, now func() time.Time, send func(string)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		if text := alertText(w.look(now())); text != "" {
			send(text)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
