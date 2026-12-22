package providers

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOllamaBuildRequest_ThinkDefaultsToFalse verifies that when no
// provider-level thinking override is configured, buildRequest disables
// thinking by default (matches the OpenAI-compat Ollama path).
func TestOllamaBuildRequest_ThinkDefaultsToFalse(t *testing.T) {
	p := NewOllamaProvider("ollama", "http://localhost:11434", "llama3.3", nil, nil)
	req := ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}}
	ollamaReq := p.buildRequest(context.Background(), req, false)

	require.NotNil(t, ollamaReq.Think)
	value, ok := ollamaReq.Think.Value.(bool)
	require.True(t, ok, "expected Think.Value to be a bool")
	assert.False(t, value)
}

// TestOllamaBuildRequest_ForwardsImages verifies that base64 image
// attachments on user messages reach the native Ollama request as raw bytes.
func TestOllamaBuildRequest_ForwardsImages(t *testing.T) {
	p := NewOllamaProvider("ollama", "http://localhost:11434", "llava", nil, nil)
	req := ChatRequest{Messages: []Message{{
		Role:    "user",
		Content: "what is in this picture?",
		Images: []ImageContent{
			{MimeType: "image/png", Data: base64.StdEncoding.EncodeToString([]byte("png-bytes"))},
			{MimeType: "image/png", Data: "!!not-base64!!"},
		},
	}}}
	ollamaReq := p.buildRequest(context.Background(), req, false)

	require.Len(t, ollamaReq.Messages, 1)
	require.Len(t, ollamaReq.Messages[0].Images, 1)
	assert.Equal(t, []byte("png-bytes"), []byte(ollamaReq.Messages[0].Images[0]))
}

// TestOllamaBuildRequest_ThinkOverride verifies that WithThinkingEnabled
// correctly sets ollamaReq.Think for both true and false overrides.
func TestOllamaBuildRequest_ThinkOverride(t *testing.T) {
	trueVal := true
	falseVal := false

	cases := []struct {
		name     string
		override *bool
		want     bool
	}{
		{name: "override true enables thinking", override: &trueVal, want: true},
		{name: "override false disables thinking", override: &falseVal, want: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := NewOllamaProvider("ollama", "http://localhost:11434", "llama3.3", nil, nil).
				WithThinkingEnabled(tc.override)
			req := ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}}
			ollamaReq := p.buildRequest(context.Background(), req, false)

			require.NotNil(t, ollamaReq.Think)
			value, ok := ollamaReq.Think.Value.(bool)
			require.True(t, ok, "expected Think.Value to be a bool")
			assert.Equal(t, tc.want, value)
		})
	}
}

// TestOllamaThinkingEnabledAccessor verifies the WithThinkingEnabled /
// ThinkingEnabled getter/setter round-trip.
func TestOllamaThinkingEnabledAccessor(t *testing.T) {
	p := NewOllamaProvider("ollama", "http://localhost:11434", "llama3.3", nil, nil)
	assert.Nil(t, p.ThinkingEnabled())

	trueVal := true
	p.WithThinkingEnabled(&trueVal)
	require.NotNil(t, p.ThinkingEnabled())
	assert.True(t, *p.ThinkingEnabled())
}

