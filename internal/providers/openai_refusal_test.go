package providers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOpenAIChat_RefusalFallback(t *testing.T) {
	tests := []struct {
		name        string
		response    string
		wantContent string
	}{
		{
			name:        "null content with refusal returns refusal text",
			response:    `{"choices":[{"message":{"role":"assistant","content":null,"refusal":"I cannot assist with that request."},"finish_reason":"stop"}]}`,
			wantContent: "I cannot assist with that request.",
		},
		{
			name:        "empty content with refusal returns refusal text",
			response:    `{"choices":[{"message":{"role":"assistant","content":"","refusal":"Policy refusal."},"finish_reason":"stop"}]}`,
			wantContent: "Policy refusal.",
		},
		{
			name:        "non-empty content takes precedence over refusal",
			response:    `{"choices":[{"message":{"role":"assistant","content":"Allowed answer","refusal":"Ignored refusal"},"finish_reason":"stop"}]}`,
			wantContent: "Allowed answer",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, tt.response)
			}))
			defer srv.Close()

			p := NewOpenAIProvider("test-openai", "test-key", srv.URL, "gpt-4o")
			resp, err := p.Chat(context.Background(), ChatRequest{
				Messages: []Message{{Role: "user", Content: "hi"}},
			})
			if err != nil {
				t.Fatalf("Chat() error = %v", err)
			}
			if resp.Content != tt.wantContent {
				t.Errorf("Chat() Content = %q, want %q", resp.Content, tt.wantContent)
			}
		})
	}
}

func TestOpenAIChatStream_RefusalFallback(t *testing.T) {
	tests := []struct {
		name        string
		sseBody     string
		wantContent string
	}{
		{
			name: "streamed delta.refusal chunks populate content and stream callback",
			sseBody: strings.Join([]string{
				`data: {"choices":[{"delta":{"role":"assistant","content":null,"refusal":"I cannot "},"finish_reason":null}]}`,
				``,
				`data: {"choices":[{"delta":{"refusal":"help with that."},"finish_reason":null}]}`,
				``,
				`data: {"choices":[{"delta":{},"finish_reason":"stop"}]}`,
				``,
				`data: [DONE]`,
				``,
			}, "\n"),
			wantContent: "I cannot help with that.",
		},
		{
			name: "delta.content takes precedence over delta.refusal",
			sseBody: strings.Join([]string{
				`data: {"choices":[{"delta":{"content":"Safe output","refusal":"Ignored"},"finish_reason":"stop"}]}`,
				``,
				`data: [DONE]`,
				``,
			}, "\n"),
			wantContent: "Safe output",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, tt.sseBody)
			}))
			defer srv.Close()

			p := NewOpenAIProvider("test-openai", "test-key", srv.URL, "gpt-4o")
			var streamed strings.Builder
			resp, err := p.ChatStream(context.Background(), ChatRequest{
				Messages: []Message{{Role: "user", Content: "hi"}},
			}, func(chunk StreamChunk) {
				streamed.WriteString(chunk.Content)
			})
			if err != nil {
				t.Fatalf("ChatStream() error = %v", err)
			}
			if resp.Content != tt.wantContent {
				t.Errorf("ChatStream() Content = %q, want %q", resp.Content, tt.wantContent)
			}
			if streamed.String() != tt.wantContent {
				t.Errorf("ChatStream() streamed = %q, want %q", streamed.String(), tt.wantContent)
			}
		})
	}
}
