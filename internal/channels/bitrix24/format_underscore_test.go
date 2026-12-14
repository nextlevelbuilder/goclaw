package bitrix24

import "testing"

func TestDoubleUnderscoreInsideWords(t *testing.T) {
	tests := []struct{ input, want string }{
		{"set APP__DB__HOST first", "set APP__DB__HOST first"},
		{"módulo__año__fin", "módulo__año__fin"},
		{"__bold__ text", "[b]bold[/b] text"},
		{"(__bold__), ok", "([b]bold[/b]), ok"},
		{"__set APP__DB__HOST now__", "[b]set APP__DB__HOST now[/b]"},
		{"APP__HOST and __bold__", "APP__HOST and [b]bold[/b]"},
	}
	for _, tt := range tests {
		if got := markdownToBitrixBBCode(tt.input); got != tt.want {
			t.Errorf("markdownToBitrixBBCode(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}
