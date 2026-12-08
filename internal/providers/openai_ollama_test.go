package providers

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An OpenAI-compat provider detected as Ollama talks to /api/chat, so it has to
// read that API's NDJSON replies rather than OpenAI's.
func TestOpenAIProviderOllamaNativeResponses(t *testing.T) {
	var path string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		raw, _ := io.ReadAll(r.Body)
		body = nil
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "application/x-ndjson")
		_, _ = io.WriteString(w, `{"message":{"role":"assistant","content":"hola"},"done":true,"done_reason":"stop","prompt_eval_count":5,"eval_count":2}`+"\n")
	}))
	defer srv.Close()

	p := NewOpenAIProvider("ollama", "", srv.URL+"/v1", "qwen3").WithOllamaNumCtx(4096)
	req := ChatRequest{
		Messages: []Message{
			{Role: "user", Content: "hi"},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "c1", Name: "f", Arguments: map[string]any{"a": "b"}}}},
			{Role: "tool", ToolCallID: "c1", Content: "ok"},
		},
		Options: map[string]any{OptMaxTokens: 64},
	}
	check := func(t *testing.T, resp *ChatResponse) {
		t.Helper()
		assert.Equal(t, "/api/chat", path)
		assert.Equal(t, "hola", resp.Content)
		require.NotNil(t, resp.Usage)
		assert.Equal(t, 7, resp.Usage.TotalTokens)
		opts, _ := body["options"].(map[string]any)
		assert.EqualValues(t, 4096, opts["num_ctx"])
		assert.EqualValues(t, 64, opts["num_predict"])
		assert.Equal(t, false, body["think"])
	}

	t.Run("chat", func(t *testing.T) {
		resp, err := p.Chat(context.Background(), req)
		require.NoError(t, err)
		check(t, resp)
	})

	t.Run("stream", func(t *testing.T) {
		var chunks []StreamChunk
		resp, err := p.ChatStream(context.Background(), req, func(c StreamChunk) { chunks = append(chunks, c) })
		require.NoError(t, err)
		check(t, resp)
		assert.Equal(t, []StreamChunk{{Content: "hola"}, {Done: true}}, chunks)
	})
}
