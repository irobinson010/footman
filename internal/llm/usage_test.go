package llm_test

import (
	"context"
	"errors"
	"io"
	"testing"

	"github.com/irobinson010/footman/internal/llm"
	"github.com/irobinson010/footman/internal/llm/fake"
	"github.com/irobinson010/footman/internal/registry"
)

func TestMeteredPassesWarmOn(t *testing.T) {
	p, err := fake.New(registry.Map{})
	if err != nil {
		t.Fatal(err)
	}
	m := llm.Metered(p, llm.NewTracker(nil), "m")
	w, ok := m.(interface{ Warm(context.Context) })
	if !ok {
		t.Fatal("a metered provider cannot be warmed")
	}
	w.Warm(context.Background())
	if p.Warms() != 1 {
		t.Errorf("warms = %d, want 1", p.Warms())
	}
}

// scripted is a provider whose stream returns events and then err.
type scripted struct {
	events []llm.Event
	err    error
}

func (p *scripted) Chat(context.Context, llm.Request) (llm.Stream, error) {
	return &scriptedStream{events: p.events, err: p.err}, nil
}

func (p *scripted) Capabilities() llm.Caps { return llm.Caps{} }

type scriptedStream struct {
	events []llm.Event
	err    error
}

func (s *scriptedStream) Recv() (llm.Event, error) {
	if len(s.events) > 0 {
		e := s.events[0]
		s.events = s.events[1:]
		return e, nil
	}
	return llm.Event{}, s.err
}

func (s *scriptedStream) Close() error { return nil }

func TestMeteredRecordsPartialUsageOnError(t *testing.T) {
	stop := errors.New("stopped early (SAFETY)")
	used := llm.Usage{InputTokens: 12, OutputTokens: 3}
	p := &scripted{
		events: []llm.Event{{Kind: llm.TextDelta, Text: "I"}},
		err:    &llm.UsageError{Err: stop, Usage: used},
	}
	var calls int
	tr := llm.NewTracker(func(string, llm.Usage) { calls++ })
	s, err := llm.Metered(p, tr, "m").Chat(context.Background(), llm.Request{})
	if err != nil {
		t.Fatal(err)
	}
	r, err := llm.Collect(s)
	if !errors.Is(err, stop) {
		t.Fatalf("err = %v, want the provider's error", err)
	}
	if r.Usage != used {
		t.Errorf("reply usage = %+v, want %+v", r.Usage, used)
	}
	if got := tr.Total("m"); got != used {
		t.Errorf("recorded %+v, want %+v", got, used)
	}
	// A caller that keeps calling Recv must not count the tokens twice.
	if _, err := s.Recv(); err == nil {
		t.Fatal("Recv after the error succeeded")
	}
	if calls != 1 {
		t.Errorf("hook calls = %d, want 1", calls)
	}
}

func TestMeteredRecordsNothingForAPlainError(t *testing.T) {
	p := &scripted{err: io.ErrUnexpectedEOF}
	tr := llm.NewTracker(nil)
	s, err := llm.Metered(p, tr, "m").Chat(context.Background(), llm.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := llm.Collect(s); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("err = %v", err)
	}
	if got := tr.Total("m"); got != (llm.Usage{}) {
		t.Errorf("recorded %+v for a call that reported no usage", got)
	}
}
