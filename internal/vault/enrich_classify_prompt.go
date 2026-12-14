package vault

import (
	"encoding/json"
	"fmt"
	"strings"
)

// classifyResult is a single LLM classification output for a candidate doc.
type classifyResult struct {
	Idx  int    `json:"idx"`
	Type string `json:"type"`
	Ctx  string `json:"ctx"`
}

const classifySystemPrompt = `You classify relationships between documents in a knowledge vault.

## Link Types
- reference: A cites, mentions, or quotes B
- depends_on: A requires B to function (config, data dependency, prerequisite)
- extends: A expands, details, or elaborates on B
- related: A and B share the same topic or domain (use only when no stronger type fits)
- supersedes: A is a newer version that replaces or updates B
- contradicts: A conflicts with or opposes B's content

## Rules
- Respond with EXACTLY one JSON entry per candidate
- Output ONLY raw JSON array, no markdown, no explanation
- Use SKIP when no meaningful relationship exists
- Prefer specific types over "related"
- ctx MUST be under 50 characters (5-8 words max)

## Output Format
[{"idx":1,"type":"reference","ctx":"cites OAuth spec"},{"idx":2,"type":"SKIP"},{"idx":3,"type":"extends","ctx":"adds error handling"},{"idx":4,"type":"SKIP"},{"idx":5,"type":"depends_on","ctx":"needs auth module"}]`

// buildClassifyPrompt formats the system and user prompts for classify LLM call.
func buildClassifyPrompt(source classifyDoc, candidates []classifyDoc) (system, user string) {
	var b strings.Builder
	b.WriteString("## Source Document\n")
	fmt.Fprintf(&b, "Title: %s\nPath: %s\nSummary: %s\n\n", source.Title, source.Path, source.Summary)
	b.WriteString("## Candidates\n")
	for i, c := range candidates {
		fmt.Fprintf(&b, "%d. Title: %s | Path: %s | Summary: %s\n", i+1, c.Title, c.Path, c.Summary)
	}
	return classifySystemPrompt, b.String()
}

// stripLeadingThinkBlocks drops closed <think> blocks that some reasoning
// models prepend to text or JSON output. Only a prefix is removed, so a
// <think> inside a string value stays. An unclosed block is left unchanged.
func stripLeadingThinkBlocks(raw string) string {
	const open = "<think>"
	const close = "</think>"
	for {
		raw = strings.TrimSpace(raw)
		if !strings.HasPrefix(raw, open) {
			return raw
		}
		end := strings.Index(raw, close)
		if end < 0 {
			return raw
		}
		raw = raw[end+len(close):]
	}
}

// parseClassifyResponse parses LLM JSON output into classify results.
// Uses partial success model: invalid entries filtered silently, error only on total unmarshal failure.
func parseClassifyResponse(raw string, count int) ([]classifyResult, error) {
	raw = stripLeadingThinkBlocks(raw)
	raw = strings.TrimPrefix(raw, "```json")
	raw = strings.TrimPrefix(raw, "```")
	raw = strings.TrimSuffix(raw, "```")
	raw = stripLeadingThinkBlocks(raw)

	var results []classifyResult
	if err := json.Unmarshal([]byte(raw), &results); err != nil {
		return nil, fmt.Errorf("json unmarshal: %w", err)
	}

	valid := results[:0]
	for _, r := range results {
		if r.Idx < 1 || r.Idx > count {
			continue
		}
		if r.Type != "SKIP" && !validClassifyTypes[r.Type] {
			continue
		}
		if len(r.Ctx) > classifyCtxMaxLen {
			r.Ctx = string([]rune(r.Ctx)[:classifyCtxMaxLen])
		}
		valid = append(valid, r)
	}
	return valid, nil
}

// truncateSummary caps summary at classifySummaryMaxChars with UTF-8 safe rune truncation.
func truncateSummary(s string) string {
	runes := []rune(s)
	if len(runes) <= classifySummaryMaxChars {
		return s
	}
	return string(runes[:classifySummaryMaxChars]) + "..."
}
