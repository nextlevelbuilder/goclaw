package providers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const anthropicStreamOKEvents = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":1}}}\n\n" +
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n" +
	"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":1}}\n\n" +
	"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

func anthropicStreamErrorEvent(errType, msg string) string {
	return fmt.Sprintf("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":%q,\"message\":%q}}\n\n", errType, msg)
}

func newRetryingAnthropicProvider(baseURL string) *AnthropicProvider {
	p := NewAnthropicProvider("test-key", WithAnthropicBaseURL(baseURL))
	p.retryConfig.Attempts = 3
	p.retryConfig.MinDelay = time.Millisecond
	p.retryConfig.MaxDelay = time.Millisecond
	return p
}

// Anthropic may accept a stream with HTTP 200 and then report overload or rate
// limiting as an SSE `error` event before any content is produced.
func TestAnthropicChatStream_RetriesPreOutputErrorEvent(t *testing.T) {
	for _, errType := range []string{"overloaded_error", "rate_limit_error"} {
		t.Run(errType, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				if calls.Add(1) == 1 {
					fmt.Fprint(w, anthropicStreamErrorEvent(errType, "transient"))
					return
				}
				fmt.Fprint(w, anthropicStreamOKEvents)
			}))
			defer server.Close()

			var content strings.Builder
			resp, err := newRetryingAnthropicProvider(server.URL).ChatStream(context.Background(), ChatRequest{
				Messages: []Message{{Role: "user", Content: "hi"}},
			}, func(c StreamChunk) { content.WriteString(c.Content) })
			if err != nil {
				t.Fatalf("ChatStream: %v", err)
			}
			if resp.Content != "ok" || content.String() != "ok" || calls.Load() != 2 {
				t.Fatalf("content = %q, streamed = %q, calls = %d; want \"ok\" after 2 calls", resp.Content, content.String(), calls.Load())
			}
		})
	}
}

// Once text has been streamed to the caller, a retry would duplicate it.
func TestAnthropicChatStream_NoRetryAfterOutput(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n"+
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n"+
			anthropicStreamErrorEvent("overloaded_error", "Overloaded"))
	}))
	defer server.Close()

	_, err := newRetryingAnthropicProvider(server.URL).ChatStream(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	}, func(StreamChunk) {})
	if err == nil || !strings.Contains(err.Error(), "overloaded_error") {
		t.Fatalf("err = %v; want overloaded_error", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d; want 1 (no retry after streamed output)", calls.Load())
	}
}

// Non-transient stream errors are returned without retrying.
func TestAnthropicChatStream_NoRetryOnInvalidRequestEvent(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, anthropicStreamErrorEvent("invalid_request_error", "bad request"))
	}))
	defer server.Close()

	_, err := newRetryingAnthropicProvider(server.URL).ChatStream(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err == nil || calls.Load() != 1 {
		t.Fatalf("err = %v, calls = %d; want error after 1 call", err, calls.Load())
	}
}
