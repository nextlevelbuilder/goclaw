package telegram

import "testing"

func TestMarkdownToTelegramHTMLItalicWordBoundaries(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"plain italic", "_italic_", "<i>italic</i>"},
		{"italic in sentence", "this is _very_ important", "this is <i>very</i> important"},
		{"two italics", "_a_ and _b_", "<i>a</i> and <i>b</i>"},
		{"italic with punctuation", "(_note_), ok", "(<i>note</i>), ok"},
		{"snake_case identifiers", "set max_retry_count and api_key_name", "set max_retry_count and api_key_name"},
		{"two snake_case words", "use my_var or other_var", "use my_var or other_var"},
		{"file name", "open config_file_v2.yaml now", "open config_file_v2.yaml now"},
		{"italic next to snake_case", "_see_ the read_only flag", "<i>see</i> the read_only flag"},
		{"italic containing snake_case", "_set my_var now_", "<i>set my_var now</i>"},
		{"unclosed underscore", "_a b_c d", "_a b_c d"},
		{"lone underscore", "a _ b", "a _ b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := markdownToTelegramHTML(tt.input); got != tt.want {
				t.Errorf("markdownToTelegramHTML(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}
