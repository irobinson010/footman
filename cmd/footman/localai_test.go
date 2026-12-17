package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/irobinson010/footman/internal/config"
	"github.com/irobinson010/footman/internal/llm"
	"github.com/irobinson010/footman/internal/llm/llmnet"
	pfake "github.com/irobinson010/footman/internal/platform/fake"
	"github.com/irobinson010/footman/internal/registry"
)

func TestHTTPProviderNames(t *testing.T) {
	names := httpProviderNames()
	for _, n := range []string{"ollama", "openai", "openrouter", "lmstudio", "llamacpp", "vllm"} {
		if !slices.Contains(names, n) || !isHTTPProvider(n) {
			t.Errorf("%s missing from %v", n, names)
		}
	}
	if isHTTPProvider("claude") || !slices.Contains(aiProviderNames(), "claude") || !slices.Contains(aiProviderNames(), "gemini") {
		t.Error("claude")
	}
}

// The provider is built from its section, follows ai.mode as it is now,
// and resolves its key from the keychain only when one is configured.
func TestNewHTTPProvider(t *testing.T) {
	cfg, err := config.Parse([]byte("[ai]\nprovider = \"openai\"\n[ai.providers.openai]\napi_key = \"keychain:openai\"\nurl = \"http://203.0.113.9/v1\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	plat, err := pfake.New(registry.Map(nil))
	if err != nil {
		t.Fatal(err)
	}
	if err := plat.Secrets().Set(context.Background(), "openai", "sk-test"); err != nil {
		t.Fatal(err)
	}
	live, err := config.Parse([]byte("[ai]\nmode = \"offline\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	p := newHTTPProvider("openai", cfg, func() *config.Config { return live }, plat, t.Logf, nil)
	if !p.Capabilities().Local {
		t.Error("not local while offline")
	}
	_, err = p.Chat(context.Background(), llm.Request{Messages: []llm.Message{{Role: llm.User, Text: "Hi"}}})
	var nl *llmnet.NotLocalError
	if !errors.As(err, &nl) || strings.Contains(err.Error(), "sk-test") {
		t.Errorf("error = %v", err)
	}

	o := newHTTPProvider("ollama", cfg, nil, plat, t.Logf, nil)
	if c := o.Capabilities(); !c.Local || !c.Tools {
		t.Errorf("ollama caps = %+v", c)
	}
}

// Claude and Gemini always send to the cloud: offline and local-first refuse
// them before anything is sent, following ai.mode as it is now.
func TestCloudProvidersRefusedWhenLocalOnly(t *testing.T) {
	inner := &countingProvider{}
	mode := "offline"
	p := cloudOnly(inner, "claude", func() string { return mode })
	for _, m := range []string{"offline", "local-first", "something-new"} {
		mode = m
		if _, err := p.Chat(context.Background(), llm.Request{}); err == nil || !strings.Contains(err.Error(), "ai.mode is "+m) {
			t.Errorf("%s: err = %v", m, err)
		}
		p.(interface{ Warm(context.Context) }).Warm(context.Background())
	}
	if inner.chats != 0 || inner.warms != 0 {
		t.Fatalf("sent while local-only: %+v", inner)
	}
	mode = "cloud"
	if _, err := p.Chat(context.Background(), llm.Request{}); err != nil {
		t.Fatal(err)
	}
	p.(interface{ Warm(context.Context) }).Warm(context.Background())
	if inner.chats != 1 || inner.warms != 1 {
		t.Errorf("cloud: %+v", inner)
	}
}

type countingProvider struct{ chats, warms int }

func (c *countingProvider) Chat(context.Context, llm.Request) (llm.Stream, error) {
	c.chats++
	return nil, nil
}
func (c *countingProvider) Capabilities() llm.Caps { return llm.Caps{} }
func (c *countingProvider) Warm(context.Context)   { c.warms++ }
