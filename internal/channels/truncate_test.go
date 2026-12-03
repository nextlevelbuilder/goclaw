package channels

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncate_KeepsRuneBoundary(t *testing.T) {
	// Each "é" is two bytes, so a cut at byte 5 lands inside the third rune.
	got := Truncate("ééééé", 5)
	if !utf8.ValidString(got) {
		t.Fatalf("Truncate returned invalid UTF-8: %q", got)
	}
	if want := "éé..."; got != want {
		t.Fatalf("Truncate = %q, want %q", got, want)
	}
}

func TestTruncate_ASCIIAndShort(t *testing.T) {
	if got := Truncate("hello", 5); got != "hello" {
		t.Fatalf("short string changed: %q", got)
	}
	if got := Truncate("hello world", 5); got != "hello..." {
		t.Fatalf("Truncate = %q, want %q", got, "hello...")
	}
	if got := Truncate(strings.Repeat("日", 4), 7); got != "日日..." {
		t.Fatalf("Truncate = %q, want %q", got, "日日...")
	}
}