// TestOllamaChatStream_ToolCallsBeforeDoneChunk verifies that tool calls are
// kept when Ollama emits them in an intermediate (done=false) chunk and sends
// a final done=true chunk with an empty message, which is how Ollama streams
// tool calls.
func TestOllamaChatStream_ToolCallsBeforeDoneChunk(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"model":"m","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_weather","arguments":{"city":"Paris"}}}]},"done":false}`+"\n")
		_, _ = io.WriteString(w, `{"model":"m","message":{"role":"assistant","content":""},"done":true,"done_reason":"stop","prompt_eval_count":3,"eval_count":5}`+"\n")
	}))
	defer srv.Close()

	numCtx := 4096
	p := NewOllamaProvider("ollama", srv.URL, "m", &numCtx, nil)
	resp, err := p.ChatStream(context.Background(),
		ChatRequest{Messages: []Message{{Role: "user", Content: "weather in Paris?"}}},
		func(StreamChunk) {})

	require.NoError(t, err)
	require.Len(t, resp.ToolCalls, 1)
	assert.Equal(t, "get_weather", resp.ToolCalls[0].Name)
	assert.Equal(t, "Paris", resp.ToolCalls[0].Arguments["city"])
	assert.Equal(t, "tool_calls", resp.FinishReason)
	assert.Empty(t, resp.Content)
	require.NotNil(t, resp.Usage)
	assert.Equal(t, 8, resp.Usage.TotalTokens)
}

func TestOllamaChatStream_ToolCallsOnlyInDoneChunk(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"model":"m","message":{"role":"assistant","content":""},"done":false}`+"\n")
		_, _ = io.WriteString(w, `{"model":"m","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_weather","arguments":{"city":"Paris"}}}]},"done":true,"done_reason":"stop"}`+"\n")
	}))
	defer srv.Close()

	numCtx := 4096
	p := NewOllamaProvider("ollama", srv.URL, "m", &numCtx, nil)
	resp, err := p.ChatStream(context.Background(),
		ChatRequest{Messages: []Message{{Role: "user", Content: "weather in Paris?"}}},
		func(StreamChunk) {})

	require.NoError(t, err)
	require.Len(t, resp.ToolCalls, 1)
	assert.Equal(t, "get_weather", resp.ToolCalls[0].Name)
	assert.Equal(t, "tool_calls", resp.FinishReason)
	assert.Empty(t, resp.Content)
}

func TestOllamaChatStream_ToolCallRepeatedInDoneChunkIsNotDuplicated(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		call := `"tool_calls":[{"function":{"name":"get_weather","arguments":{"city":"Paris"}}}]`
		_, _ = io.WriteString(w, `{"model":"m","message":{"role":"assistant","content":"",`+call+`},"done":false}`+"\n")
		_, _ = io.WriteString(w, `{"model":"m","message":{"role":"assistant","content":"",`+call+`},"done":true,"done_reason":"stop"}`+"\n")
	}))
	defer srv.Close()

	numCtx := 4096
	p := NewOllamaProvider("ollama", srv.URL, "m", &numCtx, nil)
	resp, err := p.ChatStream(context.Background(),
		ChatRequest{Messages: []Message{{Role: "user", Content: "weather in Paris?"}}},
		func(StreamChunk) {})

	require.NoError(t, err)
	require.Len(t, resp.ToolCalls, 1)
}

// TestOllamaBuildRequest_ToolSchemaPreserved verifies that buildRequest keeps
// enum/items/nested properties and accepts a []any "required" list (as produced
// by JSON-decoded MCP schemas), instead of only copying type and description.
func TestOllamaBuildRequest_ToolSchemaPreserved(t *testing.T) {
	p := NewOllamaProvider("ollama", "http://localhost:11434", "llama3.3", nil, nil)
	req := ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
		Tools: []ToolDefinition{{
			Type: "function",
			Function: &ToolFunctionSchema{
				Name: "t",
				Parameters: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"mode": map[string]any{"type": "string", "enum": []any{"a", "b"}},
						"tags": map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
						"opts": map[string]any{
							"type":       "object",
							"properties": map[string]any{"x": map[string]any{"type": "integer"}},
							"required":   []any{"x"},
						},
					},
					"required": []any{"mode"},
				},
			},
		}},
	}
	ollamaReq := p.buildRequest(context.Background(), req, false)
	require.Len(t, ollamaReq.Tools, 1)
	params := ollamaReq.Tools[0].Function.Parameters

	assert.Equal(t, []string{"mode"}, params.Required)

	mode, ok := params.Properties.Get("mode")
	require.True(t, ok)
	assert.Equal(t, []any{"a", "b"}, mode.Enum)

	tags, ok := params.Properties.Get("tags")
	require.True(t, ok)
	assert.NotNil(t, tags.Items)

	opts, ok := params.Properties.Get("opts")
	require.True(t, ok)
	require.NotNil(t, opts.Properties)
	_, ok = opts.Properties.Get("x")
	assert.True(t, ok)
	assert.Equal(t, []string{"x"}, opts.Required)
}

