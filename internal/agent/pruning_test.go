package agent

import (
	"cmp"
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/eventbus"
	"github.com/nextlevelbuilder/goclaw/internal/pipeline"
	"github.com/nextlevelbuilder/goclaw/internal/providers"
	"github.com/nextlevelbuilder/goclaw/internal/tokencount"
)

// ─── resolvePruningSettings ───────────────────────────────────────────────

func TestResolvePruningSettings_Defaults(t *testing.T) {
	s := resolvePruningSettings(nil)
	if s.keepLastAssistants != defaultKeepLastAssistants {
		t.Errorf("keepLastAssistants = %d, want %d", s.keepLastAssistants, defaultKeepLastAssistants)
	}
	if s.softTrimRatio != defaultSoftTrimRatio {
		t.Errorf("softTrimRatio = %v, want %v", s.softTrimRatio, defaultSoftTrimRatio)
	}
	if s.hardClearRatio != defaultHardClearRatio {
		t.Errorf("hardClearRatio = %v, want %v", s.hardClearRatio, defaultHardClearRatio)
	}
	if !s.hardClearEnabled {
		t.Error("hardClearEnabled should be true by default")
	}
	if s.hardClearPlaceholder != defaultHardClearPlaceholder {
		t.Errorf("placeholder = %q, want %q", s.hardClearPlaceholder, defaultHardClearPlaceholder)
	}
}

func TestResolvePruningSettings_CustomValues(t *testing.T) {
	enabled := false
	cfg := &config.ContextPruningConfig{
		KeepLastAssistants:   5,
		SoftTrimRatio:        0.4,
		HardClearRatio:       0.6,
		MinPrunableToolChars: 10000,
		SoftTrim: &config.ContextPruningSoftTrim{
			MaxChars:  2000,
			HeadChars: 800,
			TailChars: 800,
		},
		HardClear: &config.ContextPruningHardClear{
			Enabled:     &enabled,
			Placeholder: "[gone]",
		},
	}
	s := resolvePruningSettings(cfg)
	if s.keepLastAssistants != 5 {
		t.Errorf("keepLastAssistants = %d, want 5", s.keepLastAssistants)
	}
	if s.softTrimRatio != 0.4 {
		t.Errorf("softTrimRatio = %v, want 0.4", s.softTrimRatio)
	}
	if s.hardClearEnabled {
		t.Error("hardClearEnabled should be false")
	}
	if s.hardClearPlaceholder != "[gone]" {
		t.Errorf("placeholder = %q, want [gone]", s.hardClearPlaceholder)
	}
	if s.softTrimMaxChars != 2000 {
		t.Errorf("softTrimMaxChars = %d, want 2000", s.softTrimMaxChars)
	}
}

func TestResolvePruningSettings_InvalidRatiosIgnored(t *testing.T) {
	// Ratios out of (0,1] range should be ignored, defaults kept.
	cfg := &config.ContextPruningConfig{
		SoftTrimRatio:  1.5, // invalid
		HardClearRatio: 0,   // invalid (0 not > 0)
	}
	s := resolvePruningSettings(cfg)
	if s.softTrimRatio != defaultSoftTrimRatio {
		t.Errorf("invalid SoftTrimRatio should keep default, got %v", s.softTrimRatio)
	}
	if s.hardClearRatio != defaultHardClearRatio {
		t.Errorf("invalid HardClearRatio should keep default, got %v", s.hardClearRatio)
	}
}

// ─── findAssistantCutoff ──────────────────────────────────────────────────

func TestFindAssistantCutoff_FewerThanKeepLast(t *testing.T) {
	msgs := []providers.Message{
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "hello"},
	}
	// keepLast=3 but only 1 assistant → returns -1 (not enough to protect)
	idx := findAssistantCutoff(msgs, 3)
	if idx != -1 {
		t.Errorf("cutoff = %d, want -1", idx)
	}
}

func TestFindAssistantCutoff_ExactlyKeepLast(t *testing.T) {
	msgs := []providers.Message{
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "a1"},
		{Role: "user", Content: "next"},
		{Role: "assistant", Content: "a2"},
		{Role: "user", Content: "end"},
		{Role: "assistant", Content: "a3"},
	}
	// keepLast=3: protect all 3 assistant messages → cutoff at index of first assistant
	idx := findAssistantCutoff(msgs, 3)
	if idx != 1 {
		t.Errorf("cutoff = %d, want 1", idx)
	}
}

func TestFindAssistantCutoff_MoreThanKeepLast(t *testing.T) {
	// 5 assistants, keepLast=2 → cutoff at 3rd-from-last assistant
	msgs := []providers.Message{
		{Role: "assistant", Content: "a0"}, // idx 0
		{Role: "assistant", Content: "a1"}, // idx 1
		{Role: "assistant", Content: "a2"}, // idx 2
		{Role: "assistant", Content: "a3"}, // idx 3
		{Role: "assistant", Content: "a4"}, // idx 4
	}
	idx := findAssistantCutoff(msgs, 2)
	// 2nd from last = idx 3
	if idx != 3 {
		t.Errorf("cutoff = %d, want 3", idx)
	}
}

func TestFindAssistantCutoff_ZeroKeepLast(t *testing.T) {
	msgs := []providers.Message{{Role: "assistant", Content: "x"}}
	// keepLast=0 → return len(msgs) (protect nothing)
	idx := findAssistantCutoff(msgs, 0)
	if idx != len(msgs) {
		t.Errorf("cutoff = %d, want %d", idx, len(msgs))
	}
}

// ─── takeHead / takeTail ──────────────────────────────────────────────────

func TestTakeHead(t *testing.T) {
	cases := []struct {
		input string
		n     int
		want  string
	}{
		{"hello", 3, "hel"},
		{"hello", 10, "hello"},
		{"hello", 0, ""},
		{"αβγδε", 3, "αβγ"}, // unicode
	}
	for _, c := range cases {
		got := takeHead(c.input, c.n)
		if got != c.want {
			t.Errorf("takeHead(%q, %d) = %q, want %q", c.input, c.n, got, c.want)
		}
	}
}

func TestTakeTail(t *testing.T) {
	cases := []struct {
		input string
		n     int
		want  string
	}{
		{"hello", 3, "llo"},
		{"hello", 10, "hello"},
		{"hello", 0, ""},
		{"αβγδε", 2, "δε"}, // unicode
	}
	for _, c := range cases {
		got := takeTail(c.input, c.n)
		if got != c.want {
			t.Errorf("takeTail(%q, %d) = %q, want %q", c.input, c.n, got, c.want)
		}
	}
}

// ─── estimateMessageChars ─────────────────────────────────────────────────

func TestEstimateMessageChars(t *testing.T) {
	m := providers.Message{Content: "αβγ"} // 3 runes, 6 bytes
	if got := estimateMessageChars(m); got != 3 {
		t.Errorf("estimateMessageChars = %d, want 3", got)
	}
}

