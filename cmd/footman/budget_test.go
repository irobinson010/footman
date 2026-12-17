package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/llm"
	pfake "github.com/irobinson010/footman/internal/platform/fake"
	"github.com/irobinson010/footman/internal/registry"
)

// A cloud provider stops at its limit, read from the config as it is now;
// one on this computer or the local network is never budgeted.
func TestBudgetWiring(t *testing.T) {
	cfg, err := config.Parse([]byte("[ai.providers.openai]\nurl = \"https://api.example.com/v1\"\n[ai.providers.ollama]\nurl = \"http://127.0.0.1:11434\"\n[ai.budget.claude]\nmonthly_usd = 1.0\n"))
	if err != nil {
		t.Fatal(err)
	}
	plat, err := pfake.New(registry.Map(nil))
	if err != nil {
		t.Fatal(err)
	}
	live := cfg
	b, err := newBudgetWiring(cfg, daemonOptions{dataDir: t.TempDir(), liveConfig: func() *config.Config { return live }}, plat, t.Logf)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"claude": true, "gemini": true, "openai": true, "ollama": false, "nope": false} {
		if got := b.hook(name) != nil; got != want {
			t.Errorf("%s budgeted = %v, want %v", name, got, want)
		}
	}
	inner := &countingProvider{}
	p := b.guard(inner, "claude")
	b.hook("claude")("claude-sonnet-5-5", llm.Usage{OutputTokens: 100_000}) // $1.50
	_, err = p.Chat(context.Background(), llm.Request{})
	var be *llm.BudgetError
	if !errors.As(err, &be) || inner.chats != 0 {
		t.Fatalf("err = %v, chats = %d", err, inner.chats)
	}
	// Raising the limit on the settings page applies to the next call.
	live, err = config.Parse([]byte("[ai.budget.claude]\nmonthly_usd = 5.0\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Chat(context.Background(), llm.Request{}); err != nil || inner.chats != 1 {
		t.Fatalf("after raising the limit: %v, chats = %d", err, inner.chats)
	}
	if q := b.guard(inner, "ollama"); q != llm.Provider(inner) {
		t.Error("a local provider must not be wrapped")
	}
}

// A damaged spend ledger stops a daemon that uses a paid provider, but not
// one that only uses a model on this computer.
func TestBudgetLedgerOnlyOpenedForPaidProviders(t *testing.T) {
	plat, err := pfake.New(registry.Map(nil))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ai-spend.json"), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	for provider, wantErr := range map[string]bool{"claude": true, "gemini": true, "ollama": false} {
		cfg, err := config.Parse([]byte("[ai]\nprovider = \"" + provider + "\"\n"))
		if err != nil {
			t.Fatal(err)
		}
		b, err := newBudgetWiring(cfg, daemonOptions{dataDir: dir}, plat, t.Logf)
		if (err != nil) != wantErr {
			t.Errorf("%s: err = %v, want error %v", provider, err, wantErr)
		}
		if err == nil && (b.hook(provider) != nil || b.guard(&countingProvider{}, provider) == nil) {
			t.Errorf("%s: a local provider must not be budgeted", provider)
		}
	}
}