// A stream that breaks after output reached the caller must not be replayed,
// otherwise the already delivered text is emitted a second time.
func TestOllamaChatStream_NoRetryAfterChunkEmitted(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"model":"m","message":{"role":"assistant","content":"Hel"},"done":false}`+"\n")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler) // cut the connection mid-stream
	}))
	defer srv.Close()

	numCtx := 4096
	p := NewOllamaProvider("ollama", srv.URL, "m", &numCtx, nil)
	p.retryConfig = RetryConfig{Attempts: 3, MinDelay: time.Millisecond, MaxDelay: time.Millisecond}

	var got string
	_, err := p.ChatStream(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
		Options:  map[string]any{},
	}, func(c StreamChunk) { got += c.Content })

	require.Error(t, err)
	assert.Equal(t, int32(1), calls.Load(), "chat requests")
	assert.Equal(t, "Hel", got)
}

func TestOllamaProvider_WithAPIKeySendsBearerAuth(t *testing.T) {
	var showAuth, chatAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/show":
			showAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"model_info":{"llama.context_length":32768}}`)
		case "/api/chat":
			chatAuth = r.Header.Get("Authorization")
			w.Header().Set("Content-Type", "application/x-ndjson")
			_, _ = io.WriteString(w, `{"model":"m","message":{"role":"assistant","content":"ok"},"done":true}`+"\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	p := NewOllamaProvider("ollama-cloud", srv.URL, "m", nil, nil).WithAPIKey("ollama-secret-key")
	resp, err := p.Chat(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	require.NoError(t, err)
	assert.Equal(t, "ok", resp.Content)
	assert.Equal(t, "Bearer ollama-secret-key", showAuth, "/api/show Authorization header")
	assert.Equal(t, "Bearer ollama-secret-key", chatAuth, "/api/chat Authorization header")

	// Empty API key must not attach an Authorization header.
	showAuth, chatAuth = "", ""
	pNoKey := NewOllamaProvider("ollama", srv.URL, "m", nil, nil).WithAPIKey("")
	_, err = pNoKey.Chat(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
	})
	require.NoError(t, err)
	assert.Empty(t, showAuth, "/api/show should have no Authorization header without key")
	assert.Empty(t, chatAuth, "/api/chat should have no Authorization header without key")
}

// TestOllamaBuildRequest_ToolResultSetsToolName verifies that role="tool"
// messages populate ollamaapi.Message.ToolName from Message.ToolName or, when
// absent (e.g. legacy history), by resolving ToolCallID against prior assistant
// tool calls.
func TestOllamaBuildRequest_ToolResultSetsToolName(t *testing.T) {
	p := NewOllamaProvider("ollama", "http://localhost:11434", "llama3.3", nil, nil)
	req := ChatRequest{
		Messages: []Message{
			{Role: "user", Content: "check weather and time"},
			{
				Role: "assistant",
				ToolCalls: []ToolCall{
					{ID: "call_1", Name: "get_weather", Arguments: map[string]any{"city": "Paris"}},
					{ID: "call_2", Name: "stale_name", Arguments: map[string]any{}},
				},
			},
			// Fallback via ToolCallID when Message.ToolName is empty.
			{Role: "tool", ToolCallID: "call_1", Content: `{"temp":20}`},
			// Explicit Message.ToolName takes precedence over index.
			{Role: "tool", ToolCallID: "call_2", ToolName: "get_time", Content: `{"time":"12:00"}`},
			// Explicit Message.ToolName works even without a matching assistant tool_call.
			{Role: "tool", ToolCallID: "call_pruned", ToolName: "lookup", Content: "ok"},
		},
	}

	ollamaReq := p.buildRequest(context.Background(), req, false)
	require.Len(t, ollamaReq.Messages, 5)

	assert.Empty(t, ollamaReq.Messages[0].ToolName)
	assert.Empty(t, ollamaReq.Messages[1].ToolName)

	assert.Equal(t, "get_weather", ollamaReq.Messages[2].ToolName)
	assert.Equal(t, "call_1", ollamaReq.Messages[2].ToolCallID)

	assert.Equal(t, "get_time", ollamaReq.Messages[3].ToolName)
	assert.Equal(t, "call_2", ollamaReq.Messages[3].ToolCallID)

	assert.Equal(t, "lookup", ollamaReq.Messages[4].ToolName)
	assert.Equal(t, "call_pruned", ollamaReq.Messages[4].ToolCallID)
}

