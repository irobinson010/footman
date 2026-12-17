package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Cost caps (design section 18, ai.budget.<provider>.*). A Budget adds up
// what a cloud provider's calls cost in the current calendar month, warns
// once when the spend nears the limit and refuses further calls at the limit.
// Costs are estimates from the price table below, not the provider's bill;
// a model the table does not know is priced as the dearest one, so the limit
// is reached early rather than late. Calls already running when the limit is
// reached finish, so the month can end a little over it.

// price is US dollars per million tokens, and per web search.
type price struct {
	prefix                 string
	in, out, cacheRead, ws float64
}

// prices are list prices, matched by the longest model-name prefix.
var prices = []price{
	{"claude-haiku", 1, 5, 0.1, 0.01},
	{"claude-sonnet", 3, 15, 0.3, 0.01},
	{"claude-opus", 5, 25, 0.5, 0.01},
	{"claude-fable", 5, 25, 0.5, 0.01},
	{"gemini-2.5-flash-lite", 0.1, 0.4, 0.01, 0.035},
	{"gemini-2.5-flash", 0.3, 2.5, 0.03, 0.035},
	{"gemini-2.5-pro", 1.25, 10, 0.125, 0.035},
	{"gemini-3-flash", 0.5, 3, 0.05, 0.014},
	{"gemini-3", 2, 12, 0.2, 0.014}, // Pro, and a Gemini 3 model not named here: the dearer
	{"gpt-4o-mini", 0.15, 0.6, 0.075, 0.01},
	{"gpt-4o", 2.5, 10, 1.25, 0.01},
	{"gpt-5-nano", 0.05, 0.4, 0.005, 0.01},
	{"gpt-5-mini", 0.25, 2, 0.025, 0.01},
	{"gpt-5", 1.25, 10, 0.125, 0.01},
}

// dearest prices a model the table does not know.
var dearest = price{"", 15, 75, 1.5, 0.035}

// Cost estimates the US dollars one call with usage u cost on model.
func Cost(model string, u Usage) float64 {
	p := dearest
	best := -1
	m := strings.ToLower(model)
	// A gateway names a model "vendor/model" (OpenRouter).
	if i := strings.LastIndex(m, "/"); i >= 0 {
		m = m[i+1:]
	}
	for _, c := range prices {
		if strings.HasPrefix(m, c.prefix) && len(c.prefix) > best {
			p, best = c, len(c.prefix)
		}
	}
	return (float64(u.InputTokens)*p.in+float64(u.OutputTokens)*p.out+
		float64(u.CacheReadTokens)*p.cacheRead)/1e6 + float64(u.WebSearches)*p.ws
}

// Ledger keeps each provider's spend for the current month in a small JSON
// file, so a restart does not reset it. It is safe for concurrent use.
type Ledger struct {
	path string
	now  func() time.Time

	mu sync.Mutex
	d  ledgerData
}

type ledgerData struct {
	Month string             `json:"month"`
	Spent map[string]float64 `json:"spent_usd"`
	// Warned is, per provider, the limit the warning was last given for, so
	// raising the limit makes the next warning possible.
	Warned map[string]float64 `json:"warned_at_limit,omitempty"`
}

// OpenLedger reads the ledger at path (an empty or missing file is a new
// ledger). now is the clock; nil means time.Now.
func OpenLedger(path string, now func() time.Time) (*Ledger, error) {
	if now == nil {
		now = time.Now
	}
	l := &Ledger{path: path, now: now}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	case len(strings.TrimSpace(string(b))) == 0:
	default:
		if err := json.Unmarshal(b, &l.d); err != nil {
			// A damaged ledger would otherwise lift every limit for
			// the month, so refuse to start with it.
			return nil, fmt.Errorf("spend ledger %s: %w", path, err)
		}
	}
	return l, nil
}

// roll starts a new month's books when the month has changed. l.mu is held.
func (l *Ledger) roll() {
	m := l.now().Format("2006-01")
	if l.d.Month != m || l.d.Spent == nil {
		l.d = ledgerData{Month: m, Spent: map[string]float64{}, Warned: map[string]float64{}}
	}
	if l.d.Warned == nil {
		l.d.Warned = map[string]float64{}
	}
}

