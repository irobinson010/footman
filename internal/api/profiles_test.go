package api

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/irobinson010/footman/internal/core"
)

func TestProfilesListRefusesParams(t *testing.T) {
	f := newFixture(t)
	if err := f.call("profiles.list", map[string]any{"bogus": 1}, nil); code(err) != CodeInvalidParams {
		t.Errorf("profiles.list with an unknown param = %v, want invalid params", err)
	}
	var res ProfilesResult
	f.mustCall("profiles.list", nil, &res)
}

func TestProfilesDeleteMissingIsNotFound(t *testing.T) {
	f := newFixture(t)
	err := f.call("profiles.delete", ProfileParams{Name: "nope"}, nil)
	if code(err) != CodeNotFound {
		t.Errorf("deleting a missing profile = %v, want not found", err)
	}
}

func TestAckAndSpeechEventShapes(t *testing.T) {
	ack, err := json.Marshal(eventData(core.Acknowledgement{Turn: 3, Latency: 120 * time.Millisecond, Lead: 15 * time.Millisecond, Clip: 800 * time.Millisecond}))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(ack), `{"turn":3,"latency_ms":120,"lead_ms":15,"clip_ms":800}`; got != want {
		t.Errorf("acknowledged = %s, want %s", got, want)
	}
	sp, err := json.Marshal(eventData(core.SpeechStart{Turn: 3, After: 450 * time.Millisecond}))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(sp), `{"turn":3,"after_ms":450}`; got != want {
		t.Errorf("speech = %s, want %s", got, want)
	}
}
