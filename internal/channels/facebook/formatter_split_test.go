package facebook

import (
	"strings"
	"testing"
)

func TestSplitMessageMultibyteBoundaries(t *testing.T) {
	head := strings.Repeat("ắ", 1200)
	tail := strings.Repeat("b", 1500)
	for name, sep := range map[string]string{
		"paragraph": "\n\n",
		"sentence":  ". ",
		"newline":   "\n",
	} {
		t.Run(name, func(t *testing.T) {
			parts := splitMessage(head+sep+tail, messengerMaxChars)
			want := []string{strings.TrimSpace(head + strings.TrimSpace(sep)), tail}
			if len(parts) != len(want) {
				t.Fatalf("got %d parts, want %d", len(parts), len(want))
			}
			for i := range want {
				if parts[i] != want[i] {
					t.Errorf("part %d: got %d runes, want %d", i, len([]rune(parts[i])), len([]rune(want[i])))
				}
			}
		})
	}
}

// A boundary in the first half (counted in characters) is not used, even when
// its byte offset is past half of the limit.
func TestSplitMessageMultibyteEarlyBoundary(t *testing.T) {
	text := strings.Repeat("中", 500) + "\n\n" + strings.Repeat("文", 2000)
	parts := splitMessage(text, messengerMaxChars)
	if len(parts) != 2 {
		t.Fatalf("got %d parts, want 2", len(parts))
	}
	if got := len([]rune(parts[0])); got != messengerMaxChars {
		t.Errorf("first part: got %d runes, want %d", got, messengerMaxChars)
	}
}
