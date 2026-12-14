package slack

import "testing"

func TestDoubleUnderscoreInsideWords(t *testing.T) {
	tests := []struct{ input, want string }{
		{"set APP__DB__HOST first", "set APP__DB__HOST first"},
		{"módulo__año__fin", "módulo__año__fin"},
		{"__bold__ text", "*bold* text"},
		{"(__bold__), ok", "(*bold*), ok"},
		{"__set APP__DB__HOST now__", "*set APP__DB__HOST now*"},
		{"APP__HOST and __bold__", "APP__HOST and *bold*"},
	}
	for _, tt := range tests {
		if got := markdownToSlackMrkdwn(tt.input); got != tt.want {
			t.Errorf("markdownToSlackMrkdwn(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}
