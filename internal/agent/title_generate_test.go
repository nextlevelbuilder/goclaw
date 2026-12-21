package agent

import (
	"context"
	"strings"
	"testing"
)

func TestGenerateTitle_DropsThinkBlock(t *testing.T) {
	// Longer than the 100 runes a title can have.
	thinking := "<think>" + strings.Repeat("The user asks about a server. ", 10) + "</think>\n"
	p := &stubProvider{response: thinking + `"Go HTTP Server Setup"`}
	title := GenerateTitle(context.Background(), p, "gpt-4o", "How do I set up a Go HTTP server?")
	if title != "Go HTTP Server Setup" {
		t.Errorf("got %q, want %q", title, "Go HTTP Server Setup")
	}
}
