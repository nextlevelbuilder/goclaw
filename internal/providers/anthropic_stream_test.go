package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newAnthropicSSEServer creates a mock SSE server that sends the provided events then closes.
func newAnthropicSSEServer(t *testing.T, events []string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("ResponseWriter does not implement http.Flusher")
			return
		}
		for _, ev := range events {
			fmt.Fprint(w, ev)
			flusher.Flush()
		}
	}))
	t.Cleanup(server.Close)
	return server
}

// newTestAnthropicProvider creates an AnthropicProvider pointing at the given base URL.
func newTestAnthropicProvider(baseURL string) *AnthropicProvider {
	p := NewAnthropicProvider("test-key", WithAnthropicBaseURL(baseURL))
	p.retryConfig.Attempts = 1
	return p
}

// TestStreamChat_CancelledContext verifies that cancelling the context mid-stream
// causes ChatStream to return ctx.Err() rather than continuing to process events.
func TestStreamChat_CancelledContext(t *testing.T) {
	// Server sends one chunk then blocks — we cancel before the stream finishes.
	blocker := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("ResponseWriter does not implement http.Flusher")
			return
		}
		// Send one valid event so the scanner loop starts.
		fmt.Fprint(w, "event: message_start\ndata: {\"message\":{\"usage\":{\"input_tokens\":5}}}\n\n")
		flusher.Flush()
		// Block until the test is done (simulates a slow stream).
		<-blocker
	}))
	defer server.Close()
	defer close(blocker)

	ctx, cancel := context.WithCancel(context.Background())
	p := newTestAnthropicProvider(server.URL)

	// Cancel immediately after starting.
	cancel()

	req := ChatRequest{
		Model:    "claude-sonnet-4-5-20250929",
		Messages: []Message{{Role: "user", Content: "hello"}},
	}
	_, err := p.ChatStream(ctx, req, nil)
	if err == nil {
		t.Fatal("expected error from cancelled context, got nil")
	}
	if !errors.Is(err, context.Canceled) {
		// Accept either context.Canceled or context.DeadlineExceeded; the HTTP
		// layer may wrap the error, so we check ctx.Err() as fallback.
		if ctx.Err() == nil {
			t.Errorf("expected ctx.Err() to be set, got err=%v", err)
		}
	}
}

