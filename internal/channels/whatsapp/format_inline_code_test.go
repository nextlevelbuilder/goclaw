package whatsapp

import "testing"

func TestMarkdownToWhatsAppKeepsInlineCodeLiteral(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"dunder method", "call `__init__` first", "call ```__init__``` first"},
		{"kwargs before bold", "use `**kwargs` for **named** args", "use ```**kwargs``` for *named* args"},
		{"strike markers", "the `~~` operator", "the ```~~``` operator"},
		{"link syntax", "type `[x](y)` literally", "type ```[x](y)``` literally"},
		{"plain inline code", "use `fmt.Println`", "use ```fmt.Println```"},
		{"bold outside code", "**bold** and `code`", "*bold* and ```code```"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := markdownToWhatsApp(tt.input); got != tt.want {
				t.Errorf("markdownToWhatsApp(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}
