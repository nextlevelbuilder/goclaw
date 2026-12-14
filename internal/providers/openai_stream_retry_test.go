package providers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newOpenAIStreamRetryServer(t *testing.T, bodies ...string) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := int(calls.Add(1))
		if n > len(bodies) {
			n = len(bodies)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(bodies[n-1]))
	}))
	t.Cleanup(server.Close)
	return server, &calls
}

func newRetryingOpenAIProvider(baseURL string) *OpenAIProvider {
	p := NewOpenAIProvider("test", "test-key", baseURL, "gpt-4")
	p.retryConfig = RetryConfig{Attempts: 3, MinDelay: time.Millisecond, MaxDelay: time.Millisecond}
	return p
}

const rateLimitStreamEvent = `data: {"error":{"message":"Rate limit exceeded","code":429}}` + "\n\n"

func TestOpenAIChatStream_RetriesPreOutputErrorEvent(t *testing.T) {
	server, calls := newOpenAIStreamRetryServer(t,
		rateLimitStreamEvent,
		`data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\ndata: [DONE]\n\n",
	)

	var got string
	resp, err := newRetryingOpenAIProvider(server.URL).ChatStream(context.Background(),
		ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}},
		func(c StreamChunk) { got += c.Content })
	if err != nil {
		t.Fatalf("ChatStream() error = %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("requests = %d, want 2", calls.Load())
	}
	if resp.Content != "ok" || got != "ok" {
		t.Fatalf("content = %q, streamed = %q, want ok", resp.Content, got)
	}
}

func TestOpenAIChatStream_NoRetryAfterOutput(t *testing.T) {
	server, calls := newOpenAIStreamRetryServer(t,
		`data: {"choices":[{"delta":{"content":"Hel"}}]}`+"\n\n"+rateLimitStreamEvent,
	)

	var got string
	_, err := newRetryingOpenAIProvider(server.URL).ChatStream(context.Background(),
		ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}},
		func(c StreamChunk) { got += c.Content })
	if err == nil || !strings.Contains(err.Error(), "Rate limit exceeded") {
		t.Fatalf("err = %v, want stream error", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("requests = %d, want 1", calls.Load())
	}
	if got != "Hel" {
		t.Fatalf("streamed = %q, want Hel", got)
	}
}

func TestOpenAIChatStream_NoRetryOnNonRetryableErrorEvent(t *testing.T) {
	server, calls := newOpenAIStreamRetryServer(t,
		`data: {"error":{"message":"invalid model","code":400}}`+"\n\n",
	)

	_, err := newRetryingOpenAIProvider(server.URL).ChatStream(context.Background(),
		ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err == nil || !strings.Contains(err.Error(), "invalid model") {
		t.Fatalf("err = %v, want stream error", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("requests = %d, want 1", calls.Load())
	}
}