// ─── pruneContextMessages — mode off ────────────────────────────────────

func TestPruneContextMessages_ModeOff_ReturnsOriginal(t *testing.T) {
	msgs := []providers.Message{
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "hello"},
	}
	cfg := &config.ContextPruningConfig{Mode: "off"}
	got := pruneContextMessages(msgs, 100000, cfg, nil, "", nil)
	if len(got) != len(msgs) {
		t.Error("mode=off should return original slice")
	}
}

func TestPruneContextMessages_ZeroWindow_ReturnsOriginal(t *testing.T) {
	msgs := []providers.Message{{Role: "user", Content: "hi"}}
	got := pruneContextMessages(msgs, 0, nil, nil, "", nil)
	if len(got) != len(msgs) {
		t.Error("zero context window should return original")
	}
}

func TestPruneContextMessages_SmallContext_NoChange(t *testing.T) {
	// Total content << softTrimRatio → no pruning.
	msgs := []providers.Message{
		{Role: "user", Content: "short"},
		{Role: "assistant", Content: "reply", ToolCalls: nil},
		{Role: "user", Content: "another"},
		{Role: "assistant", Content: "done"},
	}
	// Very large window → ratio tiny → nothing pruned.
	got := pruneContextMessages(msgs, 1_000_000, nil, nil, "", nil)
	if len(got) != len(msgs) {
		t.Errorf("small context: len=%d, want %d", len(got), len(msgs))
	}
}

func TestPruneContextMessages_SoftTrim_LongToolResult(t *testing.T) {
	// Build scenario: 4 assistant messages (so keepLast=3 protects last 3),
	// and an old tool result that is very long.
	toolContent := strings.Repeat("X", 10000) // long

	msgs := []providers.Message{
		{Role: "user", Content: "step1"},
		{Role: "assistant", Content: "a0", ToolCalls: []providers.ToolCall{{ID: "tc1", Name: "t"}}},
		{Role: "tool", Content: toolContent, ToolCallID: "tc1"},
		{Role: "user", Content: "step2"},
		{Role: "assistant", Content: "a1"},
		{Role: "user", Content: "step3"},
		{Role: "assistant", Content: "a2"},
		{Role: "user", Content: "step4"},
		{Role: "assistant", Content: "a3"},
	}

	cfg := &config.ContextPruningConfig{
		Mode:          "cache-ttl", // enable pruning
		SoftTrimRatio: 0.01,        // threshold very low → prune immediately
		HardClearRatio: 0.99,       // don't hard clear
		SoftTrim: &config.ContextPruningSoftTrim{
			MaxChars:  100,
			HeadChars: 50,
			TailChars: 50,
		},
	}
	// Use a context window that makes ratio exceed threshold.
	got := pruneContextMessages(msgs, 100, cfg, nil, "", nil)

	// Tool result should be trimmed — shorter than original.
	for _, m := range got {
		if m.Role == "tool" {
			if len(m.Content) >= len(toolContent) {
				t.Error("expected tool result to be trimmed")
			}
			return
		}
	}
	// If tool message not found, that's also acceptable (hard-cleared).
}

func TestPruneContextMessages_HardClear_WhenRatioVeryHigh(t *testing.T) {
	// Set up context that forces hard clear.
	toolContent := strings.Repeat("Y", 5000)

	msgs := []providers.Message{
		{Role: "user", Content: "q"},
		{Role: "assistant", Content: "a0", ToolCalls: []providers.ToolCall{{ID: "tc1", Name: "t"}}},
		{Role: "tool", Content: toolContent, ToolCallID: "tc1"},
		{Role: "user", Content: "q2"},
		{Role: "assistant", Content: "a1"},
		{Role: "user", Content: "q3"},
		{Role: "assistant", Content: "a2"},
		{Role: "user", Content: "q4"},
		{Role: "assistant", Content: "a3"},
	}

	enabled := true
	cfg := &config.ContextPruningConfig{
		Mode:                 "cache-ttl", // enable pruning
		SoftTrimRatio:        0.001,
		HardClearRatio:       0.001,
		MinPrunableToolChars: 1, // very low threshold
		SoftTrim: &config.ContextPruningSoftTrim{
			MaxChars:  100,
			HeadChars: 50,
			TailChars: 50,
		},
		HardClear: &config.ContextPruningHardClear{
			Enabled:     &enabled,
			Placeholder: "[cleared]",
		},
	}

	got := pruneContextMessages(msgs, 10, cfg, nil, "", nil)

	// Tool result should be replaced by placeholder or heavily trimmed.
	for _, m := range got {
		if m.Role == "tool" {
			if len(m.Content) >= len(toolContent) {
				t.Error("tool content should have been reduced")
			}
		}
	}
}

// ─── media tool higher budget ───────────────────────────────────────────

func TestPruneContextMessages_MediaToolHigherBudget(t *testing.T) {
	// 7000-char tool result: exceeds default softTrimMaxChars (6000)
	// but under media budget (8000). Media result should NOT be trimmed;
	// non-media result should be trimmed.
	content := strings.Repeat("Z", 7000)

	msgs := []providers.Message{
		{Role: "user", Content: "q"},
		// Old assistant with two tool calls: one read_image, one exec
		{Role: "assistant", Content: "a0", ToolCalls: []providers.ToolCall{
			{ID: "tc_img", Name: "read_image"},
			{ID: "tc_exec", Name: "exec"},
		}},
		{Role: "tool", Content: content, ToolCallID: "tc_img"},
		{Role: "tool", Content: content, ToolCallID: "tc_exec"},
		{Role: "user", Content: "q2"},
		{Role: "assistant", Content: "a1"},
		{Role: "user", Content: "q3"},
		{Role: "assistant", Content: "a2"},
		{Role: "user", Content: "q4"},
		{Role: "assistant", Content: "a3"},
	}

	cfg := &config.ContextPruningConfig{
		Mode:           "cache-ttl", // enable pruning
		SoftTrimRatio:  0.01,        // force prune
		HardClearRatio: 0.999,       // don't hard clear
	}

	// Use 7000 tokens (28K chars) so per-result guard (30% = 8.4K) doesn't
	// trigger on 7K-char results, isolating the soft trim behavior.
	got := pruneContextMessages(msgs, 7000, cfg, nil, "", nil)

	// read_image result (7000 chars < 8000 media budget) → NOT trimmed
	imgResult := got[2]
	if imgResult.Content != content {
		t.Errorf("read_image result should NOT be trimmed, got len=%d (want %d)", len(imgResult.Content), len(content))
	}

	// exec result (5000 chars > 3000 default budget) → trimmed
	execResult := got[3]
	if len(execResult.Content) >= len(content) {
		t.Error("exec result should be trimmed (exceeds default budget)")
	}
}

