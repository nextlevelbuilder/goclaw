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

func TestPlainTextKeepsUnderscoresInsideWords(t *testing.T) {
	tests := []struct{ input, want string }{
		{"Order at https://shop.example/p/red_shoe_42", "Order at https://shop.example/p/red_shoe_42"},
		{"https://shop.example/?utm_source=fb&utm_medium=chat", "https://shop.example/?utm_source=fb&utm_medium=chat"},
		{"Code SALE_12_12 or APP__DB__HOST", "Code SALE_12_12 or APP__DB__HOST"},
		{"_italic_, __bold__ and ___both___", "italic, bold and both"},
		{"*italic*, **bold** and **_both_**", "italic, bold and both"},
	}
	for _, tt := range tests {
		for _, platform := range []string{"facebook", "zalo", "instagram", "line", "tiktok", "shopee"} {
			if got := FormatOutbound(tt.input, platform); got != tt.want {
				t.Errorf("FormatOutbound(%q, %q) = %q, want %q", tt.input, platform, got, tt.want)
			}
		}
	}
}
