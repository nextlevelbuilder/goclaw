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
	return replaceUnderscoreSpans(text, "__", open, close)
}

// ReplaceUnderscoreItalic does the same for _italic_ spans, so max_retry_count
// and links such as /p/red_shoe_42 stay intact. Replace __bold__ first.
func ReplaceUnderscoreItalic(text, open, close string) string {
	return replaceUnderscoreSpans(text, "_", open, close)
}

func replaceUnderscoreSpans(text, delim, open, close string) string {
	var b strings.Builder
	last := 0
	n := len(delim)
	for i := 0; i+n <= len(text); i++ {
		if text[i:i+n] != delim || endsInWordRune(strings.TrimRight(text[:i], "_")) {
			continue
		}
		// The content is at least one byte and does not span lines.
		for j := i + n + 1; j+n <= len(text) && text[j-1] != '\n'; j++ {
			if text[j:j+n] != delim || startsWithWordRune(strings.TrimLeft(text[j+n:], "_")) {
				continue
			}
			b.WriteString(text[last:i])
			b.WriteString(open)
			b.WriteString(text[i+n : j])
			b.WriteString(close)
			last = j + n
			i = j + n - 1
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