func TestPruneContextMessages_MediaToolSkipsHardClear(t *testing.T) {
	content := strings.Repeat("M", 5000)

	msgs := []providers.Message{
		{Role: "user", Content: "q"},
		{Role: "assistant", Content: "a0", ToolCalls: []providers.ToolCall{
			{ID: "tc_img", Name: "read_image"},
			{ID: "tc_exec", Name: "exec"},
		}},
		{Role: "tool", Content: content, ToolCallID: "tc_img"},
		{Role: "tool", Content: content, ToolCallID: "tc_exec"},
		{Role: "user", Content: "q2"},
		{Role: "assistant", Content: "a1"},
		{Role: "user", Content: "q3"},
		{Role: "assistant", Content: "a2"},
		{Role: "user", Content: "q4"},
		{Role: "assistant", Content: "a3"},
	}

	enabled := true
	cfg := &config.ContextPruningConfig{
		Mode:                 "cache-ttl", // enable pruning
		SoftTrimRatio:        0.001,
		HardClearRatio:       0.001,
		MinPrunableToolChars: 1,
		HardClear: &config.ContextPruningHardClear{
			Enabled:     &enabled,
			Placeholder: "[cleared]",
		},
	}

	got := pruneContextMessages(msgs, 5000, cfg, nil, "", nil)

	// read_image result should survive hard clear (only soft-trimmed at most)
	imgResult := got[2]
	if imgResult.Content == "[cleared]" {
		t.Error("read_image result should NOT be hard-cleared")
	}

	// exec result should be hard-cleared
	execResult := got[3]
	if execResult.Content != "[cleared]" {
		t.Errorf("exec result should be hard-cleared, got len=%d", len(execResult.Content))
	}
}

func TestBuildToolCallNameMap(t *testing.T) {
	msgs := []providers.Message{
		{Role: "assistant", ToolCalls: []providers.ToolCall{
			{ID: "a", Name: "read_image"},
			{ID: "b", Name: "exec"},
		}},
		{Role: "tool", Content: "result", ToolCallID: "a"},
		{Role: "assistant", ToolCalls: []providers.ToolCall{
			{ID: "c", Name: "web_fetch"},
		}},
	}
	m := buildToolCallNameMap(msgs)
	if m["a"] != "read_image" {
		t.Errorf("m[a] = %q, want read_image", m["a"])
	}
	if m["b"] != "exec" {
		t.Errorf("m[b] = %q, want exec", m["b"])
	}
	if m["c"] != "web_fetch" {
		t.Errorf("m[c] = %q, want web_fetch", m["c"])
	}
	if _, ok := m["nonexistent"]; ok {
		t.Error("unexpected key in map")
	}
}

// ─── hasImportantTail ────────────────────────────────────────────────────

func TestHasImportantTail_MatchesErrorKeyword(t *testing.T) {
	content := strings.Repeat("x", 1000) + " error occurred"
	if !hasImportantTail(content) {
		t.Error("expected important tail (error keyword)")
	}
}

func TestHasImportantTail_ShortContentNoMatch(t *testing.T) {
	// No keywords → false
	if hasImportantTail("no important content here at all") {
		t.Error("expected no important tail")
	}
}

// ─── Characterization tests (Phase 01) ────────────────────────────────────
// Lock current (buggy-vs-TS) behavior before refactoring. Subsequent phases
// update these tests to new expected values.

// makeLargeHistoryFixture creates a history with a large tool result for default-enabled tests.
// contextWindow=5000 → charWindow=20000, total ~8030 chars → ratio ~40% ≥ 30% (softTrimRatio).
func makeLargeHistoryFixture() []providers.Message {
	return []providers.Message{
		{Role: "user", Content: "q"},
		{Role: "assistant", Content: "", ToolCalls: []providers.ToolCall{{ID: "c1", Name: "read_file"}}},
		{Role: "tool", ToolCallID: "c1", Content: strings.Repeat("x", 8000)},
		{Role: "assistant", Content: "a1"},
		{Role: "assistant", Content: "a2"},
		{Role: "assistant", Content: "a3"},
	}
}

func TestPruneContextMessages_NilCfg_DefaultEnabled(t *testing.T) {
	// nil cfg defaults to "cache-ttl" mode (enabled by default).
	// Tool result 8000 chars > 6000 threshold → trimmed to ~6000.
	msgs := makeLargeHistoryFixture()
	got := pruneContextMessages(msgs, 5000, nil, nil, "", nil)
	chars := estimateMessageChars(got[2])
	if chars >= 8000 {
		t.Errorf("nil cfg should enable pruning (default cache-ttl). Got %d chars, expected < 8000", chars)
	}
}

func TestPruneContextMessages_EmptyMode_DefaultEnabled(t *testing.T) {
	// Empty mode defaults to "cache-ttl" (enabled by default).
	cfg := &config.ContextPruningConfig{Mode: ""}
	msgs := makeLargeHistoryFixture()
	got := pruneContextMessages(msgs, 5000, cfg, nil, "", nil)
	chars := estimateMessageChars(got[2])
	if chars >= 8000 {
		t.Errorf("empty mode should enable pruning (default cache-ttl). Got %d chars, expected < 8000", chars)
	}
}

func TestPruneContextMessages_UnknownMode_NoOp(t *testing.T) {
	cfg := &config.ContextPruningConfig{Mode: "bogus"}
	msgs := makeLargeHistoryFixture()
	got := pruneContextMessages(msgs, 5000, cfg, nil, "", nil)
	if estimateMessageChars(got[2]) != 8000 {
		t.Errorf("unknown mode should be no-op. Got %d chars", estimateMessageChars(got[2]))
	}
}

func TestPruneContextMessages_CacheTtlMode_Prunes(t *testing.T) {
	cfg := &config.ContextPruningConfig{Mode: "cache-ttl"}
	msgs := makeLargeHistoryFixture()
	got := pruneContextMessages(msgs, 5000, cfg, nil, "", nil)
	if estimateMessageChars(got[2]) >= 8000 {
		t.Errorf("cache-ttl mode should prune. Got unchanged content.")
	}
}

func TestPruneContextMessages_Pass0_RemovedSuffixAbsent(t *testing.T) {
	// Phase 02: Pass 0 removed. This test asserts the distinctive suffix is GONE.
	// Pass 1 still trims via ratio gate, but with different suffix format.
	//
	// contextWindow=10000 → charWindow=40000; msg=15000 chars = 37.5% ≥ 25% softTrimRatio.
	// Pass 1 trims the large result.
	msgs := []providers.Message{
		{Role: "user", Content: "q"},
		{Role: "assistant", Content: "", ToolCalls: []providers.ToolCall{{ID: "c1", Name: "read_file"}}},
		{Role: "tool", ToolCallID: "c1", Content: strings.Repeat("x", 15000)},
		{Role: "assistant", Content: "a1"},
		{Role: "assistant", Content: "a2"},
		{Role: "assistant", Content: "a3"},
	}
	cfg := &config.ContextPruningConfig{Mode: "cache-ttl"}
	got := pruneContextMessages(msgs, 10000, cfg, nil, "", nil)

	content := got[2].Content
	// Pass 0 suffix markers must be GONE after Phase 02 deletion.
	if strings.Contains(content, "Single tool result trimmed:") {
		t.Errorf("Pass 0 suffix should be removed; got: %q", testTruncate(content, 200))
	}
	if strings.Contains(content, "⚠️ [... middle content omitted ...]") {
		t.Errorf("Pass 0 middle-omitted marker should be removed; got: %q", testTruncate(content, 200))
	}
	// Must still be trimmed by Pass 1 (smaller than original).
	if estimateMessageChars(got[2]) >= 15000 {
		t.Errorf("Pass 1 should still trim the large result via ratio gate; got %d chars", estimateMessageChars(got[2]))
	}
}

