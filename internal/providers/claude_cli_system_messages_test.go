package providers

import (
	"strings"
	"testing"
)

// Retry requests append a second system message after the user turn; the
// original system prompt must survive it for claude-cli and ACP.
func TestExtractFromMessages_KeepsAllSystemMessages(t *testing.T) {
	msgs := []Message{
		{Role: "system", Content: "You are the persona."},
		{Role: "user", Content: "hello"},
		{Role: "system", Content: ""},
		{Role: "system", Content: "Call the tool now."},
	}
	want := "You are the persona.\n\nCall the tool now."

	systemPrompt, userMsg, _ := extractFromMessages(msgs)
	if systemPrompt != want {
		t.Errorf("systemPrompt = %q, want %q", systemPrompt, want)
	}
	if userMsg != "hello" {
		t.Errorf("userMsg = %q, want %q", userMsg, "hello")
	}

	blocks := extractACPContent(ChatRequest{Messages: msgs})
	if len(blocks) != 1 || !strings.HasPrefix(blocks[0].Text, want+"\n\n") {
		t.Errorf("ACP blocks = %+v, want text starting with %q", blocks, want)
	}
}
