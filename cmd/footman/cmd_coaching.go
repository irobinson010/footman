package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/irobinson010/footman/internal/api"
	"github.com/irobinson010/footman/internal/store"
)

func init() {
	register(command{name: "coaching", summary: "your dictation stats this week, or delete them (`footman coaching summary|forget`)", run: cmdCoaching})
}

// coachingUsage is the usage line of footman coaching.
const coachingUsage = "summary | forget"

// cmdCoaching is `footman coaching` (ADR-0086): the weekly summary through
// the daemon, and forget, which deletes every coaching number through the
// daemon or, when it is not running, straight from footman.db.
func cmdCoaching(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs, socket := clientFlags("coaching", coachingUsage, stderr)
	data := fs.String("data", defaultPaths().Data, "data directory (footman.db), used by forget when the daemon is not running")
	days := fs.Int("days", api.DefaultCoachingDays, "days the summary covers, ending now")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	sub := strings.Join(fs.Args(), " ")
	switch sub {
	case "":
		sub = "summary"
	case "summary", "forget":
	default:
		fs.Usage()
		return 2
	}
	if sub == "forget" {
		n, err := coachingForget(ctx, *socket, *data)
		if err != nil {
			return fail(stderr, err)
		}
		if n == 0 {
			_, _ = fmt.Fprintln(stdout, "There were no coaching stats to delete.")
		} else {
			_, _ = fmt.Fprintf(stdout, "Deleted the coaching stats of %s.\n", plural(int(n), "dictation"))
		}
		return 0
	}
	c := dial(ctx, *socket, stderr)
	if c == nil {
		return 1
	}
	defer func() { _ = c.Close() }()
	var res api.CoachingResult
	if err := c.Call(ctx, "coaching.summary", api.CoachingParams{Days: *days}, &res); err != nil {
		return fail(stderr, err)
	}
	_, _ = fmt.Fprint(stdout, coachingText(res))
	return 0
}

// coachingForget deletes the coaching numbers through the daemon, or from
// <data>/footman.db when no daemon answers.
func coachingForget(ctx context.Context, socket, data string) (int64, error) {
	dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	c, err := api.Dial(dctx, socket)
	cancel()
	if err == nil {
		defer func() { _ = c.Close() }()
		var res api.CoachingForgetResult
		if err := c.Call(ctx, "coaching.forget", nil, &res); err != nil {
			return 0, err
		}
		return res.Deleted, nil
	}
	path := filepath.Join(data, "footman.db")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	st, err := store.Open(ctx, path)
	if err != nil {
		return 0, err
	}
	n, err := st.ForgetCoaching(ctx)
	return n, errors.Join(err, st.Close())
}

// coachingText is the summary as footman coaching prints it.
func coachingText(r api.CoachingResult) string {
	var b strings.Builder
	state := "off"
	if r.Enabled {
		state = "on"
	}
	fmt.Fprintf(&b, "Speech coaching is %s; stats are kept %d days.\n", state, r.RetentionDays)
	if !r.Enabled {
		b.WriteString("Nothing new is measured; what was measured is kept until it ages out or `footman coaching forget` deletes it.\n")
	}
	s := r.Summary
	if s.Dictations == 0 && s.Exercises == 0 {
		fmt.Fprintf(&b, "No dictation measured in the last %s.\n", plural(r.Days, "day"))
		if !r.Enabled {
			b.WriteString("Turn it on in the settings page (`footman ui`), by voice (\"turn on speech coaching\") or with coaching.enabled = true in config.toml.\n")
		}
		return b.String()
	}
	fmt.Fprintf(&b, "Last %s:\n", plural(r.Days, "day"))
	fmt.Fprintf(&b, "  Dictations      %d (and %s)\n", s.Dictations, plural(s.Exercises, "exercise"))
	fmt.Fprintf(&b, "  Words           %d in %s of speech\n", s.Words, time.Duration(s.SpeakingSeconds*float64(time.Second)).Round(time.Second).String())
	fmt.Fprintf(&b, "  Pace            %d words a minute\n", int(math.Round(s.WPM)))
	fmt.Fprintf(&b, "  Fillers         %d (%.1f per 100 words)", s.Fillers, s.FillersPer100)
	if s.TopFiller != "" {
		fmt.Fprintf(&b, ", mostly %q", s.TopFiller)
	}
	b.WriteString("\n")
	fmt.Fprintf(&b, "  Corrections     %d\n", s.Corrections)
	if s.Timed > 0 {
		fmt.Fprintf(&b, "  Long pauses     %d (in %s that could be timed)\n", s.LongPauses, plural(s.Timed, "dictation"))
	}
	fmt.Fprintf(&b, "  Sentence length %.1f words on average\n", s.SentenceWords)
	fmt.Fprintf(&b, "Tip: %s\n", s.Tip)
	return b.String()
}