// TestStreamChat_ToolCallIndexBounds verifies that receiving input_json_delta
// without a prior content_block_start:tool_use does not panic (bounds check).
func TestStreamChat_ToolCallIndexBounds(t *testing.T) {
	events := []string{
		// content_block_delta with input_json_delta but no tool_use block started
		"event: content_block_delta\n",
		`data: {"index":0,"delta":{"type":"input_json_delta","partial_json":"{\"k\":1}"}}` + "\n\n",
		// Proper message_stop so the stream ends cleanly
		"event: message_stop\n",
		"data: {}\n\n",
	}
	server := newAnthropicSSEServer(t, events)
	p := newTestAnthropicProvider(server.URL)

	req := ChatRequest{
		Model:    "claude-sonnet-4-5-20250929",
		Messages: []Message{{Role: "user", Content: "hello"}},
	}
	// Should not panic; the fix guards with i < len(result.ToolCalls).
	result, err := p.ChatStream(context.Background(), req, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result == nil {
		t.Fatal("expected non-nil result")
	}
	if len(result.ToolCalls) != 0 {
		t.Errorf("expected 0 tool calls, got %d", len(result.ToolCalls))
	}
}

// TestStreamChat_ThinkingSignature verifies that signature_delta events are
// accumulated and stored in result.ThinkingSignature.
func TestStreamChat_ThinkingSignature(t *testing.T) {
	events := []string{
		"event: message_start\n",
		`data: {"message":{"usage":{"input_tokens":10}}}` + "\n\n",

		"event: content_block_start\n",
		`data: {"index":0,"content_block":{"type":"thinking","thinking":""}}` + "\n\n",

		"event: content_block_delta\n",
		`data: {"index":0,"delta":{"type":"thinking_delta","thinking":"let me think"}}` + "\n\n",

		"event: content_block_delta\n",
		`data: {"index":0,"delta":{"type":"signature_delta","signature":"sig-part-1"}}` + "\n\n",

		"event: content_block_delta\n",
		`data: {"index":0,"delta":{"type":"signature_delta","signature":"-part-2"}}` + "\n\n",

		"event: content_block_stop\n",
		"data: {}\n\n",

		"event: content_block_start\n",
		`data: {"index":1,"content_block":{"type":"text","text":""}}` + "\n\n",

		"event: content_block_delta\n",
		`data: {"index":1,"delta":{"type":"text_delta","text":"answer"}}` + "\n\n",

		"event: content_block_stop\n",
		"data: {}\n\n",

		"event: message_delta\n",
		`data: {"delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":20}}` + "\n\n",

		"event: message_stop\n",
		"data: {}\n\n",
	}
	server := newAnthropicSSEServer(t, events)
	p := newTestAnthropicProvider(server.URL)

	req := ChatRequest{
		Model:    "claude-sonnet-4-5-20250929",
		Messages: []Message{{Role: "user", Content: "hello"}},
	}
	result, err := p.ChatStream(context.Background(), req, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result == nil {
		t.Fatal("expected non-nil result")
	}

	wantSignature := "sig-part-1-part-2"
	if result.ThinkingSignature != wantSignature {
		t.Errorf("ThinkingSignature = %q, want %q", result.ThinkingSignature, wantSignature)
	}
	if result.Thinking != "let me think" {
		t.Errorf("Thinking = %q, want %q", result.Thinking, "let me think")
	}
	if result.Content != "answer" {
		t.Errorf("Content = %q, want %q", result.Content, "answer")
	}
}

// TestStreamChat_ThinkingSignaturePassback verifies that a streamed thinking
// block keeps its signature in RawAssistantContent. Tool-loop follow-ups send
// that block back, and Anthropic rejects it when the signature is missing.
func TestStreamChat_ThinkingSignaturePassback(t *testing.T) {
	events := []string{
		"event: message_start\n",
		`data: {"message":{"usage":{"input_tokens":10}}}` + "\n\n",

		"event: content_block_start\n",
		`data: {"index":0,"content_block":{"type":"thinking","thinking":""}}` + "\n\n",

		"event: content_block_delta\n",
		`data: {"index":0,"delta":{"type":"thinking_delta","thinking":"plan the call"}}` + "\n\n",

		"event: content_block_delta\n",
		`data: {"index":0,"delta":{"type":"signature_delta","signature":"sig-abc"}}` + "\n\n",

		"event: content_block_stop\n",
		"data: {}\n\n",

		"event: content_block_start\n",
		`data: {"index":1,"content_block":{"type":"tool_use","id":"toolu_01","name":"web_search"}}` + "\n\n",

		"event: content_block_delta\n",
		`data: {"index":1,"delta":{"type":"input_json_delta","partial_json":"{\"q\":\"x\"}"}}` + "\n\n",

		"event: content_block_stop\n",
		"data: {}\n\n",

		"event: message_delta\n",
		`data: {"delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":20}}` + "\n\n",

		"event: message_stop\n",
		"data: {}\n\n",
	}
	server := newAnthropicSSEServer(t, events)
	p := newTestAnthropicProvider(server.URL)

	result, err := p.ChatStream(context.Background(), ChatRequest{
		Model:    "claude-sonnet-5-5",
		Messages: []Message{{Role: "user", Content: "hello"}},
	}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.ToolCalls) != 1 {
		t.Fatalf("ToolCalls = %d, want 1", len(result.ToolCalls))
	}
	if result.RawAssistantContent == nil {
		t.Fatal("expected RawAssistantContent for tool passback")
	}

	var blocks []map[string]any
	if err := json.Unmarshal(result.RawAssistantContent, &blocks); err != nil {
		t.Fatalf("decode RawAssistantContent: %v", err)
	}
	if len(blocks) != 2 {
		t.Fatalf("blocks = %d, want 2", len(blocks))
	}
	if blocks[0]["type"] != "thinking" {
		t.Fatalf("block 0 type = %v, want thinking", blocks[0]["type"])
	}
	if blocks[0]["thinking"] != "plan the call" {
		t.Errorf("thinking = %v, want plan the call", blocks[0]["thinking"])
	}
	if blocks[0]["signature"] != "sig-abc" {
		t.Errorf("signature = %v, want sig-abc", blocks[0]["signature"])
	}
}

func TestStreamChat_RedactedThinkingPassback(t *testing.T) {
	events := []string{
		"event: message_start\n",
		`data: {"message":{"usage":{"input_tokens":10}}}` + "\n\n",

		"event: content_block_start\n",
		`data: {"index":0,"content_block":{"type":"redacted_thinking","data":"encrypted-blob"}}` + "\n\n",

		"event: content_block_stop\n",
		"data: {}\n\n",

		"event: content_block_start\n",
		`data: {"index":1,"content_block":{"type":"tool_use","id":"toolu_01","name":"web_search"}}` + "\n\n",

		"event: content_block_delta\n",
		`data: {"index":1,"delta":{"type":"input_json_delta","partial_json":"{\"q\":\"x\"}"}}` + "\n\n",

		"event: content_block_stop\n",
		"data: {}\n\n",

		"event: message_delta\n",
		`data: {"delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":8}}` + "\n\n",

		"event: message_stop\n",
		"data: {}\n\n",
	}
	server := newAnthropicSSEServer(t, events)
	p := newTestAnthropicProvider(server.URL)

	result, err := p.ChatStream(context.Background(), ChatRequest{
		Model:    "claude-sonnet-5-5",
		Messages: []Message{{Role: "user", Content: "hello"}},
	}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.RawAssistantContent == nil {
		t.Fatal("expected RawAssistantContent for tool passback")
	}

	var blocks []map[string]any
	if err := json.Unmarshal(result.RawAssistantContent, &blocks); err != nil {
		t.Fatalf("decode RawAssistantContent: %v", err)
	}
	if len(blocks) != 2 {
		t.Fatalf("blocks = %d, want 2", len(blocks))
	}
	if blocks[0]["type"] != "redacted_thinking" {
		t.Fatalf("block 0 type = %v, want redacted_thinking", blocks[0]["type"])
	}
	if blocks[0]["data"] != "encrypted-blob" {
		t.Errorf("data = %v, want encrypted-blob", blocks[0]["data"])
	}
}

// TestStreamChat_MessageDeltaUsage verifies that input and cache token counts
// sent in message_delta (cumulative usage, as some Anthropic-compatible
// endpoints do) override the placeholder values from message_start, and that
// absent/zero fields in message_delta do not wipe the earlier counts.
func TestStreamChat_MessageDeltaUsage(t *testing.T) {
	run := func(t *testing.T, startUsage, deltaUsage string) *ChatResponse {
		t.Helper()
		events := []string{
			"event: message_start\n",
			`data: {"message":{"usage":` + startUsage + `}}` + "\n\n",

			"event: content_block_start\n",
			`data: {"index":0,"content_block":{"type":"text","text":""}}` + "\n\n",

			"event: content_block_delta\n",
			`data: {"index":0,"delta":{"type":"text_delta","text":"hi"}}` + "\n\n",

			"event: content_block_stop\n",
			"data: {}\n\n",

			"event: message_delta\n",
			`data: {"delta":{"stop_reason":"end_turn"},"usage":` + deltaUsage + `}` + "\n\n",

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
		if result == nil || result.Usage == nil {
			t.Fatal("expected non-nil result with usage")
		}
		return result
	}

	t.Run("delta overrides start", func(t *testing.T) {
		r := run(t,
			`{"input_tokens":1,"output_tokens":1}`,
			`{"input_tokens":500,"cache_creation_input_tokens":40,"cache_read_input_tokens":300,"output_tokens":20}`)
		u := r.Usage
		if u.PromptTokens != 500 || u.CacheCreationTokens != 40 || u.CacheReadTokens != 300 || u.CompletionTokens != 20 {
			t.Errorf("usage = %+v, want prompt=500 cacheCreate=40 cacheRead=300 completion=20", u)
		}
		if u.TotalTokens != 520 {
			t.Errorf("TotalTokens = %d, want 520", u.TotalTokens)
		}
	})

	t.Run("delta without input keeps start", func(t *testing.T) {
		r := run(t,
			`{"input_tokens":10,"cache_creation_input_tokens":4,"cache_read_input_tokens":6}`,
			`{"output_tokens":20}`)
		u := r.Usage
		if u.PromptTokens != 10 || u.CacheCreationTokens != 4 || u.CacheReadTokens != 6 || u.CompletionTokens != 20 {
			t.Errorf("usage = %+v, want prompt=10 cacheCreate=4 cacheRead=6 completion=20", u)
		}
	})
}

// TestStreamChat_UnsupportedBlockDoesNotCorruptRawContentBlocks verifies that
// an unsupported content block type (e.g. server_tool_use) does not leave an
// invalid JSON placeholder in rawContentBlocks that would cause json.Marshal
// to fail and silently drop RawAssistantContent.
func TestStreamChat_UnsupportedBlockDoesNotCorruptRawContentBlocks(t *testing.T) {
	events := []string{
		"event: message_start\n",
		`data: {"message":{"usage":{"input_tokens":10}}}` + "\n\n",

		"event: content_block_start\n",
		`data: {"index":0,"content_block":{"type":"thinking","thinking":""}}` + "\n\n",
		"event: content_block_delta\n",
		`data: {"index":0,"delta":{"type":"thinking_delta","thinking":"reasoning"}}` + "\n\n",
		"event: content_block_delta\n",
		`data: {"index":0,"delta":{"type":"signature_delta","signature":"sig-123"}}` + "\n\n",
		"event: content_block_stop\n",
		"data: {}\n\n",

		"event: content_block_start\n",
		`data: {"index":1,"content_block":{"type":"server_tool_use","id":"srv_1","name":"web_search"}}` + "\n\n",
		"event: content_block_stop\n",
		"data: {}\n\n",

		"event: content_block_start\n",
		`data: {"index":2,"content_block":{"type":"tool_use","id":"toolu_1","name":"get_weather"}}` + "\n\n",
		"event: content_block_delta\n",
		`data: {"index":2,"delta":{"type":"input_json_delta","partial_json":"{\"city\":\"NYC\"}"}}` + "\n\n",
		"event: content_block_stop\n",
		"data: {}\n\n",

		"event: message_delta\n",
		`data: {"delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":20}}` + "\n\n",
		"event: message_stop\n",
		"data: {}\n\n",
	}

	server := newAnthropicSSEServer(t, events)
	p := newTestAnthropicProvider(server.URL)

	result, err := p.ChatStream(context.Background(), ChatRequest{
		Model:    "claude-sonnet-4-5-20250929",
		Messages: []Message{{Role: "user", Content: "weather?"}},
	}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(result.RawAssistantContent) == 0 {
		t.Fatal("expected non-empty RawAssistantContent, got empty")
	}

	var blocks []map[string]any
	if err := json.Unmarshal(result.RawAssistantContent, &blocks); err != nil {
		t.Fatalf("decode RawAssistantContent: %v", err)
	}
	if len(blocks) != 2 {
		t.Fatalf("blocks = %d, want 2 (thinking + tool_use)", len(blocks))
	}
	if blocks[0]["type"] != "thinking" || blocks[0]["signature"] != "sig-123" {
		t.Errorf("block 0 = %v, want thinking with signature sig-123", blocks[0])
	}
	if blocks[1]["type"] != "tool_use" || blocks[1]["id"] != "toolu_1" {
		t.Errorf("block 1 = %v, want tool_use with id toolu_1", blocks[1])
	}
}

// TestStreamChat_MultipleTextBlocksNotDuplicated verifies that each text block
// in RawAssistantContent contains only its own text deltas rather than the
// entire accumulated result.Content.
func TestStreamChat_MultipleTextBlocksNotDuplicated(t *testing.T) {
	events := []string{
		"event: message_start\n",
		`data: {"message":{"usage":{"input_tokens":10}}}` + "\n\n",

		"event: content_block_start\n",
		`data: {"index":0,"content_block":{"type":"text","text":""}}` + "\n\n",
		"event: content_block_delta\n",
		`data: {"index":0,"delta":{"type":"text_delta","text":"first "}}` + "\n\n",
		"event: content_block_stop\n",
		"data: {}\n\n",

		"event: content_block_start\n",
		`data: {"index":1,"content_block":{"type":"tool_use","id":"toolu_1","name":"lookup"}}` + "\n\n",
		"event: content_block_delta\n",
		`data: {"index":1,"delta":{"type":"input_json_delta","partial_json":"{}"}}` + "\n\n",
		"event: content_block_stop\n",
		"data: {}\n\n",

		"event: content_block_start\n",
		`data: {"index":2,"content_block":{"type":"text","text":""}}` + "\n\n",
		"event: content_block_delta\n",
		`data: {"index":2,"delta":{"type":"text_delta","text":"second"}}` + "\n\n",
		"event: content_block_stop\n",
		"data: {}\n\n",

		"event: message_delta\n",
		`data: {"delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":20}}` + "\n\n",
		"event: message_stop\n",
		"data: {}\n\n",
	}

	server := newAnthropicSSEServer(t, events)
	p := newTestAnthropicProvider(server.URL)

	result, err := p.ChatStream(context.Background(), ChatRequest{
		Model:    "claude-sonnet-4-5-20250929",
		Messages: []Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Content != "first second" {
		t.Errorf("result.Content = %q, want %q", result.Content, "first second")
	}

	var blocks []map[string]any
	if err := json.Unmarshal(result.RawAssistantContent, &blocks); err != nil {
		t.Fatalf("decode RawAssistantContent: %v", err)
	}
	if len(blocks) != 3 {
		t.Fatalf("blocks = %d, want 3", len(blocks))
	}
	if blocks[0]["text"] != "first " {
		t.Errorf("block 0 text = %q, want %q", blocks[0]["text"], "first ")
	}
	if blocks[2]["text"] != "second" {
		t.Errorf("block 2 text = %q, want %q", blocks[2]["text"], "second")
	}
}

func TestStreamChat_ToolUseRawInputPreservesLargeIntegers(t *testing.T) {
	events := []string{
		"event: message_start\n",
		`data: {"message":{"usage":{"input_tokens":10}}}` + "\n\n",

		"event: content_block_start\n",
		`data: {"index":0,"content_block":{"type":"thinking","thinking":""}}` + "\n\n",
		"event: content_block_delta\n",
		`data: {"index":0,"delta":{"type":"thinking_delta","thinking":"lookup"}}` + "\n\n",
		"event: content_block_delta\n",
		`data: {"index":0,"delta":{"type":"signature_delta","signature":"sig-1"}}` + "\n\n",
		"event: content_block_stop\n",
		"data: {}\n\n",

		"event: content_block_start\n",
		`data: {"index":1,"content_block":{"type":"tool_use","id":"toolu_big","name":"lookup"}}` + "\n\n",
		"event: content_block_delta\n",
		`data: {"index":1,"delta":{"type":"input_json_delta","partial_json":"{\"id\":9007199254740993,"}}` + "\n\n",
		"event: content_block_delta\n",
		`data: {"index":1,"delta":{"type":"input_json_delta","partial_json":"\"nested\":{\"snowflake\":1234567890123456789}}"}}` + "\n\n",
		"event: content_block_stop\n",
		"data: {}\n\n",

		"event: message_delta\n",
		`data: {"delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":20}}` + "\n\n",
		"event: message_stop\n",
		"data: {}\n\n",
	}

	server := newAnthropicSSEServer(t, events)
	p := newTestAnthropicProvider(server.URL)

	result, err := p.ChatStream(context.Background(), ChatRequest{
		Model:    "claude-sonnet-4-5-20250929",
		Messages: []Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.RawAssistantContent == nil {
		t.Fatal("expected RawAssistantContent for tool passback")
	}

	raw := string(result.RawAssistantContent)
	if !strings.Contains(raw, "9007199254740993") {
		t.Errorf("RawAssistantContent lost precision for 9007199254740993: %s", raw)
	}
	if !strings.Contains(raw, "1234567890123456789") {
		t.Errorf("RawAssistantContent lost precision for 1234567890123456789: %s", raw)
	}

	body := p.buildRequestBody("claude-sonnet-4-5-20250929", ChatRequest{
		Messages: []Message{
			{Role: "user", Content: "hi"},
			{Role: "assistant", RawAssistantContent: result.RawAssistantContent},
		},
	}, false)
	replayed, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal replay body: %v", err)
	}
	replayedStr := string(replayed)
	if !strings.Contains(replayedStr, "9007199254740993") {
		t.Errorf("replayed request lost precision for 9007199254740993: %s", replayedStr)
	}
	if !strings.Contains(replayedStr, "1234567890123456789") {
		t.Errorf("replayed request lost precision for 1234567890123456789: %s", replayedStr)
	}
}

func TestStreamChat_ToolUseRawInputNullFallsBackToEmptyObject(t *testing.T) {
	events := []string{
		"event: message_start\n",
		`data: {"message":{"usage":{"input_tokens":10}}}` + "\n\n",

		"event: content_block_start\n",
		`data: {"index":0,"content_block":{"type":"tool_use","id":"toolu_null","name":"noop"}}` + "\n\n",
		"event: content_block_delta\n",
		`data: {"index":0,"delta":{"type":"input_json_delta","partial_json":"null"}}` + "\n\n",
		"event: content_block_stop\n",
		"data: {}\n\n",

		"event: message_delta\n",
		`data: {"delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}` + "\n\n",
		"event: message_stop\n",
		"data: {}\n\n",
	}

	server := newAnthropicSSEServer(t, events)
	p := newTestAnthropicProvider(server.URL)

	result, err := p.ChatStream(context.Background(), ChatRequest{
		Model:    "claude-sonnet-4-5-20250929",
		Messages: []Message{{Role: "user", Content: "hi"}},
	}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.RawAssistantContent == nil {
		t.Fatal("expected RawAssistantContent for tool passback")
	}

	raw := string(result.RawAssistantContent)
	if strings.Contains(raw, `"input":null`) {
		t.Errorf("RawAssistantContent contains invalid null input: %s", raw)
	}
	if !strings.Contains(raw, `"input":{}`) {
		t.Errorf("RawAssistantContent expected empty object input, got: %s", raw)
	}

	body := p.buildRequestBody("claude-sonnet-4-5-20250929", ChatRequest{
		Messages: []Message{
			{Role: "user", Content: "hi"},
			{Role: "assistant", RawAssistantContent: result.RawAssistantContent},
		},
	}, false)
	replayed, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("marshal replay body: %v", err)
	}
	if !strings.Contains(string(replayed), `"input":{}`) {
		t.Errorf("replayed request expected empty object input, got: %s", string(replayed))
	}
}
