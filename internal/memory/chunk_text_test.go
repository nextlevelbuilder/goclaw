package memory

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// A memory file whose body is one very long line (pasted minified JSON, a log
// line, a CJK paragraph without newlines) must not produce a chunk far above
// the limit: the chunks of a file are embedded in one request, so a single
// oversized chunk exceeds the provider's input-token limit and no chunk of the
// file gets a vector.
func TestChunkTextSplitsOversizedLine(t *testing.T) {
	cases := map[string]string{
		"words":     strings.Repeat("alpha beta gamma ", 6000),
		"no spaces": strings.Repeat("x", 100000),
		"cjk":       strings.Repeat("记忆检索测试", 8000),
		"arabic":    strings.Repeat("الذاكرة ", 8000),
	}
	const maxLen = 1000
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			chunks := ChunkText("# notes\n"+text+"\ntail line", maxLen, 100)
			var joined strings.Builder
			for _, c := range chunks {
				if len(c.Text) > 2*maxLen {
					t.Fatalf("chunk of %d bytes exceeds 2x limit %d", len(c.Text), maxLen)
				}
				if !utf8.ValidString(c.Text) {
					t.Fatalf("chunk split inside a rune: %q", c.Text[:20])
				}
				joined.WriteString(c.Text)
			}
			if got, want := strings.Count(joined.String(), "tail line"), 1; got != want {
				t.Fatalf("tail line count = %d, want %d", got, want)
			}
			last := chunks[len(chunks)-1]
			if !strings.HasSuffix(last.Text, "tail line") || last.EndLine != 3 {
				t.Fatalf("last chunk = %+v", last)
			}
			// Chunks of the long line all point back to line 2.
			for _, c := range chunks[1 : len(chunks)-1] {
				if c.StartLine > 2 || c.EndLine < 2 {
					t.Fatalf("chunk lines %d-%d do not cover line 2", c.StartLine, c.EndLine)
				}
			}
		})
	}
}

// Text already in the chunk is flushed before a long line is split, so a piece
// of the line is never appended to an almost full chunk.
func TestChunkTextFlushesBeforeSplittingLongLine(t *testing.T) {
	const maxLen = 1000
	long := strings.Repeat("alpha beta gamma ", 600)
	cases := map[string]string{
		"intro within overlap": "short intro",
		"intro above overlap":  strings.TrimSpace(strings.Repeat("intro ", 150)),
	}
	for name, intro := range cases {
		t.Run(name, func(t *testing.T) {
			chunks := ChunkText(intro+"\n"+long, maxLen, 100)
			if chunks[0].Text != intro || chunks[0].EndLine != 1 {
				t.Fatalf("first chunk = %+v, want the intro alone", chunks[0])
			}
			for _, c := range chunks {
				if len(c.Text) > maxLen {
					t.Fatalf("chunk of %d bytes exceeds limit %d", len(c.Text), maxLen)
				}
			}
		})
	}
}

// A limit smaller than one rune still moves the cut forward by a whole rune,
// so ChunkText cannot loop forever on a tiny max_chunk_len.
func TestSplitLineAtTakesAtLeastOneRune(t *testing.T) {
	if got := splitLineAt("记忆检索", 2); got != len("记") {
		t.Fatalf("splitLineAt = %d, want %d", got, len("记"))
	}
	chunks := ChunkText("记忆检索", 2, 0)
	if len(chunks) != 4 {
		t.Fatalf("got %d chunks, want one per rune: %+v", len(chunks), chunks)
	}
	for _, c := range chunks {
		if utf8.RuneCountInString(c.Text) != 1 {
			t.Fatalf("chunk %q is not a single rune", c.Text)
		}
	}
}
