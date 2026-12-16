package main

import (
	"context"
	"errors"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/llm"
	"github.com/irobinson010/footman/internal/llm/gemini"
	"github.com/irobinson010/footman/internal/platform"
)

// newGemini builds the Gemini provider from config. The API key is resolved
// from the keychain reference at call time and never logged. Usage is
// tracked for the cost caps.
func newGemini(cfg *config.Config, plat platform.Platform, usage llm.UsageFunc) llm.Provider {
	const base = "ai.providers.gemini."
	model := cfg.String(base + "model")
	p := gemini.New(gemini.Options{
		Model:   model,
		BaseURL: cfg.String(base + "url"),
		APIKey: func(ctx context.Context) (string, error) {
			ref, ok := cfg.Secret(base + "api_key")
			if !ok || ref.Name == "" {
				return "", errors.New("ai.providers.gemini.api_key is not set (expected keychain:gemini)")
			}
			return plat.Secrets().Get(ctx, ref.Name)
		},
	})
	if model == "" {
		model = gemini.DefaultModel
	}
	return llm.Metered(p, llm.NewTracker(usage), model)
}
