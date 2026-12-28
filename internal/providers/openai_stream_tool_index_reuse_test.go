package providers

import (
	"context"
	"testing"
)

// TestChatStream_ParallelToolCallsSharingIndex covers OpenAI-compatible
// servers that send every parallel call with index 0 and tell them apart only
// by id. Merging them concatenates the argument fragments into invalid JSON.
// The repeated id on a later fragment must still extend the same call.
func TestChatStream_ParallelToolCallsSharingIndex(t *testing.T) {
	t.Parallel()

	chunks := []string{
		`data: {"choices":[{"index":0,"delta":{"role":"assistant","tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"first","arguments":"{\"n\":"}}]}}]}` + "\n\n",
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"arguments":"1}"}}]}}]}` + "\n\n",
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_b","type":"function","function":{"name":"second","arguments":""}}]}}]}` + "\n\n",
		`data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"n\":2}"}}]}}]}` + "\n\n",
		`data: {"choices":[{"index":0,"finish_reason":"tool_calls","delta":{}}]}` + "\n\n",
		"data: [DONE]\n\n",
	}

	server := newOpenAISSEServer(t, chunks)
	p := newTestOpenAIProvider(server.URL)
	result, err := p.ChatStream(context.Background(), ChatRequest{
		Model:    "gpt-4",
		Messages: []Message{{Role: "user", Content: "run the tools"}},
	}, nil)
	if err != nil {
		t.Fatalf("ChatStream: %v", err)
	}

	if len(result.ToolCalls) != 2 {
		t.Fatalf("got %d tool calls, want 2 (%v)", len(result.ToolCalls), namesOf(result.ToolCalls))
	}
	for i, want := range []struct {
		id, name string
		n        float64
	}{{"call_a", "first", 1}, {"call_b", "second", 2}} {
		got := result.ToolCalls[i]
		if got.ID != want.id || got.Name != want.name || got.ParseError != "" || got.Arguments["n"] != want.n {
			t.Errorf("ToolCalls[%d] = id %q name %q args %v parseError %q, want id %q name %q n %v",
				i, got.ID, got.Name, got.Arguments, got.ParseError, want.id, want.name, want.n)
		}
	}
}

// A gateway may reuse index 0 even when it interleaves two calls. The
// continuation's id identifies which call owns the next argument fragment.
func TestChatStream_InterleavedToolCallsSharingIndex(t *testing.T) {
	t.Parallel()

	server := newOpenAISSEServer(t, []string{
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"name":"lookup","arguments":"{\"city\":"}}]}}]}` + "\n\n",
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_b","function":{"name":"lookup","arguments":"{\"city\":"}}]}}]}` + "\n\n",
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_a","function":{"arguments":"\"Hanoi\"}"}}]}}]}` + "\n\n",
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_b","function":{"arguments":"\"Paris\"}"}}]}}]}` + "\n\n",
		`data: {"choices":[{"finish_reason":"tool_calls","delta":{}}]}` + "\n\n",
		"data: [DONE]\n\n",
	})
	p := newTestOpenAIProvider(server.URL)
	result, err := p.ChatStream(t.Context(), ChatRequest{
		Messages: []Message{{Role: "user", Content: "Look up Hanoi and Paris"}},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(result.ToolCalls) != 2 {
		t.Fatalf("got %d tool calls, want 2", len(result.ToolCalls))
	}
	for i, want := range []struct{ id, city string }{{"call_a", "Hanoi"}, {"call_b", "Paris"}} {
		got := result.ToolCalls[i]
		if got.ID != want.id || got.ParseError != "" || got.Arguments["city"] != want.city {
			t.Errorf("call %d = %+v, want %s for %s", i, got, want.id, want.city)
		}
	}
}