// ─── PruneStats (Phase 05) ────────────────────────────────────────────────

func TestPruneContextMessages_Stats_TrimmedPopulated(t *testing.T) {
	// Large tool result that will be soft-trimmed.
	msgs := []providers.Message{
		{Role: "user", Content: "q"},
		{Role: "assistant", Content: "", ToolCalls: []providers.ToolCall{{ID: "c1", Name: "read_file"}}},
		{Role: "tool", ToolCallID: "c1", Content: strings.Repeat("x", 15000)},
		{Role: "assistant", Content: "a1"},
		{Role: "assistant", Content: "a2"},
		{Role: "assistant", Content: "a3"},
	}
	cfg := &config.ContextPruningConfig{Mode: "cache-ttl"}
	var stats pipeline.PruneStats
	pruneContextMessages(msgs, 5000, cfg, nil, "", &stats)
	if stats.ResultsTrimmed == 0 {
		t.Error("expected at least one ResultsTrimmed, got 0")
	}
}

func TestPruneContextMessages_Stats_NilSafe(t *testing.T) {
	// Passing nil stats must not panic.
	msgs := []providers.Message{
		{Role: "user", Content: "q"},
		{Role: "assistant", Content: "", ToolCalls: []providers.ToolCall{{ID: "c1", Name: "read_file"}}},
		{Role: "tool", ToolCallID: "c1", Content: strings.Repeat("x", 15000)},
		{Role: "assistant", Content: "a1"},
		{Role: "assistant", Content: "a2"},
		{Role: "assistant", Content: "a3"},
	}
	cfg := &config.ContextPruningConfig{Mode: "cache-ttl"}
	_ = pruneContextMessages(msgs, 5000, cfg, nil, "", nil) // must not panic
}

// ─── Text trimming ────────────────────────────────────────────────────────

func assistants(contents ...string) []providers.Message {
	out := make([]providers.Message, len(contents))
	for i, c := range contents {
		out[i] = providers.Message{Role: "assistant", Content: c}
	}
	return out
}

func pruneWithStats(msgs []providers.Message, window int, cfg *config.ContextPruningConfig, tc tokencount.TokenCounter) ([]providers.Message, pipeline.PruneStats) {
	var stats pipeline.PruneStats
	got := pruneContextMessages(msgs, window, cfg, tc, "", &stats)
	return got, stats
}

func assertUnchanged(t *testing.T, got, want []providers.Message, indexes ...int) {
	t.Helper()
	for _, i := range indexes {
		if got[i].Content != want[i].Content {
			t.Errorf("message %d (%s) changed: %d bytes, want %d", i, want[i].Role, len(got[i].Content), len(want[i].Content))
		}
	}
}

func TestPruneContextMessages_TextOnlyHistory_TrimsOldLongMessages(t *testing.T) {
	long := "HEAD" + strings.Repeat("x", 20000) + "TAIL"
	msgs := []providers.Message{
		{Role: "user", Content: "first"},
		{Role: "assistant", Content: long},
		{Role: "user", Content: long},
		{Role: "assistant", Content: "a2"},
		{Role: "user", Content: "q3"},
		{Role: "assistant", Content: "a3"},
		{Role: "user", Content: "q4"},
		{Role: "assistant", Content: "a4"},
		{Role: "user", Content: "current", CurrentTurn: true},
	}
	got, stats := pruneWithStats(msgs, 10000, nil, nil)

	if stats.ResultsTrimmed != 2 || stats.ResultsCleared != 0 {
		t.Errorf("stats = %+v, want 2 trimmed and 0 cleared", stats)
	}
	for _, i := range []int{1, 2} {
		c := got[i].Content
		if !strings.HasPrefix(c, "HEAD") || !strings.Contains(c, "TAIL\n\n[Message trimmed: kept first 3000 chars and last 3000 chars of 20008 chars.]") {
			t.Errorf("message %d lost its head, tail or notice: %q", i, testTruncate(c, 60))
		}
		if len(c) > 6200 {
			t.Errorf("message %d is %d chars, want about 6000", i, len(c))
		}
		if msgs[i].Content != long {
			t.Errorf("input message %d was modified", i)
		}
	}

	// Pruning runs on every iteration, so a second pass must not trim again.
	again, stats := pruneWithStats(got, 5000, nil, nil)
	if stats.ResultsTrimmed != 0 {
		t.Errorf("second pass trimmed %d messages, want 0", stats.ResultsTrimmed)
	}
	assertUnchanged(t, again, got, 1, 2)
}

func TestPruneContextMessages_Text_SummaryFirst_TrimsFirstRealUserMessage(t *testing.T) {
	long := strings.Repeat("x", 20000)
	msgs := append([]providers.Message{
		{Role: "user", Content: previousSummaryPrefix + "\n" + long},
		{Role: "assistant", Content: "ok"},
		{Role: "user", Content: long},
	}, assistants("a", "b", "c")...)
	msgs = append(msgs, providers.Message{Role: "user", Content: "current", CurrentTurn: true})

	got, stats := pruneWithStats(msgs, 10000, nil, nil)
	if stats.ResultsTrimmed != 1 || len(got[2].Content) >= len(long) {
		t.Errorf("want only the first real user message trimmed, got %d trimmed", stats.ResultsTrimmed)
	}
	assertUnchanged(t, got, msgs, 0)
}

func TestPruneContextMessages_Text_ImportantTailKeepsMoreOfTheEnd(t *testing.T) {
	msgs := append([]providers.Message{
		{Role: "user", Content: "first"},
		{Role: "user", Content: strings.Repeat("h", 10000) + strings.Repeat("t", 9995) + " done"},
	}, assistants("a", "b", "c")...)
	msgs = append(msgs, providers.Message{Role: "user", Content: "current", CurrentTurn: true})

	got, _ := pruneWithStats(msgs, 10000, nil, nil)
	want := strings.Repeat("h", 1800) + "\n...\n" + strings.Repeat("t", 4195) + " done" +
		"\n\n[Message trimmed: kept first 1800 chars and last 4200 chars of 20000 chars.]"
	if got[1].Content != want {
		t.Errorf("got %d bytes ending in %q, want 1800 head and 4200 tail chars",
			len(got[1].Content), takeTail(got[1].Content, 90))
	}
}

