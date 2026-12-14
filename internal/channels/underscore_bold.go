package channels

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// ReplaceUnderscoreBold rewrites Markdown __bold__ spans as open+text+close.
// Like CommonMark, an underscore run inside a word neither opens nor closes a
// span, so identifiers such as APP__DB__HOST stay intact.
func ReplaceUnderscoreBold(text, open, close string) string {
	var b strings.Builder
	last := 0
	for i := 0; i+1 < len(text); i++ {
		if text[i:i+2] != "__" || endsInWordRune(strings.TrimRight(text[:i], "_")) {
			continue
		}
		// The content is at least one byte and does not span lines.
		for j := i + 3; j+1 < len(text) && text[j-1] != '\n'; j++ {
			if text[j:j+2] != "__" || startsWithWordRune(strings.TrimLeft(text[j+2:], "_")) {
				continue
			}
			b.WriteString(text[last:i])
			b.WriteString(open)
			b.WriteString(text[i+2 : j])
			b.WriteString(close)
			last = j + 2
			i = j + 1
			break
		}
	}
	b.WriteString(text[last:])
	return b.String()
}

func endsInWordRune(s string) bool {
	r, _ := utf8.DecodeLastRuneInString(s)
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func startsWithWordRune(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}
