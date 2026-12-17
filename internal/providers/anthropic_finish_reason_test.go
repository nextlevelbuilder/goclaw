package providers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseResponse_StopReason(t *testing.T) {
	p := &AnthropicProvider{}
	cases := []struct {
		stop string
		want string
	}{
		{"end_turn", "stop"},
		{"stop_sequence", "stop"},
		{"max_tokens", "length"},
		{"model_context_window_exceeded", "length"},
		{"tool_use", "tool_calls"},
		{"refusal", "content_filter"},
	}
	for _, tc := range cases {
		got := p.parseResponse(&anthropicResponse{StopReason: tc.stop}).FinishReason
		if got != tc.want {
			t.Errorf("stop_reason %q: FinishReason = %q, want %q", tc.stop, got, tc.want)
		}
	}
}

func TestStreamChat_ContextWindowStopReason(t *testing.T) {
	events := []string{
		"event: message_start\n",
		`data: {"message":{"usage":{"input_tokens":10}}}` + "\n\n",
		"event: content_block_start\n",
		`data: {"index":0,"content_block":{"type":"text","text":""}}` + "\n\n",
		"event: content_block_delta\n",
		`data: {"index":0,"delta":{"type":"text_delta","text":"partial"}}` + "\n\n",
		"event: content_block_stop\n",
		"data: {}\n\n",
		"event: message_delta\n",
		`data: {"delta":{"stop_reason":"model_context_window_exceeded"},"usage":{"output_tokens":20}}` + "\n\n",
		"event: message_stop\n",
		"data: {}\n\n",
	}
	server := newAnthropicSSEServer(t, events)
	p := newTestAnthropicProvider(server.URL)

	result, err := p.ChatStream(context.Background(), ChatRequest{
		Model:    "claude-sonnet-4-5-20250929",
		Messages: []Message{{Role: "user", Content: "hello"}},
	}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result == nil {
		t.Fatal("expected non-nil result")
	}
	if result.FinishReason != "length" {
		t.Errorf("FinishReason = %q, want length", result.FinishReason)
	}
	if result.Content != "partial" {
		t.Errorf("Content = %q, want partial", result.Content)
	}
}

func TestChat_RefusalStopDetails(t *testing.T) {
	const explanation = "I cannot assist with that request."
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"content": [],
			"stop_reason": "refusal",
			"stop_details": {
				"type": "refusal",
				"category": "cyber",
				"explanation": "` + explanation + `"
			},
			"usage": {"input_tokens": 12, "output_tokens": 0}
		}`))
	}))
	defer server.Close()

	p := newTestAnthropicProvider(server.URL)
	result, err := p.Chat(context.Background(), ChatRequest{
		Model:    "claude-sonnet-4-5-20250929",
		Messages: []Message{{Role: "user", Content: "hello"}},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.FinishReason != "content_filter" {
		t.Errorf("FinishReason = %q, want content_filter", result.FinishReason)
	}
	if result.Content != explanation {
		t.Errorf("Content = %q, want %q", result.Content, explanation)
	}
}

func TestStreamChat_RefusalStopReason(t *testing.T) {
	const explanation = "I cannot assist with that request."
	events := []string{
		"event: message_start\n",
		`data: {"message":{"usage":{"input_tokens":10}}}` + "\n\n",
		"event: message_delta\n",
		`data: {"delta":{"stop_reason":"refusal","stop_details":{"type":"refusal","category":"cyber","explanation":"` + explanation + `"}},"usage":{"output_tokens":0}}` + "\n\n",
		"event: message_stop\n",
		"data: {}\n\n",
	}
	server := newAnthropicSSEServer(t, events)
	p := newTestAnthropicProvider(server.URL)

	var streamed string
	result, err := p.ChatStream(context.Background(), ChatRequest{
		Model:    "claude-sonnet-4-5-20250929",
		Messages: []Message{{Role: "user", Content: "hello"}},
	}, func(chunk StreamChunk) {
		streamed += chunk.Content
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.FinishReason != "content_filter" {
		t.Errorf("FinishReason = %q, want content_filter", result.FinishReason)
	}
	if result.Content != explanation {
		t.Errorf("Content = %q, want %q", result.Content, explanation)
	}
	if streamed != explanation {
		t.Errorf("streamed = %q, want %q", streamed, explanation)
	}
}
