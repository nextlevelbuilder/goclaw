package telegram

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mymmrac/telego"
)

// Long reply bodies are cut to 500 bytes; the cut must not split a multi-byte rune.
func TestExtractReplyInfoTruncatesOnRuneBoundary(t *testing.T) {
	msg := &telego.Message{
		ReplyToMessage: &telego.Message{
			MessageID: 7,
			From:      &telego.User{ID: 1, FirstName: "A"},
			// 3 bytes per rune: 500 is not a multiple of 3.
			Text: strings.Repeat("世", 300),
		},
	}
	info := extractReplyInfo(msg, "bot")
	if info == nil {
		t.Fatal("expected reply info")
	}
	if !utf8.ValidString(info.Body) {
		t.Fatalf("reply body is not valid UTF-8 (ends %q)", info.Body[len(info.Body)-8:])
	}
	if !strings.HasSuffix(info.Body, "...") {
		t.Fatalf("expected truncation marker, got suffix %q", info.Body[len(info.Body)-8:])
	}
}
