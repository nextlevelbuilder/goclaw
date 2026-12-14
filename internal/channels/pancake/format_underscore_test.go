package pancake

import "testing"

func TestDoubleUnderscoreInsideWords(t *testing.T) {
	tests := []struct{ input, want string }{
		{"set APP__DB__HOST first", "set APP__DB__HOST first"},
		{"módulo__año__fin", "módulo__año__fin"},
		{"__bold__ text", "_bold_ text"},
		{"(__bold__), ok", "(_bold_), ok"},
		{"__set APP__DB__HOST now__", "_set APP__DB__HOST now_"},
		{"APP__HOST and __bold__", "APP__HOST and _bold_"},
	}
	for _, tt := range tests {
		if got := formatForWhatsApp(tt.input); got != tt.want {
			t.Errorf("formatForWhatsApp(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}