func TestPruneContextMessages_HardClearOnly_InputUnchanged(t *testing.T) {
	result := strings.Repeat("y", 5000) // under the soft trim limit
	msgs := append([]providers.Message{
		{Role: "user", Content: "first"},
		{Role: "assistant", ToolCalls: []providers.ToolCall{{ID: "c1", Name: "exec"}}},
		{Role: "tool", ToolCallID: "c1", Content: result},
	}, assistants("a", "b", "c")...)

	cfg := &config.ContextPruningConfig{MinPrunableToolChars: 100}
	got, stats := pruneWithStats(msgs, 2000, cfg, nil)
	if stats != (pipeline.PruneStats{ResultsCleared: 1}) {
		t.Fatalf("stats = %+v, want 1 cleared and nothing trimmed", stats)
	}
	if got[2].Content != defaultHardClearPlaceholder {
		t.Error("tool result was not cleared")
	}
	if msgs[2].Content != result {
		t.Error("input message was modified")
	}
}

func TestPruneContextMessages_Text_ProtectedMessagesStayWhole(t *testing.T) {
	long := strings.Repeat("x", 20000)
	msgs := append([]providers.Message{
		{Role: "user", Content: long}, // first user message in the request
		{Role: "assistant", Content: "ok"},
		{Role: "user", Content: previousSummaryPrefix + "\n" + long},
		{Role: "user", Content: earlierSummaryPrefix + "\n" + long},
		{Role: "assistant", Content: long, RawAssistantContent: []byte(`[{"type":"text"}]`)},
		{Role: "user", Content: long}, // the only message that may be trimmed
	}, assistants(long, long, long)...)
	msgs = append(msgs, providers.Message{Role: "user", Content: "current", CurrentTurn: true})

	got, stats := pruneWithStats(msgs, 10000, nil, nil)
	if stats.ResultsTrimmed != 1 {
		t.Errorf("ResultsTrimmed = %d, want 1", stats.ResultsTrimmed)
	}
	if len(got[5].Content) >= len(long) {
		t.Error("old user message was not trimmed")
	}
	assertUnchanged(t, got, msgs, 0, 1, 2, 3, 4, 6, 7, 8)
}

func TestPruneContextMessages_Text_CurrentTurnStaysWhole(t *testing.T) {
	long := strings.Repeat("x", 20000)
	for name, flagged := range map[string]bool{"flagged": true, "last user message": false} {
		t.Run(name, func(t *testing.T) {
			msgs := []providers.Message{
				{Role: "user", Content: "first"},
				{Role: "assistant", Content: long},
				{Role: "user", Content: long, CurrentTurn: flagged},
				{Role: "assistant", Content: long, ToolCalls: []providers.ToolCall{{ID: "c0", Name: "exec"}}},
				{Role: "tool", ToolCallID: "c0", Content: "r0"},
			}
			for _, id := range []string{"c1", "c2", "c3"} {
				msgs = append(msgs,
					providers.Message{Role: "assistant", ToolCalls: []providers.ToolCall{{ID: id, Name: "exec"}}},
					providers.Message{Role: "tool", ToolCallID: id, Content: "r"})
			}
			got, stats := pruneWithStats(msgs, 10000, nil, nil)
			if stats.ResultsTrimmed != 1 || len(got[1].Content) >= len(long) {
				t.Errorf("want only the previous turn trimmed, got %d trimmed", stats.ResultsTrimmed)
			}
			assertUnchanged(t, got, msgs, 2, 3)
		})
	}
}

func TestPruneContextMessages_Text_KeepsOtherFields(t *testing.T) {
	long := strings.Repeat("x", 20000)
	now := time.Now()
	msgs := append([]providers.Message{
		{Role: "user", Content: "first"},
		{Role: "assistant", Content: long, Thinking: "why", Phase: "commentary", CreatedAt: &now,
			ToolCalls: []providers.ToolCall{{ID: "c1", Name: "exec"}}},
		{Role: "tool", ToolCallID: "c1", Content: "r"},
		{Role: "user", Content: long, MediaRefs: []providers.MediaRef{{ID: "m1"}},
			Images: []providers.ImageContent{{MimeType: "image/png"}}},
	}, assistants("a", "b", "c")...)
	msgs = append(msgs, providers.Message{Role: "user", Content: "current", CurrentTurn: true})

	got, stats := pruneWithStats(msgs, 10000, nil, nil)
	if stats.ResultsTrimmed != 2 {
		t.Fatalf("ResultsTrimmed = %d, want 2", stats.ResultsTrimmed)
	}
	for i := range msgs {
		want := msgs[i]
		want.Content = got[i].Content
		if !reflect.DeepEqual(got[i], want) {
			t.Errorf("message %d lost fields: got %+v", i, got[i])
		}
	}
}

func TestPruneContextMessages_Text_Limits(t *testing.T) {
	off := &config.ContextPruningConfig{Mode: "off"}
	lowMax := &config.ContextPruningConfig{SoftTrim: &config.ContextPruningSoftTrim{MaxChars: 1000}}
	// Well above head + tail, so only the limit itself can keep a message whole.
	highMax := &config.ContextPruningConfig{SoftTrim: &config.ContextPruningSoftTrim{MaxChars: 10000}}
	tests := []struct {
		name    string
		content string
		window  int
		cfg     *config.ContextPruningConfig
		counter tokencount.TokenCounter
		trimmed int
	}{
		{"mode off", strings.Repeat("x", 20000), 5000, off, nil, 0},
		{"below soft trim ratio", strings.Repeat("x", 20000), 100000, nil, nil, 0},
		{"exactly at the limit", strings.Repeat("x", 10000), 2500, highMax, nil, 0},
		{"one over the limit", strings.Repeat("x", 10001), 2500, highMax, nil, 1},
		{"the notice would make it longer", strings.Repeat("x", 6001), 1500, nil, nil, 0},
		{"head plus tail longer than the message", strings.Repeat("x", 5000), 1500, lowMax, nil, 0},
		{"over the limit", strings.Repeat("x", 6200), 1500, nil, nil, 1},
		{"multibyte at the limit", strings.Repeat("ệ", 10000), 2500, highMax, nil, 0},
		{"multibyte over the limit", strings.Repeat("ệ", 9000), 1500, nil, nil, 1},
		{"quotes a trim notice before more text", "a\n\n[Message trimmed: kept first 3000 chars and last 3000 chars of 20000 chars.]" + strings.Repeat("x", 9000), 1500, nil, nil, 1},
		{"quotes a trim notice just before the end", strings.Repeat("x", 9000) + "\n\n[Message trimmed: kept first 3000 chars and last 3000 chars of 20000 chars.]\nok", 1500, nil, nil, 1},
		// Over the limit in tokens, but shorter than head + tail in chars.
		{"dense text with a token counter", strings.Repeat("ệ中", 2500), 1500, nil, tokencount.NewTiktokenCounter(), 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msgs := append([]providers.Message{{Role: "user", Content: "first"}, {Role: "user", Content: tt.content}},
				assistants("a", "b", "c")...)
			msgs = append(msgs, providers.Message{Role: "user", Content: "current", CurrentTurn: true})
			got, stats := pruneWithStats(msgs, tt.window, tt.cfg, tt.counter)
			if stats.ResultsTrimmed != tt.trimmed {
				t.Errorf("ResultsTrimmed = %d, want %d", stats.ResultsTrimmed, tt.trimmed)
			}
			if tt.trimmed == 0 {
				assertUnchanged(t, got, msgs, 1)
			} else if !utf8.ValidString(got[1].Content) || estimateMessageChars(got[1]) >= estimateMessageChars(msgs[1]) {
				t.Error("trimmed content is invalid UTF-8 or not shorter")
			}
		})
	}
}