// Spent is what provider has cost so far this month.
func (l *Ledger) Spent(provider string) float64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roll()
	return l.d.Spent[provider]
}

// record adds usd to provider's spend and says whether the warning is due
// now: the limit is set, the total has reached warnAt of it, and the warning
// has not been given this month for this limit. It marks the warning given,
// so of several calls finishing together only one is told to warn.
func (l *Ledger) record(provider string, usd, limit, warnAt float64) (total float64, warn bool, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roll()
	l.d.Spent[provider] += usd
	total = l.d.Spent[provider]
	if limit > 0 && total >= limit*warnAt && l.d.Warned[provider] != limit {
		l.d.Warned[provider] = limit
		warn = true
	}
	return total, warn, l.saveLocked()
}

func (l *Ledger) saveLocked() error {
	b, err := json.Marshal(l.d)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o700); err != nil {
		return err
	}
	tmp := l.path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, l.path)
}

// BudgetError is the error of a call refused because the month's limit is
// reached. Its message is plain words, fit to be spoken or shown.
type BudgetError struct {
	Provider string
	Limit    float64
}

func (e *BudgetError) Error() string {
	return fmt.Sprintf("I've reached this month's $%.2f limit for %s, so I'm not using it until next month. You can raise the limit in the settings page.", e.Limit, DisplayName(e.Provider))
}

// DisplayName is a provider's name for people ("claude" is "Claude").
func DisplayName(provider string) string {
	if provider == "" {
		return provider
	}
	return strings.ToUpper(provider[:1]) + provider[1:]
}

// Budget enforces one provider's monthly limit.
type Budget struct {
	// Provider is the provider's name, the <name> of ai.budget.<name>.*.
	Provider string
	// Limits returns the current monthly limit in US dollars (0 or less
	// means no limit) and the fraction of it at which to warn (0 means the
	// default, 0.8). It is read for every call, so changes apply at once.
	Limits func() (monthlyUSD, warnAt float64)
	// Ledger keeps the spend.
	Ledger *Ledger
	// Warn is told, once a month, when the spend reaches the warning
	// fraction. It may be nil. Errors saving the ledger go to Logf.
	Warn func(text string)
	// Logf may be nil.
	Logf func(format string, args ...any)
}

// DefaultWarnAt is the fraction of a limit at which the warning is given
// when ai.budget.<name>.warn_at is not set.
const DefaultWarnAt = 0.8

// Hook is the UsageFunc to give NewTracker: it adds each finished call's
// cost to the ledger and gives the warning.
func (b *Budget) Hook() UsageFunc {
	return func(model string, u Usage) {
		limit, warnAt := b.Limits()
		if warnAt <= 0 {
			warnAt = DefaultWarnAt
		}
		total, warn, err := b.Ledger.record(b.Provider, Cost(model, u), limit, warnAt)
		if err != nil && b.Logf != nil {
			b.Logf("budget: saving the spend ledger: %v", err)
		}
		if warn && b.Warn != nil {
			b.Warn(fmt.Sprintf("%s has used $%.2f of this month's $%.2f limit. At the limit I'll stop using it until next month.", DisplayName(b.Provider), total, limit))
		}
	}
}

// Guard wraps p so a call is refused with a *BudgetError once the month's
// spend has reached the limit. Wrap the metered provider, so what a refused
// call would have cost is never counted.
func (b *Budget) Guard(p Provider) Provider { return &guarded{Provider: p, b: b} }

type guarded struct {
	Provider
	b *Budget
}

// check is the *BudgetError for a call now, or nil.
func (g *guarded) check() error {
	limit, _ := g.b.Limits()
	if limit > 0 && g.b.Ledger.Spent(g.b.Provider) >= limit {
		return &BudgetError{Provider: g.b.Provider, Limit: limit}
	}
	return nil
}

func (g *guarded) Chat(ctx context.Context, req Request) (Stream, error) {
	if err := g.check(); err != nil {
		return nil, err
	}
	return g.Provider.Chat(ctx, req)
}

// Warm passes on to the wrapped provider unless the limit is reached.
func (g *guarded) Warm(ctx context.Context) {
	if g.check() != nil {
		return
	}
	if w, ok := g.Provider.(interface{ Warm(context.Context) }); ok {
		w.Warm(ctx)
	}
}
