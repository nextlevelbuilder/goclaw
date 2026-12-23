package providers

import (
	"reflect"
	"testing"
)

func testToolDefinitions() []ToolDefinition {
	return []ToolDefinition{
		{
			Type: "function",
			Function: &ToolFunctionSchema{
				Name:        "get_weather",
				Description: "Get weather",
				Parameters:  map[string]any{"type": "object"},
			},
		},
	}
}

func TestCodexBuildRequestBody_ToolChoice(t *testing.T) {
	p := NewCodexProvider("test-codex", &staticTokenSource{token: "tok"}, "https://api.openai.com/v1", "gpt-5.3-codex")

	t.Run("propagates required when tools present", func(t *testing.T) {
		body := p.buildRequestBody(ChatRequest{
			Model:    "gpt-5.3-codex",
			Messages: []Message{{Role: "user", Content: "hi"}},
			Tools:    testToolDefinitions(),
			Options:  map[string]any{OptToolChoice: "required"},
		}, false)

		if got := body["tool_choice"]; got != "required" {
			t.Fatalf("body[tool_choice] = %#v, want %q", got, "required")
		}
	})

	t.Run("omitted when option absent", func(t *testing.T) {
		body := p.buildRequestBody(ChatRequest{
			Model:    "gpt-5.3-codex",
			Messages: []Message{{Role: "user", Content: "hi"}},
			Tools:    testToolDefinitions(),
		}, false)

		if _, exists := body["tool_choice"]; exists {
			t.Fatalf("expected tool_choice to be omitted, got %#v", body["tool_choice"])
		}
	})

	t.Run("omitted when option empty string", func(t *testing.T) {
		body := p.buildRequestBody(ChatRequest{
			Model:    "gpt-5.3-codex",
			Messages: []Message{{Role: "user", Content: "hi"}},
			Tools:    testToolDefinitions(),
			Options:  map[string]any{OptToolChoice: ""},
		}, false)

		if _, exists := body["tool_choice"]; exists {
			t.Fatalf("expected tool_choice to be omitted, got %#v", body["tool_choice"])
		}
	})

	t.Run("omitted when no tools", func(t *testing.T) {
		body := p.buildRequestBody(ChatRequest{
			Model:    "gpt-5.3-codex",
			Messages: []Message{{Role: "user", Content: "hi"}},
			Options:  map[string]any{OptToolChoice: "required"},
		}, false)

		if _, exists := body["tool_choice"]; exists {
			t.Fatalf("expected tool_choice to be omitted without tools, got %#v", body["tool_choice"])
		}
	})
}

func TestAnthropicBuildRequestBody_ToolChoice(t *testing.T) {
	p := NewAnthropicProvider("test-key")

	t.Run("required maps to any without thinking", func(t *testing.T) {
		body := p.buildRequestBody("claude-sonnet-4-5-20250929", ChatRequest{
			Messages: []Message{{Role: "user", Content: "hi"}},
			Tools:    testToolDefinitions(),
			Options:  map[string]any{OptToolChoice: "required"},
		}, false)

		want := map[string]any{"type": "any"}
		if !reflect.DeepEqual(body["tool_choice"], want) {
			t.Fatalf("body[tool_choice] = %#v, want %#v", body["tool_choice"], want)
		}
	})

	t.Run("auto and none map to objects", func(t *testing.T) {
		for _, tc := range []string{"auto", "none"} {
			body := p.buildRequestBody("claude-sonnet-4-5-20250929", ChatRequest{
				Messages: []Message{{Role: "user", Content: "hi"}},
				Tools:    testToolDefinitions(),
				Options:  map[string]any{OptToolChoice: tc},
			}, false)

			want := map[string]any{"type": tc}
			if !reflect.DeepEqual(body["tool_choice"], want) {
				t.Fatalf("tc=%q: body[tool_choice] = %#v, want %#v", tc, body["tool_choice"], want)
			}
		}
	})

	t.Run("omitted without tools or without option", func(t *testing.T) {
		bodyNoTools := p.buildRequestBody("claude-sonnet-4-5-20250929", ChatRequest{
			Messages: []Message{{Role: "user", Content: "hi"}},
			Options:  map[string]any{OptToolChoice: "required"},
		}, false)
		if _, exists := bodyNoTools["tool_choice"]; exists {
			t.Fatalf("expected tool_choice omitted without tools, got %#v", bodyNoTools["tool_choice"])
		}

		bodyNoOpt := p.buildRequestBody("claude-sonnet-4-5-20250929", ChatRequest{
			Messages: []Message{{Role: "user", Content: "hi"}},
			Tools:    testToolDefinitions(),
		}, false)
		if _, exists := bodyNoOpt["tool_choice"]; exists {
			t.Fatalf("expected tool_choice omitted without option, got %#v", bodyNoOpt["tool_choice"])
		}
	})

	for _, tc := range []struct {
		name  string
		model string
	}{
		{name: "enabled thinking", model: "claude-sonnet-4-5-20250929"},
		{name: "adaptive thinking", model: "claude-opus-4-7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bodyReq := p.buildRequestBody(tc.model, ChatRequest{
				Messages: []Message{{Role: "user", Content: "hi"}},
				Tools:    testToolDefinitions(),
				Options: map[string]any{
					OptThinkingLevel: "medium",
					OptToolChoice:    "required",
				},
			}, false)
			if _, exists := bodyReq["thinking"]; !exists {
				t.Fatalf("expected thinking to remain set")
			}
			if _, exists := bodyReq["tool_choice"]; exists {
				t.Fatalf("expected forced tool_choice omitted with thinking, got %#v", bodyReq["tool_choice"])
			}

			for _, allowed := range []string{"auto", "none"} {
				bodyAllowed := p.buildRequestBody(tc.model, ChatRequest{
					Messages: []Message{{Role: "user", Content: "hi"}},
					Tools:    testToolDefinitions(),
					Options: map[string]any{
						OptThinkingLevel: "medium",
						OptToolChoice:    allowed,
					},
				}, false)
				want := map[string]any{"type": allowed}
				if !reflect.DeepEqual(bodyAllowed["tool_choice"], want) {
					t.Fatalf("allowed=%q: body[tool_choice] = %#v, want %#v", allowed, bodyAllowed["tool_choice"], want)
				}
			}
		})
	}
}
