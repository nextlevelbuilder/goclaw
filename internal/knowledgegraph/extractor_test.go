package knowledgegraph

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/providers"
)

func TestSanitizeJSON(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "valid JSON unchanged",
			input: `{"confidence": 0.85}`,
			want:  `{"confidence": 0.85}`,
		},
		{
			name:  "fix spaced decimal",
			input: `{"confidence": 0. 85}`,
			want:  `{"confidence": 0.85}`,
		},
		{
			name:  "fix multiple spaced decimals",
			input: `{"a": 0. 9, "b": 1. 0}`,
			want:  `{"a": 0.9, "b": 1.0}`,
		},
		{
			name:  "fix spaced decimal with multiple spaces",
			input: `{"confidence": 0.   75}`,
			want:  `{"confidence": 0.75}`,
		},
		{
			name:  "preserve decimal-like pattern in strings",
			input: `{"description": "Founded in 2023. 15 employees"}`,
			want:  `{"description": "Founded in 2023. 15 employees"}`,
		},
		{
			name:  "preserve spaced period in strings (no digit before dot)",
			input: `{"description": "Mr. Smith leads the team"}`,
			want:  `{"description": "Mr. Smith leads the team"}`,
		},
		{
			name:  "mixed: fix value decimal, preserve string decimal",
			input: `{"description": "Version 2. 0 alpha", "confidence": 0. 9}`,
			want:  `{"description": "Version 2. 0 alpha", "confidence": 0.9}`,
		},
		{
			name:  "fix trailing comma in array",
			input: `{"items": [1, 2, 3,]}`,
			want:  `{"items": [1, 2, 3]}`,
		},
		{
			name:  "fix trailing comma in object",
			input: `{"a": 1, "b": 2,}`,
			want:  `{"a": 1, "b": 2}`,
		},
		{
			name:  "trailing comma with whitespace",
			input: `{"a": 1,  }`,
			want:  `{"a": 1  }`,
		},
		{
			name:  "trailing comma with newline",
			input: "{\"a\": 1,\n}",
			want:  "{\"a\": 1\n}",
		},
		{
			name:  "preserve comma in string value",
			input: `{"text": "hello, world,"}`,
			want:  `{"text": "hello, world,"}`,
		},
		{
			name:  "escaped quote in string",
			input: `{"text": "she said \"0. 5\" loudly", "val": 0. 5}`,
			want:  `{"text": "she said \"0. 5\" loudly", "val": 0.5}`,
		},
		{
			name:  "nested structure",
			input: `{"entities": [{"confidence": 0. 85,}]}`,
			want:  `{"entities": [{"confidence": 0.85}]}`,
		},
		{
			name:  "empty input",
			input: "",
			want:  "",
		},
		{
			name:  "no fixes needed",
			input: `{"entities": [], "relations": []}`,
			want:  `{"entities": [], "relations": []}`,
		},
		{
			name:  "truncated LLM response does not crash",
			input: `{"entities": [{"name": "Facebook Ads", "confidence": 0.9}, {"name": "TikT`,
			want:  `{"entities": [{"name": "Facebook Ads", "confidence": 0.9}, {"name": "TikT`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := sanitizeJSON(tt.input)
			if got != tt.want {
				t.Errorf("sanitizeJSON():\n  input: %s\n  got:   %s\n  want:  %s", tt.input, got, tt.want)
			}
		})
	}
}

func TestTruncatedJSONParseFails(t *testing.T) {
	truncated := `{"entities": [{"name": "Facebook Ads", "confidence": 0.9}, {"name": "TikT`
	sanitized := sanitizeJSON(truncated)

	var result ExtractionResult
	err := json.Unmarshal([]byte(sanitized), &result)
	if err == nil {
		t.Error("expected parse error for truncated JSON, got nil")
	}
}

func TestStripCodeBlock(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "no code block",
			input: `{"entities": []}`,
			want:  `{"entities": []}`,
		},
		{
			name:  "json code block",
			input: "```json\n{\"entities\": []}\n```",
			want:  `{"entities": []}`,
		},
		{
			name:  "plain code block",
			input: "```\n{\"entities\": []}\n```",
			want:  `{"entities": []}`,
		},
		{
			name:  "code block with surrounding whitespace",
			input: "  ```json\n{\"entities\": []}\n```  ",
			want:  `{"entities": []}`,
		},
		{
			name:  "empty input",
			input: "",
			want:  "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := stripCodeBlock(tt.input)
			if got != tt.want {
				t.Errorf("stripCodeBlock():\n  got:  %s\n  want: %s", got, tt.want)
			}
		})
	}
}

type stubKGProvider struct {
	content string
}

func (s *stubKGProvider) Chat(ctx context.Context, req providers.ChatRequest) (*providers.ChatResponse, error) {
	return &providers.ChatResponse{Content: s.content}, nil
}

func (s *stubKGProvider) ChatStream(ctx context.Context, req providers.ChatRequest, onChunk func(providers.StreamChunk)) (*providers.ChatResponse, error) {
	return s.Chat(ctx, req)
}

func (s *stubKGProvider) DefaultModel() string { return "stub" }
func (s *stubKGProvider) Name() string         { return "stub" }

func TestExtract_LeadingThinkBlock(t *testing.T) {
	const payload = `{"entities":[{"external_id":"alice","name":"Alice","entity_type":"person","confidence":0.9}],"relations":[]}`

	cases := []struct {
		name     string
		content  string
		wantName string
		wantErr  bool
	}{
		{
			name:     "leading think before JSON",
			content:  "<think>plan entities</think>\n" + payload,
			wantName: "Alice",
		},
		{
			name:     "multiple leading think blocks and code fence",
			content:  "<think>first</think>\n<think>second</think>\n```json\n" + payload + "\n```",
			wantName: "Alice",
		},
		{
			name:     "think inside code fence",
			content:  "```json\n<think>inside fence</think>\n" + payload + "\n```",
			wantName: "Alice",
		},
		{
			name:     "think inside JSON string value preserved",
			content:  `{"entities":[{"external_id":"alice","name":"<think>Alice</think>","entity_type":"person","confidence":0.9}],"relations":[]}`,
			wantName: "<think>Alice</think>",
		},
		{
			name:    "unclosed leading think fails parse",
			content: "<think>still thinking\n" + payload,
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ext := NewExtractor(&stubKGProvider{content: tc.content}, "stub", 0.5)
			res, err := ext.Extract(context.Background(), "Alice works here.")
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %+v", res)
				}
				return
			}
			if err != nil {
				t.Fatalf("Extract() error = %v", err)
			}
			if len(res.Entities) != 1 || res.Entities[0].Name != tc.wantName {
				t.Fatalf("entities = %+v, want single entity named %q", res.Entities, tc.wantName)
			}
		})
	}
}