func TestPruneContextMessages_MixedHistory_ToolResultsFirst(t *testing.T) {
	text := strings.Repeat("x", 10000)
	result := strings.Repeat("y", 60000)
	msgs := append([]providers.Message{
		{Role: "user", Content: "first"},
		{Role: "user", Content: text},
		{Role: "assistant", ToolCalls: []providers.ToolCall{{ID: "c1", Name: "exec"}}},
		{Role: "tool", ToolCallID: "c1", Content: result},
	}, assistants("a", "b", "c")...)
	msgs = append(msgs, providers.Message{Role: "user", Content: "current", CurrentTurn: true})

	// 80k-char window: trimming the tool result leaves about 16k (20%), so text stays.
	got, stats := pruneWithStats(msgs, 20000, nil, nil)
	if stats != (pipeline.PruneStats{ResultsTrimmed: 1}) {
		t.Errorf("stats = %+v, want only the tool result trimmed", stats)
	}
	assertUnchanged(t, got, msgs, 1)

	// 40k-char window: 16k is still 40%, so the text is trimmed too.
	got, stats = pruneWithStats(msgs, 10000, nil, nil)
	if stats != (pipeline.PruneStats{ResultsTrimmed: 2}) {
		t.Errorf("stats = %+v, want the tool result and the text trimmed", stats)
	}
	if !strings.Contains(got[1].Content, "[Message trimmed:") || !strings.Contains(got[3].Content, "[Tool result trimmed:") {
		t.Error("each kind of message needs its own trim notice")
	}

	// Hard clear still applies to the tool result only.
	cfg := &config.ContextPruningConfig{MinPrunableToolChars: 100}
	got, stats = pruneWithStats(msgs, 2000, cfg, nil)
	if stats != (pipeline.PruneStats{ResultsTrimmed: 2, ResultsCleared: 1}) {
		t.Errorf("stats = %+v, want 2 trimmed and 1 cleared", stats)
	}
	if got[3].Content != defaultHardClearPlaceholder || !strings.Contains(got[1].Content, "[Message trimmed:") {
		t.Error("hard clear must replace the tool result and leave the trimmed text")
	}
	if msgs[1].Content != text || msgs[3].Content != result {
		t.Error("input messages were modified")
	}
}

func TestPruneContextMessages_MixedHistory_TextTrimAvoidsHardClear(t *testing.T) {
	result := strings.Repeat("y", 5000)
	msgs := append([]providers.Message{
		{Role: "user", Content: "first"},
		{Role: "user", Content: strings.Repeat("x", 20000)},
		{Role: "assistant", ToolCalls: []providers.ToolCall{{ID: "c1", Name: "exec"}}},
		{Role: "tool", ToolCallID: "c1", Content: result},
	}, assistants("a", "b", "c")...)
	msgs = append(msgs, providers.Message{Role: "user", Content: "current", CurrentTurn: true})

	// 28k-char window: 25k is over the hard clear ratio, and trimming the text
	// leaves about 11k (40%), which is under it.
	cfg := &config.ContextPruningConfig{MinPrunableToolChars: 100}
	got, stats := pruneWithStats(msgs, 7000, cfg, nil)
	if stats != (pipeline.PruneStats{ResultsTrimmed: 1}) {
		t.Errorf("stats = %+v, want the text trimmed and nothing cleared", stats)
	}
	assertUnchanged(t, got, msgs, 3)
}

func TestPruneStage_TextOnlyHistory_FitsWithoutCompaction(t *testing.T) {
	counter := tokencount.NewFallbackCounter()
	loop := &Loop{tokenCounter: counter}
	compactions := 0
	deps := pipeline.PipelineDeps{
		TokenCounter:    counter,
		Config:          pipeline.PipelineConfig{ContextWindow: 12000, MaxTokens: 1000},
		PruneMessages:   loop.makePruneMessages(),
		SanitizeHistory: sanitizeHistory,
		CompactMessages: func(context.Context, []providers.Message, string) ([]providers.Message, error) {
			compactions++
			return nil, pipeline.ErrNotCompacted
		},
	}
	long := strings.Repeat("some words ", 2000)
	state := &pipeline.RunState{
		Input:    &pipeline.RunInput{SessionKey: "s"},
		Messages: pipeline.NewMessageBuffer(providers.Message{Role: "system"}),
	}
	state.Messages.SetHistory([]providers.Message{
		{Role: "user", Content: "first"},
		{Role: "assistant", Content: long},
		{Role: "user", Content: long},
		{Role: "assistant", Content: "a2"},
		{Role: "user", Content: "q3"},
		{Role: "assistant", Content: "a3"},
		{Role: "user", Content: "q4"},
		{Role: "assistant", Content: "a4"},
		{Role: "user", Content: "current"},
	})
	state.Messages.MarkCurrentTurn()

	if err := pipeline.NewPruneStage(&deps, nil).Execute(context.Background(), state); err != nil {
		t.Fatal(err)
	}
	if compactions != 0 {
		t.Errorf("compaction ran %d times, want 0", compactions)
	}
	if state.Prune.HistoryTokens > state.Prune.HistoryBudget {
		t.Errorf("history is %d tokens, over the %d budget", state.Prune.HistoryTokens, state.Prune.HistoryBudget)
	}
	if n := state.Messages.HistoryLen(); n != 9 {
		t.Errorf("history has %d messages, want all 9", n)
	}
}

// ─── Tool results over repeated passes ────────────────────────────────────

// logLines returns n chars of log output, which needs far more tokens per char
// than plain English.
func logLines(n int) string {
	var b strings.Builder
	for i := 0; b.Len() < n; i++ {
		fmt.Fprintf(&b, "2026-01-02T03:%02d:%02dZ INFO req=%08x path=/api/v1/items/%d status=200 ms=%d\n",
			i%60, (i*7)%60, i*2654435, i, i%97)
	}
	return b.String()[:n]
}

