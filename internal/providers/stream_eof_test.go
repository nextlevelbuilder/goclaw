package providers

import (
	"context"
	"strings"
	"testing"
)

func TestAnthropicChatStream_CutBeforeMessageStopWithoutStopReason(t *testing.T) {
	events := []string{
		"event: message_start\n",
		`data: {"type":"message_start","message":{"usage":{"input_tokens":5}}}` + "\n\n",
		"event: content_block_start\n",
		`data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n",
		"event: content_block_delta\n",
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}` + "\n\n",
	}
	server := newAnthropicSSEServer(t, events)
	p := newTestAnthropicProvider(server.URL)

	var content string
	sawDone := false
	resp, err := p.ChatStream(context.Background(),
		ChatRequest{Model: "claude-sonnet-4-5-20250929", Messages: []Message{{Role: "user", Content: "hi"}}},
		func(chunk StreamChunk) {
			content += chunk.Content
			if chunk.Done {
				sawDone = true
			}
		})
	if err == nil || !strings.Contains(err.Error(), "message_stop") {
		t.Fatalf("err = %v, want stream ended before message_stop", err)
	}
	if content != "Hel" {
		t.Fatalf("content = %q, want Hel", content)
	}
	if sawDone {
		t.Fatal("callback received Done on a cut stream")
	}
	if resp == nil || resp.FinishReason != "" {
		t.Fatalf("resp = %+v, want empty FinishReason on cut stream", resp)
	}
}

func TestAnthropicChatStream_StopReasonWithoutMessageStop(t *testing.T) {
	events := []string{
		"event: content_block_delta\n",
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}` + "\n\n",
		"event: message_delta\n",
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"}}` + "\n\n",
	}
	server := newAnthropicSSEServer(t, events)
	p := newTestAnthropicProvider(server.URL)

	resp, err := p.ChatStream(context.Background(),
		ChatRequest{Model: "claude-sonnet-4-5-20250929", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if resp.Content != "Hel" || resp.FinishReason != "stop" {
		t.Fatalf("resp = %+v, want content Hel finish_reason stop", resp)
	}
}

func TestAnthropicChatStream_MessageStopWithoutStopReason(t *testing.T) {
	events := []string{
		"event: content_block_delta\n",
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Hel"}}` + "\n\n",
		"event: message_stop\n",
		"data: {}\n\n",
	}
	server := newAnthropicSSEServer(t, events)
	p := newTestAnthropicProvider(server.URL)

	resp, err := p.ChatStream(context.Background(),
		ChatRequest{Model: "claude-sonnet-4-5-20250929", Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if resp.Content != "Hel" || resp.FinishReason != "stop" {
		t.Fatalf("resp = %+v, want content Hel finish_reason stop", resp)
	}
}

func TestCodexChatStream_CutBeforeCompleted(t *testing.T) {
	server := newSSEServer(`data: {"type":"response.output_text.delta","delta":"Hel"}` + "\n\n")
	defer server.Close()

	var content string
	sawDone := false
	p := NewCodexProvider("test", &staticTokenSource{token: "test"}, server.URL, "gpt-4o")
	resp, err := p.ChatStream(context.Background(),
		ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}},
		func(chunk StreamChunk) {
			content += chunk.Content
			if chunk.Done {
				sawDone = true
			}
		})
	if err == nil || !strings.Contains(err.Error(), "response.completed") {
		t.Fatalf("err = %v, want stream ended before response.completed", err)
	}
	if content != "Hel" {
		t.Fatalf("content = %q, want Hel", content)
	}
	if sawDone {
		t.Fatal("callback received Done on a cut stream")
	}
	if resp == nil || resp.FinishReason != "" {
		t.Fatalf("resp = %+v, want empty FinishReason on cut stream", resp)
	}
}

func TestCodexChatStream_CompletedWithoutDone(t *testing.T) {
	body := `data: {"type":"response.output_text.delta","delta":"Hel"}` + "\n\n" +
		`data: {"type":"response.completed","response":{"id":"resp-1","status":"completed"}}` + "\n\n"
	server := newSSEServer(body)
	defer server.Close()

	p := NewCodexProvider("test", &staticTokenSource{token: "test"}, server.URL, "gpt-4o")
	resp, err := p.ChatStream(context.Background(),
		ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if resp.Content != "Hel" || resp.FinishReason != "stop" {
		t.Fatalf("resp = %+v, want content Hel finish_reason stop", resp)
	}
}

func TestCodexChatStream_IncompleteWithoutDone(t *testing.T) {
	body := `data: {"type":"response.output_text.delta","delta":"Hel"}` + "\n\n" +
		`data: {"type":"response.incomplete","response":{"id":"resp-1","status":"incomplete"}}` + "\n\n"
	server := newSSEServer(body)
	defer server.Close()

	p := NewCodexProvider("test", &staticTokenSource{token: "test"}, server.URL, "gpt-4o")
	resp, err := p.ChatStream(context.Background(),
		ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if resp.Content != "Hel" || resp.FinishReason != "length" {
		t.Fatalf("resp = %+v, want content Hel finish_reason length", resp)
	}
}

func TestCodexChatStream_DoneWithoutCompleted(t *testing.T) {
	body := `data: {"type":"response.output_text.delta","delta":"Hel"}` + "\n\n" +
		"data: [DONE]\n\n"
	server := newSSEServer(body)
	defer server.Close()

	p := NewCodexProvider("test", &staticTokenSource{token: "test"}, server.URL, "gpt-4o")
	resp, err := p.ChatStream(context.Background(),
		ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}}, nil)
	if err != nil {
		t.Fatalf("err = %v, want nil", err)
	}
	if resp.Content != "Hel" || resp.FinishReason != "stop" {
		t.Fatalf("resp = %+v, want content Hel finish_reason stop", resp)
	}
}
