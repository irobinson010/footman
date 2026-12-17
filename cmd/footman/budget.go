package main

import (
	"context"
	"path/filepath"
	"time"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/llm"
	"github.com/irobinson010/footman/internal/llm/claude"
	"github.com/irobinson010/footman/internal/llm/gemini"
	"github.com/irobinson010/footman/internal/llm/llmnet"
	"github.com/irobinson010/footman/internal/platform"
)

// budgetWiring applies ai.budget.<provider>.monthly_usd and .warn_at to the
// cloud AI provider: its calls are priced as they finish, a warning is shown
// as a notification near the limit, and at the limit the provider refuses
// calls with a plain-words error that is spoken or shown like any other AI
// failure. Providers on this computer or the local network are never
// budgeted. The limits are read live, so a change on the settings page
// applies to the next call.
type budgetWiring struct {
	ledger *llm.Ledger
	cfg    *config.Config
	live   func() *config.Config
	plat   platform.Platform
	logf   func(string, ...any)
	byName map[string]*llm.Budget
}

func newBudgetWiring(cfg *config.Config, o daemonOptions, plat platform.Platform, logf func(string, ...any)) (*budgetWiring, error) {
	b := &budgetWiring{cfg: cfg, live: o.liveConfig, plat: plat, logf: logf, byName: map[string]*llm.Budget{}}
	// The ledger is only read when the chosen provider is one that costs
	// money, so a damaged file cannot stop a daemon that never uses it.
	if b.budgeted(cfg.String("ai.provider")) {
		l, err := llm.OpenLedger(filepath.Join(o.dataDir, "ai-spend.json"), nil)
		if err != nil {
			return nil, err
		}
		b.ledger = l
	}
	return b, nil
}

// current is the config as it is now.
func (b *budgetWiring) current() *config.Config {
	if b.live != nil {
		return b.live()
	}
	return b.cfg
}

// budgeted says whether calls to the named provider cost money: Claude and
// Gemini always, an HTTP provider unless its address is on this computer or
// the local network.
func (b *budgetWiring) budgeted(name string) bool {
	switch {
	case name == claude.Name || name == gemini.Name:
		return true
	case isHTTPProvider(name):
		return !llmnet.URLIsLocal(httpProviderURL(b.cfg, name))
	}
	return false
}

func (b *budgetWiring) budget(name string) *llm.Budget {
	if bd, ok := b.byName[name]; ok {
		return bd
	}
	bd := &llm.Budget{
		Provider: name, Ledger: b.ledger, Logf: b.logf,
		Limits: func() (float64, float64) {
			c := b.current()
			return c.Float("ai.budget." + name + ".monthly_usd"), c.Float("ai.budget." + name + ".warn_at")
		},
		Warn: func(text string) {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if _, err := b.plat.Notifier().Notify(ctx, platform.Notification{Title: "Footman", Body: text}); err != nil {
				b.logf("budget: %s (no notification: %v)", text, err)
			}
		},
	}
	b.byName[name] = bd
	return bd
}

// hook is the usage hook for the named provider's tracker, or nil when its
// calls are not budgeted.
func (b *budgetWiring) hook(name string) llm.UsageFunc {
	if b.ledger == nil || !b.budgeted(name) {
		return nil
	}
	return b.budget(name).Hook()
}

// guard wraps p, the provider built as name, so it stops at its limit.
func (b *budgetWiring) guard(p llm.Provider, name string) llm.Provider {
	if p == nil || b.ledger == nil || !b.budgeted(name) {
		return p
	}
	return b.budget(name).Guard(p)
}
