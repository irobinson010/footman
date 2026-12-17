package llm

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type okProvider struct{ calls int }

func (p *okProvider) Chat(context.Context, Request) (Stream, error) { p.calls++; return nil, nil }

func TestCostPricesByModelAndDefaultsToDearest(t *testing.T) {
	u := Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000}
	if got := Cost("claude-sonnet-5-5", u); got != 18 {
		t.Errorf("sonnet: %v", got)
	}
	if got := Cost("some-new-model", u); got != 90 {
		t.Errorf("unknown model should cost as the dearest: %v", got)
	}
	if got := Cost("gemini-2.5-flash-lite-x", Usage{InputTokens: 1_000_000}); got != 0.1 {
		t.Errorf("longest prefix should win: %v", got)
	}
	if got := Cost("claude-haiku-5-5", Usage{WebSearches: 3}); got != 0.03 {
		t.Errorf("web searches: %v", got)
	}
}

func newBudget(t *testing.T, now *time.Time, limit float64) (*Budget, *[]string, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "spend.json")
	l, err := OpenLedger(path, func() time.Time { return *now })
	if err != nil {
		t.Fatal(err)
	}
	var warns []string
	return &Budget{Provider: "claude", Ledger: l,
		Limits: func() (float64, float64) { return limit, 0 },
		Warn:   func(s string) { warns = append(warns, s) }}, &warns, path
}

func TestBudgetWarnsOnceThenStops(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	b, warns, path := newBudget(t, &now, 10)
	inner := &okProvider{}
	p := b.Guard(inner)
	hook := b.Hook()

	// $7.50 of a $10 limit: under the 80% warning.
	hook("claude-sonnet-5-5", Usage{InputTokens: 2_500_000})
	if len(*warns) != 0 {
		t.Fatalf("early warning: %v", *warns)
	}
	// $9.00: warns once, still allowed.
	hook("claude-sonnet-5-5", Usage{InputTokens: 500_000})
	hook("claude-sonnet-5-5", Usage{})
	if len(*warns) != 1 || !strings.Contains((*warns)[0], "$9.00") {
		t.Fatalf("warnings: %v", *warns)
	}
	if _, err := p.Chat(context.Background(), Request{}); err != nil || inner.calls != 1 {
		t.Fatalf("call under the limit: %v, %d", err, inner.calls)
	}
	// Reaching the limit stops calls before they reach the provider.
	hook("claude-sonnet-5-5", Usage{InputTokens: 400_000})
	_, err := p.Chat(context.Background(), Request{})
	var be *BudgetError
	if !errors.As(err, &be) || inner.calls != 1 {
		t.Fatalf("at the limit: %v, calls %d", err, inner.calls)
	}
	if !strings.Contains(err.Error(), "$10.00") || !strings.Contains(err.Error(), "Claude") {
		t.Errorf("message: %q", err)
	}

	// The spend survives a restart, and a new month starts afresh.
	l2, err := OpenLedger(path, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if got := l2.Spent("claude"); got < 10 {
		t.Errorf("restarted spend = %v", got)
	}
	now = now.AddDate(0, 1, 0)
	if got := l2.Spent("claude"); got != 0 {
		t.Errorf("next month spend = %v", got)
	}
}

func TestBudgetNoLimitNeverStops(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	b, warns, _ := newBudget(t, &now, 0)
	b.Hook()("claude-opus-5-5", Usage{OutputTokens: 100_000_000})
	if _, err := b.Guard(&okProvider{}).Chat(context.Background(), Request{}); err != nil || len(*warns) != 0 {
		t.Fatalf("err %v warns %v", err, *warns)
	}
}

func TestDamagedLedgerIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spend.json")
	if err := writeFile(path, "{not json"); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenLedger(path, nil); err == nil {
		t.Fatal("a damaged ledger must not silently lift the limit")
	}
}

func writeFile(path, s string) error { return os.WriteFile(path, []byte(s), 0o600) }

func (*okProvider) Capabilities() Caps { return Caps{} }

// The models Footman picks by default must be priced, not charged as the
// dearest model, or the limit would be reached many times too early.
func TestCostKnowsTheDefaultModels(t *testing.T) {
	u := Usage{InputTokens: 1_000_000, OutputTokens: 1_000_000}
	for model, want := range map[string]float64{
		"gemini-3-flash-preview":     3.5,
		"gemini-3-pro-preview":       14,
		"gpt-5-mini":                 2.25,
		"gpt-5":                      11.25,
		"anthropic/claude-sonnet-5":  18, // OpenRouter's vendor/model
		"vendor/some-unknown-model":  90,
		"claude-haiku-5-5-20260101":  6,
		"GEMINI-2.5-FLASH-LITE-test": 0.5,
	} {
		if got := Cost(model, u); got != want {
			t.Errorf("%s: %v, want %v", model, got, want)
		}
	}
}

// Raising the limit after the warning allows a warning for the new limit.
func TestBudgetWarnsAgainForARaisedLimit(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	b, warns, _ := newBudget(t, &now, 10)
	limit := 10.0
	b.Limits = func() (float64, float64) { return limit, 0 }
	hook := b.Hook()
	hook("claude-sonnet-5-5", Usage{InputTokens: 3_000_000}) // $9
	hook("claude-sonnet-5-5", Usage{})
	limit = 20
	hook("claude-sonnet-5-5", Usage{InputTokens: 2_300_000}) // $15.90, under 80% of 20 is $16
	if len(*warns) != 1 {
		t.Fatalf("warnings = %v", *warns)
	}
	hook("claude-sonnet-5-5", Usage{InputTokens: 100_000}) // $16.20
	if len(*warns) != 2 || !strings.Contains((*warns)[1], "$20.00") {
		t.Fatalf("warnings = %v", *warns)
	}
}

// Calls that finish together give the warning once.
func TestBudgetWarnsOnceUnderConcurrency(t *testing.T) {
	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	b, _, _ := newBudget(t, &now, 10)
	var mu sync.Mutex
	n := 0
	b.Warn = func(string) { mu.Lock(); n++; mu.Unlock() }
	hook := b.Hook()
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() { defer wg.Done(); hook("claude-sonnet-5-5", Usage{InputTokens: 300_000}) }() // $0.90 each
	}
	wg.Wait()
	if n != 1 {
		t.Fatalf("warned %d times", n)
	}
	if got := b.Ledger.Spent("claude"); got < 17.9 || got > 18.1 {
		t.Fatalf("spent = %v", got)
	}
}

// A ledger file that is empty (a crash before the first write finished) is
// a new ledger, not a reason to refuse to start.
func TestEmptyLedgerIsNew(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spend.json")
	if err := writeFile(path, "\n"); err != nil {
		t.Fatal(err)
	}
	l, err := OpenLedger(path, nil)
	if err != nil || l.Spent("claude") != 0 {
		t.Fatalf("err = %v", err)
	}
}
