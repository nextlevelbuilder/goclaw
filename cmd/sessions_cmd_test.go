package cmd

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTruncateStr_RuneBoundary(t *testing.T) {
	// 3-byte runes: the cut at max-3 bytes falls inside one of them.
	got := truncateStr("agent:"+strings.Repeat("ế", 20), 20)
	if !utf8.ValidString(got) {
		t.Fatalf("truncateStr produced invalid UTF-8: %q", got)
	}
	if len(got) > 20 {
		t.Fatalf("len = %d, want <= 20", len(got))
	}
}
