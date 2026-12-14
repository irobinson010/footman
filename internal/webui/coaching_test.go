package webui

import (
	"context"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/coaching"
	"github.com/irobinson010/footman/internal/store"
)

type coachingView struct {
	Enabled       bool             `json:"enabled"`
	RetentionDays int              `json:"retention_days"`
	Days          int              `json:"days"`
	Summary       coaching.Summary `json:"summary"`
}

func TestCoachingOnTheSettingsPage(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "footman.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	on := true
	coach := &coaching.Coach{Store: st, Settings: func() coaching.Settings { return coaching.Settings{Enabled: on} }}
	for range 2 {
		if err := coach.Record(ctx, coaching.Stats{Words: 120, Speaking: time.Minute, Fillers: 3, FillerCounts: map[string]int{"um": 3}, Sentences: 8}, false); err != nil {
			t.Fatal(err)
		}
	}
	r := newRig(t, func(o *rigOpts) { o.coach = coach })
	b := r.browser()
	b.login()

	var v coachingView
	b.get("/api/coaching", &v)
	if v.Enabled || v.RetentionDays != 90 || v.Days != 7 {
		t.Errorf("settings shown: %+v", v)
	}
	s := v.Summary
	if s.Dictations != 2 || s.Words != 240 || s.WPM != 120 || s.Fillers != 6 || s.TopFiller != "um" || s.FillersPer100 != 2.5 || s.Tip == "" ||
		!strings.HasPrefix(s.Spoken, "This week you dictated 240 words") {
		t.Errorf("summary = %+v", s)
	}

	// Switched on and kept longer through the settings, as any setting.
	for key, val := range map[string]any{"coaching.enabled": true, "coaching.retention_days": 30} {
		if st, body := b.post("/api/settings", map[string]any{"key": key, "value": val}); st != http.StatusOK {
			t.Fatalf("set %s: %d %s", key, st, body)
		}
	}
	b.get("/api/coaching", &v)
	if !v.Enabled || v.RetentionDays != 30 {
		t.Errorf("after the change: %+v", v)
	}

	// Delete deletes everything, once.
	if st, body := b.post("/api/coaching/forget", nil); st != http.StatusOK || !strings.Contains(body, `"deleted":2`) {
		t.Fatalf("forget: %d %s", st, body)
	}
	if st, body := b.post("/api/coaching/forget", nil); st != http.StatusOK || !strings.Contains(body, `"deleted":0`) {
		t.Errorf("forget again: %d %s", st, body)
	}
	b.get("/api/coaching", &v)
	if v.Summary.Dictations != 0 || v.Summary.Words != 0 {
		t.Errorf("after forget: %+v", v.Summary)
	}
	if st, _ := b.post("/api/coaching/forget", map[string]any{"all": true}); st != http.StatusBadRequest {
		t.Errorf("unknown field: %d", st)
	}
}

func TestCoachingUnavailable(t *testing.T) {
	r := newRig(t)
	b := r.browser()
	b.login()
	if st, _ := b.do(http.MethodGet, "/api/coaching", nil, nil); st != http.StatusServiceUnavailable {
		t.Errorf("summary without coaching: %d", st)
	}
	if st, _ := b.post("/api/coaching/forget", nil); st != http.StatusServiceUnavailable {
		t.Errorf("forget without coaching: %d", st)
	}
}
