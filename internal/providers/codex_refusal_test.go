package providers

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const codexRefusalItem = `{"id":"msg_1","type":"message","role":"assistant","content":[{"type":"refusal","refusal":"I cannot help with that."}]}`

func TestCodexChatStream_Refusal(t *testing.T) {
	completed := `{"type":"response.completed","response":{"status":"completed","output":[]}}`
	tests := []struct {
		name   string
		events []string
	}{
		{
			name: "refusal deltas followed by done events",
			events: []string{
				`{"type":"response.refusal.delta","item_id":"msg_1","delta":"I cannot "}`,
				`{"type":"response.refusal.delta","item_id":"msg_1","delta":"help with that."}`,
				`{"type":"response.refusal.done","item_id":"msg_1","refusal":"I cannot help with that."}`,
				`{"type":"response.content_part.done","item_id":"msg_1","part":{"type":"refusal","refusal":"I cannot help with that."}}`,
				`{"type":"response.output_item.done","item":` + codexRefusalItem + `}`,
				completed,
			},
		},
		{
			name: "refusal.done only",
			events: []string{
				`{"type":"response.refusal.done","item_id":"msg_1","refusal":"I cannot help with that."}`,
				completed,
			},
		},
		{
			name: "content_part.done only",
			events: []string{
				`{"type":"response.content_part.done","item_id":"msg_1","part":{"type":"refusal","refusal":"I cannot help with that."}}`,
				completed,
			},
		},
		{
			name: "output_item.done only",
			events: []string{
				`{"type":"response.output_item.done","item":` + codexRefusalItem + `}`,
				completed,
			},
		},
		{
			name: "response.completed only",
			events: []string{
				`{"type":"response.completed","response":{"status":"completed","output":[` + codexRefusalItem + `]}}`,
			},
		},
	}

	const want = "I cannot help with that."
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				for _, e := range tt.events {
					fmt.Fprintf(w, "data: %s\n\n", e)
				}
			}))
			defer srv.Close()

			p := NewCodexProvider("test-codex", &staticTokenSource{token: "test-token"}, srv.URL, "gpt-5.3-codex")
			var streamed strings.Builder
			resp, err := p.ChatStream(context.Background(), ChatRequest{
				Messages: []Message{{Role: "user", Content: "hi"}},
			}, func(c StreamChunk) { streamed.WriteString(c.Content) })
			if err != nil {
				t.Fatalf("ChatStream() error = %v", err)
			}
			if resp.Content != want {
				t.Errorf("Content = %q, want %q", resp.Content, want)
			}
			if streamed.String() != want {
				t.Errorf("streamed = %q, want %q", streamed.String(), want)
			}
		})
	}
}

func TestCodexAdapter_Refusal(t *testing.T) {
	a := &CodexAdapter{}

	resp, err := a.FromResponse([]byte(`{"status":"completed","output":[` + codexRefusalItem + `]}`))
	if err != nil {
		t.Fatalf("FromResponse() error = %v", err)
	}
	if resp.Content != "I cannot help with that." {
		t.Errorf("FromResponse() Content = %q", resp.Content)
	}

	chunk, err := a.FromStreamChunk([]byte(`{"type":"response.refusal.delta","delta":"I cannot "}`))
	if err != nil {
		t.Fatalf("FromStreamChunk() error = %v", err)
	}
	if chunk == nil || chunk.Content != "I cannot " {
		t.Errorf("FromStreamChunk() = %+v, want refusal delta as content", chunk)
	}
}