// toolHistory holds one old result of the named tool, at index 2.
func toolHistory(tool, result string) []providers.Message {
	return append([]providers.Message{
		{Role: "user", Content: "q"},
		{Role: "assistant", ToolCalls: []providers.ToolCall{{ID: "c1", Name: tool}}},
		{Role: "tool", ToolCallID: "c1", ToolName: tool, Content: result},
	}, assistants("a", "b", "c")...)
}

func TestPruneContextMessages_ToolResult_TrimmedOnce(t *testing.T) {
	tests := []struct {
		name    string
		tool    string
		counter tokencount.TokenCounter
		notice  string
	}{
		{"token counter", "exec", tokencount.NewTiktokenCounter(), "kept first 3000 chars and last 3000 chars of 20000 chars."},
		{"no counter", "exec", nil, "kept first 3000 chars and last 3000 chars of 20000 chars."},
		{"media with token counter", "read_image", tokencount.NewTiktokenCounter(), "kept first 4000 chars and last 4000 chars of 20000 chars."},
		{"media without counter", "read_image", nil, "kept first 4000 chars and last 4000 chars of 20000 chars."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			first, stats := pruneWithStats(toolHistory(tt.tool, logLines(20000)), 1000, nil, tt.counter)
			if stats != (pipeline.PruneStats{ResultsTrimmed: 1}) {
				t.Fatalf("first pass: stats = %+v, want 1 trimmed", stats)
			}
			if !strings.HasSuffix(first[2].Content, "\n\n[Tool result trimmed: "+tt.notice+"]") {
				t.Errorf("wrong notice: %q", takeTail(first[2].Content, 100))
			}

			msgs := first
			for pass := 2; pass <= 4; pass++ {
				msgs, stats = pruneWithStats(msgs, 1000, nil, tt.counter)
				if stats != (pipeline.PruneStats{}) {
					t.Errorf("pass %d: stats = %+v, want no change", pass, stats)
				}
				assertUnchanged(t, msgs, first, 2)
			}
		})
	}
}

func TestPruneContextMessages_ToolResult_Limits(t *testing.T) {
	const notice = "\n\n[Tool result trimmed: kept first 3000 chars and last 3000 chars of 20000 chars.]"
	counter := tokencount.NewTiktokenCounter()
	tests := []struct {
		name    string
		content string
		counter tokencount.TokenCounter
		trimmed int
	}{
		// Over the limit in tokens, but shorter than head + tail in chars.
		{"dense log lines", logLines(5000), counter, 0},
		{"dense Vietnamese and Chinese", takeHead(strings.Repeat("Trời đẹp, đi dạo. 今天天气很好。", 200), 5000), counter, 0},
		{"the notice would make it longer", strings.Repeat("x", 6001), nil, 0},
		{"over the limit", strings.Repeat("x", 6200), nil, 1},
		{"quotes a trim notice before more output", "a" + notice + strings.Repeat("x", 9000), nil, 1},
		{"quotes a trim notice just before the end", strings.Repeat("x", 9000) + notice + "\nok", nil, 1},
		{"ends with a trim notice", strings.Repeat("x", 9000) + notice, nil, 0},
		{"ends with the notice for text", strings.Repeat("x", 9000) + strings.Replace(notice, "Tool result", "Message", 1), nil, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			msgs := toolHistory("exec", tt.content)
			got, stats := pruneWithStats(msgs, 1500, nil, tt.counter)
			if stats != (pipeline.PruneStats{ResultsTrimmed: tt.trimmed}) {
				t.Errorf("stats = %+v, want %d trimmed", stats, tt.trimmed)
			}
			if msgs[2].Content != tt.content {
				t.Error("input message was modified")
			}
			if tt.trimmed == 0 {
				assertUnchanged(t, got, msgs, 2)
			} else if estimateMessageChars(got[2]) >= estimateMessageChars(msgs[2]) {
				t.Error("trimmed result is not shorter")
			}
		})
	}
}

func TestPruneContextMessages_ToolResult_TrimmedCanStillBeCleared(t *testing.T) {
	trimmed, _ := pruneWithStats(toolHistory("exec", logLines(20000)), 1000, nil, nil)

	cfg := &config.ContextPruningConfig{MinPrunableToolChars: 100}
	got, stats := pruneWithStats(trimmed, 1000, cfg, nil)
	if stats != (pipeline.PruneStats{ResultsCleared: 1}) {
		t.Errorf("stats = %+v, want 1 cleared and nothing trimmed", stats)
	}
	if got[2].Content != defaultHardClearPlaceholder {
		t.Error("trimmed tool result was not cleared")
	}
}

func TestPruneStage_ToolResult_TrimmedOnFirstIterationOnly(t *testing.T) {
	loop := &Loop{tokenCounter: tokencount.NewTiktokenCounter(), model: "gpt-4o"}
	prune := loop.makePruneMessages()
	var trimmed []int
	deps := pipeline.PipelineDeps{
		TokenCounter: loop.tokenCounter,
		Config:       pipeline.PipelineConfig{ContextWindow: 18000},
		PruneMessages: func(msgs []providers.Message, budget int) ([]providers.Message, pipeline.PruneStats) {
			got, stats := prune(msgs, budget)
			trimmed = append(trimmed, stats.ResultsTrimmed)
			return got, stats
		},
	}
	state := &pipeline.RunState{
		Input:    &pipeline.RunInput{SessionKey: "s"},
		Model:    loop.model,
		Messages: pipeline.NewMessageBuffer(providers.Message{Role: "system"}),
	}
	// The current message alone keeps the history over the 70% soft threshold.
	state.Messages.SetHistory(append(toolHistory("exec", logLines(20000)),
		providers.Message{Role: "user", Content: strings.Repeat("some words ", 6500)}))
	state.Messages.MarkCurrentTurn()

	stage := pipeline.NewPruneStage(&deps, nil)
	for range 3 {
		if err := stage.Execute(context.Background(), state); err != nil {
			t.Fatal(err)
		}
	}
	if want := []int{1, 0, 0}; !reflect.DeepEqual(trimmed, want) {
		t.Errorf("results trimmed per iteration = %v, want %v", trimmed, want)
	}
}

// bundledCounter counts real tokens with the encoding built into the binary, so
// the result does not depend on the model or on a downloaded encoding.
type bundledCounter struct {
	tokencount.TokenCounter
	budget tokencount.BudgetCounter
}

func newBundledCounter() bundledCounter {
	return bundledCounter{budget: tokencount.NewBudgetCounter()}
}

func (c bundledCounter) Count(_, text string) int {
	n, err := c.budget.CountText(text)
	if err != nil {
		panic(err)
	}
	return n
}

