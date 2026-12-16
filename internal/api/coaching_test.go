package api

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/coaching"
)

// fakeCoach records the period asked for and how often it was forgotten.
type fakeCoach struct {
	asked   time.Duration
	forgets int
}

func (f *fakeCoach) Summary(_ context.Context, d time.Duration) (coaching.Summary, error) {
	f.asked = d
	return coaching.Summary{Dictations: 3, Words: 300, Spoken: "This week you dictated 300 words."}, nil
}

func (f *fakeCoach) Forget(context.Context) (int64, error) {
	f.forgets++
	return 3, nil
}

func coachClient(t *testing.T, coach Coach) *Client {
	t.Helper()
	s := NewServer()
	d := Deps{}
	if coach != nil {
		d.Coach = coach
	}
	Register(s, d)
	a, b := net.Pipe()
	s.ServeConn(a)
	c := NewClient(b)
	t.Cleanup(func() {
		_ = c.Close()
		s.Close()
	})
	return c
}

func TestCoachingMethods(t *testing.T) {
	f := &fakeCoach{}
	c := coachClient(t, f)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	day := 24 * time.Hour
	for _, tc := range []struct {
		days int
		want time.Duration
	}{{0, 7 * day}, {30, 30 * day}, {99999, MaxCoachingDays * day}} {
		var res CoachingResult
		if err := c.Call(ctx, "coaching.summary", CoachingParams{Days: tc.days}, &res); err != nil {
			t.Fatal(err)
		}
		if f.asked != tc.want || res.Summary.Words != 300 || res.RetentionDays != coaching.DefaultRetentionDays || res.Enabled {
			t.Errorf("days %d: asked %v, result %+v", tc.days, f.asked, res)
		}
	}
	if err := c.Call(ctx, "coaching.summary", CoachingParams{Days: -1}, nil); code(err) != CodeInvalidParams {
		t.Errorf("negative days: %v", err)
	}
	var fr CoachingForgetResult
	if err := c.Call(ctx, "coaching.forget", nil, &fr); err != nil || fr.Deleted != 3 || f.forgets != 1 {
		t.Errorf("forget: %+v %v (%d)", fr, err, f.forgets)
	}
	if err := c.Call(ctx, "coaching.forget", map[string]any{"days": 1}, nil); code(err) != CodeInvalidParams {
		t.Errorf("forget with params: %v", err)
	}

	off := coachClient(t, nil)
	for _, m := range []string{"coaching.summary", "coaching.forget"} {
		if err := off.Call(ctx, m, nil, nil); code(err) != CodeUnavailable {
			t.Errorf("%s without coaching: %v", m, err)
		}
	}
}