// A stream whose body closes cleanly without the final done=true chunk is a
// cut reply, not a finished one: it must surface as an error, not as "stop".
func TestOllamaChatStream_CutBeforeDoneChunk(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"model":"m","message":{"role":"assistant","content":"Hel"},"done":false}`+"\n")
	}))
	defer srv.Close()

	numCtx := 4096
	p := NewOllamaProvider("ollama", srv.URL, "m", &numCtx, nil)
	p.retryConfig = RetryConfig{Attempts: 3, MinDelay: time.Millisecond, MaxDelay: time.Millisecond}

	var got string
	resp, err := p.ChatStream(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
		Options:  map[string]any{},
	}, func(c StreamChunk) { got += c.Content })

	require.Error(t, err)
	assert.Contains(t, err.Error(), "before done")
	assert.Nil(t, resp)
	assert.Equal(t, "Hel", got)
	assert.Equal(t, int32(1), calls.Load(), "chat requests")
}

// TestOllamaChatStream_EOFBeforeDone verifies that a stream which ends cleanly
// without a done=true chunk is reported as an error, not as a complete reply.
func TestOllamaChatStream_EOFBeforeDone(t *testing.T) {
	cases := map[string]string{
		"empty body": "",
		"content":    `{"model":"m","message":{"role":"assistant","content":"partial"},"done":false}` + "\n",
		"tool call":  `{"model":"m","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_weather","arguments":{"city":"Paris"}}}]},"done":false}` + "\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/x-ndjson")
				_, _ = io.WriteString(w, body)
			}))
			defer srv.Close()

			numCtx := 4096
			p := NewOllamaProvider("ollama", srv.URL, "m", &numCtx, nil)
			resp, err := p.ChatStream(context.Background(),
				ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}},
				func(StreamChunk) {})

			require.ErrorContains(t, err, "stream ended before done")
			assert.Nil(t, resp)
		})
	}
}

// TestOllamaChat_EOFBeforeDone verifies that the non-streaming Chat path
// likewise reports a body that closes cleanly without a done=true chunk as
// an error, instead of masking it as a completed empty reply.
func TestOllamaChat_EOFBeforeDone(t *testing.T) {
	cases := map[string]string{
		"empty body": "",
		"content":    `{"model":"m","message":{"role":"assistant","content":"partial"},"done":false}` + "\n",
		"tool call":  `{"model":"m","message":{"role":"assistant","content":"","tool_calls":[{"function":{"name":"get_weather","arguments":{"city":"Paris"}}}]},"done":false}` + "\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/x-ndjson")
				_, _ = io.WriteString(w, body)
			}))
			defer srv.Close()

			numCtx := 4096
			p := NewOllamaProvider("ollama", srv.URL, "m", &numCtx, nil)
			resp, err := p.Chat(context.Background(),
				ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})

			require.ErrorContains(t, err, "ollama: chat: stream ended before done")
			assert.Nil(t, resp)
		})
	}
}

func TestOllamaProvider_StripThinking(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprintln(w, `{"model":"gemma4","message":{"role":"assistant","thinking":"secret reasoning"},"done":false}`)
		fmt.Fprintln(w, `{"model":"gemma4","message":{"role":"assistant","content":"hello"},"done":false}`)
		fmt.Fprintln(w, `{"model":"gemma4","message":{"role":"assistant","content":""},"done":true,"done_reason":"stop"}`)
	}))
	defer srv.Close()

	numCtx := 8192
	p := NewOllamaProvider("ollama", srv.URL, "gemma4", &numCtx, nil)
	req := ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
		Options:  map[string]any{OptStripThinking: true},
	}

	var streamed string
	resp, err := p.ChatStream(context.Background(), req, func(c StreamChunk) { streamed += c.Thinking })
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}
	if streamed != "" || resp.Thinking != "" {
		t.Errorf("thinking leaked: chunks=%q resp=%q", streamed, resp.Thinking)
	}
	if resp.Content != "hello" {
		t.Errorf("content = %q, want %q", resp.Content, "hello")
	}
}

func TestOllamaProvider_ChatStripThinking(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/x-ndjson")
		fmt.Fprintln(w, `{"model":"gemma4","message":{"role":"assistant","content":"hello","thinking":"secret reasoning"},"done":true,"done_reason":"stop"}`)
	}))
	defer srv.Close()

	numCtx := 8192
	p := NewOllamaProvider("ollama", srv.URL, "gemma4", &numCtx, nil)
	resp, err := p.Chat(context.Background(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "hi"}},
		Options:  map[string]any{OptStripThinking: true},
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if resp.Thinking != "" || resp.Content != "hello" {
		t.Errorf("thinking = %q, content = %q; want empty thinking and %q", resp.Thinking, resp.Content, "hello")
	}
}