// clearHistory holds one old exec result, at index 2, then 8 long media results.
// Media results are never cleared, so they keep the history over the hard clear
// ratio and over minPrunableToolChars.
func clearHistory(result string) []providers.Message {
	msgs := toolHistory("exec", result)[:3]
	for i := range 8 {
		id := fmt.Sprintf("m%d", i)
		msgs = append(msgs,
			providers.Message{Role: "assistant", ToolCalls: []providers.ToolCall{{ID: id, Name: "read_image"}}},
			providers.Message{Role: "tool", ToolCallID: id, ToolName: "read_image", Content: strings.Repeat("a cat sits here ", 1000)})
	}
	return append(msgs, assistants("a", "b", "c")...)
}

func TestPruneContextMessages_HardClear_ClearedOnce(t *testing.T) {
	for name, counter := range map[string]tokencount.TokenCounter{
		"token counter": newBundledCounter(),
		"no counter":    nil,
	} {
		t.Run(name, func(t *testing.T) {
			first, stats := pruneWithStats(clearHistory(logLines(5000)), 18000, nil, counter)
			if stats != (pipeline.PruneStats{ResultsTrimmed: 8, ResultsCleared: 1}) {
				t.Fatalf("first pass: stats = %+v, want 8 trimmed and 1 cleared", stats)
			}
			if first[2].Content != defaultHardClearPlaceholder {
				t.Fatalf("exec result = %q, want the placeholder", testTruncate(first[2].Content, 100))
			}

			msgs := first
			for pass := 2; pass <= 4; pass++ {
				msgs, stats = pruneWithStats(msgs, 18000, nil, counter)
				if stats != (pipeline.PruneStats{}) {
					t.Errorf("pass %d: stats = %+v, want no change", pass, stats)
				}
				if !reflect.DeepEqual(msgs, first) {
					t.Errorf("pass %d changed the history", pass)
				}
			}
		})
	}
}

func TestPruneContextMessages_HardClear_ShortResultStays(t *testing.T) {
	tokens := newBundledCounter()
	const custom = "[This old tool result was removed to save space. Run the tool again if you need it.]"
	tests := []struct {
		name        string
		placeholder string
		content     string
		wantTokens  int // ResultsCleared with a token counter
		wantChars   int // ResultsCleared without one
	}{
		{"shorter than the default placeholder", "", "ok", 0, 0},
		{"fewer characters but more tokens", "", "2026-12-24 10:13:38", 1, 0},
		{"more characters but fewer tokens", "", strings.Repeat(" ", 40), 0, 1},
		{"shorter than a custom placeholder", custom, "3 files changed", 0, 0},
		{"is a custom placeholder", custom, custom, 0, 0},
		{"longer than a custom placeholder", custom, strings.Repeat("3 files changed\n", 20), 1, 1},
	}
	for _, tt := range tests {
		for _, c := range []struct {
			name        string
			counter     tokencount.TokenCounter
			wantCleared int
		}{
			{"token counter", tokens, tt.wantTokens},
			{"no counter", nil, tt.wantChars},
		} {
			t.Run(tt.name+"/"+c.name, func(t *testing.T) {
				cfg := &config.ContextPruningConfig{HardClear: &config.ContextPruningHardClear{Placeholder: tt.placeholder}}
				got, stats := pruneWithStats(clearHistory(tt.content), 18000, cfg, c.counter)
				if stats.ResultsCleared != c.wantCleared {
					t.Errorf("ResultsCleared = %d, want %d", stats.ResultsCleared, c.wantCleared)
				}
				want := tt.content
				if c.wantCleared > 0 {
					want = cmp.Or(tt.placeholder, defaultHardClearPlaceholder)
				}
				if got[2].Content != want {
					t.Errorf("result = %q, want %q", got[2].Content, want)
				}
			})
		}
	}
}

type pruneEventBus struct {
	eventbus.DomainEventBus
	events int
}

func (b *pruneEventBus) Publish(eventbus.DomainEvent) { b.events++ }

// A pass that clears nothing new must not restart the cache TTL, or the next
// result that can be pruned has to wait for it.
func TestPruneStage_HardClear_NothingNewKeepsCacheTTL(t *testing.T) {
	loop := &Loop{tokenCounter: tokencount.NewTiktokenCounter(), model: "gpt-4o"}
	bus := &pruneEventBus{}
	var touched time.Time
	touches := 0
	deps := pipeline.PipelineDeps{
		TokenCounter:  loop.tokenCounter,
		EventBus:      bus,
		Config:        pipeline.PipelineConfig{ContextWindow: 18000},
		PruneMessages: loop.makePruneMessages(),
		GetPruningConfig: func() *config.ContextPruningConfig {
			return &config.ContextPruningConfig{Mode: "cache-ttl"}
		},
		GetProviderCaps: func() providers.ProviderCapabilities {
			return providers.ProviderCapabilities{CacheControl: true}
		},
		GetCacheTouch: func(string) time.Time { return touched },
		MarkCacheTouched: func(string) {
			touched = time.Now()
			touches++
		},
	}
	state := &pipeline.RunState{
		Input:    &pipeline.RunInput{SessionKey: "s"},
		Model:    loop.model,
		Messages: pipeline.NewMessageBuffer(providers.Message{Role: "system"}),
	}
	stage := pipeline.NewPruneStage(&deps, nil)
	run := func(name string, wantEvents, wantTouches int) {
		t.Helper()
		if err := stage.Execute(context.Background(), state); err != nil {
			t.Fatal(err)
		}
		if bus.events != wantEvents || touches != wantTouches {
			t.Errorf("%s: %d events and %d cache touches so far, want %d and %d", name, bus.events, touches, wantEvents, wantTouches)
		}
		if state.Prune.HistoryTokens <= state.Prune.HistoryBudget*70/100 {
			t.Fatalf("%s: history is %d tokens, under the soft threshold", name, state.Prune.HistoryTokens)
		}
	}

	// The last user message keeps the history over the soft threshold.
	state.Messages.SetHistory(append(clearHistory(logLines(5000)),
		providers.Message{Role: "user", Content: strings.Repeat("some words ", 800)}))
	run("first pass", 1, 1)

	touched = time.Now().Add(-6 * time.Minute) // past the 5m default TTL
	run("nothing new", 1, 1)

	history := append(state.Messages.History(),
		providers.Message{Role: "assistant", ToolCalls: []providers.ToolCall{{ID: "n1", Name: "exec"}}},
		providers.Message{Role: "tool", ToolCallID: "n1", ToolName: "exec", Content: logLines(5000)})
	newResult := len(history) - 1
	state.Messages.SetHistory(append(history, assistants("d", "e", "f")...))
	run("new old result", 2, 2)
	if got := state.Messages.History()[newResult].Content; got != defaultHardClearPlaceholder {
		t.Errorf("new old result = %q, want the placeholder", testTruncate(got, 100))
	}
}

// ─── parseTTL (Phase 06) ─────────────────────────────────────────────────

func testTruncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}
