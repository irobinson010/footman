package openai

import (
	"encoding/json"
	"testing"

	"github.com/irobinson010/footman/internal/llm"
)

func TestOpenAIBody(t *testing.T) {
	for _, c := range []struct {
		name, url, model, effort string
		wantEffort               string
		wantCompletion           bool
	}{
		{"openai reasoning model defaults to low", "", "gpt-5-mini", "", "low", true},
		{"openai chat model gets none", "", "gpt-5-chat-latest", "", "", true},
		{"openai older model gets none", "", "gpt-4.1-mini", "", "", true},
		{"configured effort is sent", "", "gpt-4.1-mini", "medium", "medium", true},
		{"max is sent as high", "", "o3", "max", "high", true},
		{"default sends none", "", "o4-mini", "default", "", true},
		{"compatible server uses max_tokens", "http://localhost:1234/v1", "qwen3-8b", "", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := New(Options{URL: c.url, Model: c.model, Effort: c.effort})
			b, err := p.body(llm.Request{MaxTokens: 300, Messages: []llm.Message{{Role: llm.User, Text: "Hi"}}}, c.model, false, true)
			if err != nil {
				t.Fatal(err)
			}
			var m map[string]any
			if err := json.Unmarshal(b, &m); err != nil {
				t.Fatal(err)
			}
			if got, _ := m["reasoning_effort"].(string); got != c.wantEffort {
				t.Errorf("reasoning_effort = %q, want %q", got, c.wantEffort)
			}
			_, completion := m["max_completion_tokens"]
			_, plain := m["max_tokens"]
			if completion != c.wantCompletion || plain == c.wantCompletion {
				t.Errorf("max_completion_tokens %v, max_tokens %v", completion, plain)
			}
		})
	}
}

func TestBadSchemaIsRefused(t *testing.T) {
	p := New(Options{Model: "m"})
	_, err := p.body(llm.Request{Tools: []llm.ToolDef{{Name: "x", Schema: json.RawMessage(`{"type":`)}}}, "m", true, true)
	if err == nil {
		t.Error("a broken schema was sent")
	}
}

func TestUnknownRoleIsRefused(t *testing.T) {
	p := New(Options{Model: "m"})
	if _, err := p.body(llm.Request{Messages: []llm.Message{{Role: "narrator", Text: "x"}}}, "m", false, true); err == nil {
		t.Error("an unknown role was sent")
	}
}
