package main

import (
	"context"
	"fmt"
	"slices"
	"sort"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/llm"
	"github.com/irobinson010/footman/internal/llm/claude"
	"github.com/irobinson010/footman/internal/llm/gemini"
	"github.com/irobinson010/footman/internal/llm/llmnet"
	"github.com/irobinson010/footman/internal/llm/ollama"
	"github.com/irobinson010/footman/internal/llm/openai"
	"github.com/irobinson010/footman/internal/platform"
)

// The Ollama and OpenAI-compatible providers (ADR-0082). ai.provider names
// one of them ("ollama", "openai", "openrouter", "lmstudio", "llamacpp",
// "vllm"), and its settings are under ai.providers.<name>.

// httpProviderNames are the config names of these providers, sorted.
func httpProviderNames() []string {
	names := []string{ollama.Name}
	for n := range openai.Presets {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// aiProviderNames are the providers the settings page offers.
func aiProviderNames() []string {
	names := append([]string{claude.Name, gemini.Name}, httpProviderNames()...)
	sort.Strings(names)
	return names
}

// isHTTPProvider says whether name is one of these providers.
func isHTTPProvider(name string) bool {
	return slices.Contains(httpProviderNames(), name)
}

// httpProviderURL is the base URL the named provider sends to: the
// configured one, or its default.
func httpProviderURL(cfg *config.Config, name string) string {
	if u := cfg.String("ai.providers." + name + ".url"); u != "" {
		return u
	}
	if name == ollama.Name {
		return ollama.DefaultURL
	}
	return openai.Presets[name].URL
}

// newHTTPProvider builds the named provider from cfg. The API key, when
// one is configured, is resolved from the keychain reference at call time
// and never logged; ai.mode is read from live for every request, so
// switching to offline takes effect at once. Usage is tracked for the cost
// caps.
func newHTTPProvider(name string, cfg *config.Config, live func() *config.Config, plat platform.Platform, logf func(string, ...any), usage llm.UsageFunc) llm.Provider {
	base := "ai.providers." + name + "."
	var key func(context.Context) (string, error)
	if ref, ok := cfg.Secret(base + "api_key"); ok && ref.Name != "" {
		key = func(ctx context.Context) (string, error) { return plat.Secrets().Get(ctx, ref.Name) }
	}
	mode := liveMode(cfg, live)
	if name == ollama.Name {
		model := cfg.String(base + "model")
		p := ollama.New(ollama.Options{URL: cfg.String(base + "url"), Model: model,
			Reasoning: cfg.String(base + "reasoning"), APIKey: key, Mode: mode, Logf: logf})
		if model == "" {
			model = ollama.DefaultModel
		}
		return llm.Metered(p, llm.NewTracker(usage), model)
	}
	model := cfg.String(base + "model")
	p := openai.New(openai.Options{Name: name, URL: cfg.String(base + "url"), Model: model,
		Effort: cfg.String(base + "effort"), Reasoning: cfg.String(base + "reasoning"), APIKey: key, Mode: mode, Logf: logf})
	if model == "" {
		model = openai.Presets[name].Model
	}
	return llm.Metered(p, llm.NewTracker(usage), model)
}

// aiIsLocal says whether the configured AI provider runs on this computer
// or the local network, so its requests follow context.local: one of these
// providers whose address is certainly local without a DNS lookup
// (localhost or a local IP address), or any of them while ai.mode lets
// nothing else through. A host name that needs a lookup counts as the cloud,
// the stricter policy.
func aiIsLocal(cfg *config.Config) bool {
	name := cfg.String("ai.provider")
	if !isHTTPProvider(name) {
		return false
	}
	return llmnet.LocalOnly(cfg.String("ai.mode")) || llmnet.URLIsLocal(httpProviderURL(cfg, name))
}

// liveMode returns the ai.mode as it is now: from live when set (after
// reloads), otherwise from cfg.
func liveMode(cfg *config.Config, live func() *config.Config) func() string {
	if live == nil {
		return func() string { return cfg.String("ai.mode") }
	}
	return func() string { return live().String("ai.mode") }
}

// cloudOnly wraps a provider that always sends to a server elsewhere
// (Claude, Gemini) so that it refuses every request, before anything is
// sent, while ai.mode keeps AI requests on this computer and the local
// network (ADR-0082). The mode is read for every request, so going offline
// takes effect at once. Warm does nothing then either, as it would open a
// connection to the cloud.
func cloudOnly(p llm.Provider, name string, mode func() string) llm.Provider {
	return &cloudProvider{Provider: p, name: name, mode: mode}
}

type cloudProvider struct {
	llm.Provider
	name string
	mode func() string
}

// refused is the error for a request while ai.mode is local-only, or nil.
func (c *cloudProvider) refused() error {
	if m := c.mode(); llmnet.LocalOnly(m) {
		return fmt.Errorf("ai.mode is %s, and %s sends requests to the cloud (set ai.mode = \"cloud\", or ai.provider to a local one such as ollama)", m, c.name)
	}
	return nil
}

func (c *cloudProvider) Chat(ctx context.Context, req llm.Request) (llm.Stream, error) {
	if err := c.refused(); err != nil {
		return nil, err
	}
	return c.Provider.Chat(ctx, req)
}

func (c *cloudProvider) Warm(ctx context.Context) {
	if c.refused() != nil {
		return
	}
	if w, ok := c.Provider.(interface{ Warm(context.Context) }); ok {
		w.Warm(ctx)
	}
}
