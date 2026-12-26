package providers

import (
	"encoding/json"
	"strconv"
	"strings"
)

// CacheBoundaryMarker separates stable from dynamic prompt content.
// Exported so agent package can assert consistency (agent has its own copy
// to avoid circular import; agent_test verifies they match).
const CacheBoundaryMarker = "<!-- GOCLAW_CACHE_BOUNDARY -->"

// SplitSystemPromptForCache splits a system prompt at CacheBoundaryMarker.
// Returns 2 blocks if boundary found: stable (with cache_control) + dynamic (without).
// Returns 1 block with cache_control if no boundary (backwards compat).
// Used by both Anthropic and DashScope cache middleware (identical wire format).
func SplitSystemPromptForCache(content string) []map[string]any {
	ephemeral := map[string]any{"type": "ephemeral"}
	before, after, ok := strings.Cut(content, CacheBoundaryMarker)
	if !ok {
		return []map[string]any{
			{"type": "text", "text": content, "cache_control": ephemeral},
		}
	}
	stable := strings.TrimSpace(before)
	dynamic := strings.TrimSpace(after)
	blocks := []map[string]any{
		{"type": "text", "text": stable, "cache_control": ephemeral},
	}
	if dynamic != "" {
		blocks = append(blocks, map[string]any{"type": "text", "text": dynamic})
	}
	return blocks
}

// buildRawBlock reconstructs a complete content block from streaming data.
// This is needed to preserve thinking blocks (with signatures) for tool use passback.
func (p *AnthropicProvider) buildRawBlock(blockType string, result *ChatResponse, toolCallJSON map[int]string, blockText, thinkingText, thinkingSignature, redactedData string) json.RawMessage {
	switch blockType {
	case "thinking":
		block := map[string]any{
			"type":     "thinking",
			"thinking": thinkingText,
		}
		if thinkingSignature != "" {
			block["signature"] = thinkingSignature
		}
		if b, err := json.Marshal(block); err == nil {
			return b
		}
	case "text":
		block := map[string]any{
			"type": "text",
			"text": blockText,
		}
		if b, err := json.Marshal(block); err == nil {
			return b
		}
	case "tool_use":
		if len(result.ToolCalls) > 0 {
			tc := result.ToolCalls[len(result.ToolCalls)-1]
			// Parse accumulated JSON for this tool call
			args := make(map[string]any)
			for i, rawJSON := range toolCallJSON {
				if i == len(result.ToolCalls)-1 && rawJSON != "" {
					_ = json.Unmarshal([]byte(rawJSON), &args)
				}
			}
			block := map[string]any{
				"type":  "tool_use",
				"id":    tc.ID,
				"name":  tc.Name,
				"input": args,
			}
			if b, err := json.Marshal(block); err == nil {
				return b
			}
		}
	case "redacted_thinking":
		// The encrypted payload arrives on content_block_start and must be
		// replayed unchanged. A block with only "type" is rejected on the
		// next tool-result request.
		block := map[string]any{
			"type": "redacted_thinking",
		}
		if redactedData != "" {
			block["data"] = redactedData
		}
		if b, err := json.Marshal(block); err == nil {
			return b
		}
	}
	return nil
}

func (p *AnthropicProvider) buildRequestBody(model string, req ChatRequest, stream bool) map[string]any {
	// Separate system messages and build conversation messages
	var systemBlocks []map[string]any
	var messages []map[string]any

	for _, msg := range req.Messages {
		switch msg.Role {
		case "system":
			systemBlocks = append(systemBlocks, SplitSystemPromptForCache(msg.Content)...)

		case "user":
			if len(msg.Images) > 0 || len(msg.Videos) > 0 {
				var blocks []map[string]any
				for _, img := range msg.Images {
					blocks = append(blocks, map[string]any{
						"type": "image",
						"source": map[string]any{
							"type":       "base64",
							"media_type": img.MimeType,
							"data":       img.Data,
						},
					})
				}
				// Videos are not supported by Anthropic, they are omitted here.
				if msg.Content != "" {
					blocks = append(blocks, map[string]any{
						"type": "text",
						"text": msg.Content,
					})
				}
				messages = append(messages, map[string]any{
					"role":    "user",
					"content": blocks,
				})
			} else {
				messages = append(messages, map[string]any{
					"role":    "user",
					"content": msg.Content,
				})
			}

		case "assistant":
			// If we have raw content blocks (from Anthropic thinking), use them directly
			// to preserve thinking blocks + signatures for tool use passback.
			if msg.RawAssistantContent != nil {
				var rawBlocks []json.RawMessage
				if json.Unmarshal(msg.RawAssistantContent, &rawBlocks) == nil && len(rawBlocks) > 0 {
					messages = append(messages, map[string]any{
						"role":    "assistant",
						"content": rawBlocks,
					})
					continue
				}
			}

			var blocks []map[string]any
			if msg.Content != "" {
				blocks = append(blocks, map[string]any{
					"type": "text",
					"text": msg.Content,
				})
			}
			for _, tc := range msg.ToolCalls {
				blocks = append(blocks, map[string]any{
					"type":  "tool_use",
					"id":    tc.ID,
					"name":  tc.Name,
					"input": tc.Arguments,
				})
			}
			messages = append(messages, map[string]any{
				"role":    "assistant",
				"content": blocks,
			})

		case "tool":
			messages = append(messages, map[string]any{
				"role": "user",
				"content": []map[string]any{
					{
						"type":        "tool_result",
						"tool_use_id": msg.ToolCallID,
						"content":     msg.Content,
					},
				},
			})
		}
	}

	body := map[string]any{
		"model":      model,
		"max_tokens": 4096,
		"messages":   messages,
	}

	if stream {
		body["stream"] = true
	}

	if len(systemBlocks) > 0 {
		body["system"] = systemBlocks
	}

	// Translate tools to Anthropic format
	if len(req.Tools) > 0 {
		var tools []map[string]any
		for _, t := range req.Tools {
			if t.Type != "function" || t.Function == nil {
				continue
			}
			cleanedParams := CleanSchemaForProvider("anthropic", t.Function.Parameters)
			tool := map[string]any{
				"name":         t.Function.Name,
				"description":  t.Function.Description,
				"input_schema": cleanedParams,
			}
			tools = append(tools, tool)
		}
		// Add cache_control breakpoint to the last tool (caches tool definitions prefix).
		if len(tools) > 0 {
			tools[len(tools)-1]["cache_control"] = map[string]any{"type": "ephemeral"}
		}
		body["tools"] = tools
	}

	// Merge options
	if v, ok := req.Options[OptMaxTokens]; ok {
		body["max_tokens"] = v
	}
	if v, ok := req.Options[OptTemperature]; ok {
		if !anthropicSkipsTemperature(model) {
			body["temperature"] = v
		}
	}

	// Enable extended thinking if thinking_level is set.
	// Claude Opus 4.7+ and Claude 5 reject thinking.type=enabled. Those models
	// take thinking.type=adaptive plus output_config.effort.
	if level, ok := req.Options[OptThinkingLevel].(string); ok && level != "" && level != "off" {
		delete(body, "temperature")
		if anthropicUsesAdaptiveThinking(model) {
			// display defaults to "omitted" on these models, which hides thinking
			// text. "summarized" keeps the reasoning visible. OptStripThinking
			// asks for the omitted form; the signature is still returned for
			// tool-loop passback.
			display := "summarized"
			if strip, _ := req.Options[OptStripThinking].(bool); strip {
				display = "omitted"
			}
			body["thinking"] = map[string]any{
				"type":    "adaptive",
				"display": display,
			}
			body["output_config"] = map[string]any{"effort": anthropicEffort(level)}
			if maxTok, ok := body["max_tokens"].(int); !ok || maxTok < 16000 {
				body["max_tokens"] = 16000
			}
		} else {
			budget := anthropicThinkingBudget(level)
			body["thinking"] = map[string]any{
				"type":          "enabled",
				"budget_tokens": budget,
			}
			// Ensure max_tokens accommodates thinking budget + response
			if maxTok, ok := body["max_tokens"].(int); !ok || maxTok < budget+4096 {
				body["max_tokens"] = budget + 8192
			}
		}
	}

	if tools, ok := body["tools"].([]map[string]any); ok && len(tools) > 0 {
		if tc := anthropicToolChoice(req.Options[OptToolChoice]); tc != nil {
			tcType, _ := tc["type"].(string)
			_, thinkingEnabled := body["thinking"]
			if !thinkingEnabled || (tcType != "any" && tcType != "tool") {
				body["tool_choice"] = tc
			}
		}
	}

	return body
}

func anthropicToolChoice(raw any) map[string]any {
	switch v := raw.(type) {
	case string:
		switch v {
		case "required", "any":
			return map[string]any{"type": "any"}
		case "auto":
			return map[string]any{"type": "auto"}
		case "none":
			return map[string]any{"type": "none"}
		}
	case map[string]any:
		if len(v) > 0 {
			return v
		}
	}
	return nil
}

// anthropicSkipsTemperature reports whether the Messages API rejects sampling
// parameters for this model. Claude Opus/Sonnet 4.6+ return HTTP 400 when
// temperature (and top_p/top_k) are included; omit them entirely. Haiku 5+
// rejects them too, while Haiku 4.5 still accepts them. Handles both hyphenated
// (claude-opus-4-7) and dotted (anthropic/claude-opus-4.7) proxy model IDs.
func anthropicSkipsTemperature(model string) bool {
	m := strings.ToLower(modelFamily(model))
	if anthropicHaikuAtLeast5(m) {
		return true
	}
	for _, family := range []string{"claude-opus-", "claude-sonnet-"} {
		after, ok := strings.CutPrefix(m, family)
		if !ok {
			continue
		}

		major, rest, ok := parseLeadingInt(after)
		if !ok {
			continue
		}
		if major > 4 {
			return true
		}
		if major < 4 || len(rest) == 0 || (rest[0] != '-' && rest[0] != '.') {
			continue
		}

		minor, _, ok := parseLeadingInt(rest[1:])
		// Dated snapshots such as claude-sonnet-4-20250514 put an 8-digit
		// date in this position. Those are 4.0 models and still accept temperature.
		if ok && minor >= 6 && minor < 100 {
			return true
		}
	}
	return false
}

// parseLeadingInt parses a leading ASCII decimal integer from s and returns
// the value and the remaining suffix.
func parseLeadingInt(s string) (int, string, bool) {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0, s, false
	}
	n, err := strconv.Atoi(s[:i])
	if err != nil {
		return 0, s, false
	}
	return n, s[i:], true
}

// anthropicUsesAdaptiveThinking reports models that reject thinking.type=enabled
// and require thinking.type=adaptive. Opus 4.7+ and the Claude 5 family
// (Sonnet 5, Opus 5, Haiku 5, Fable, Mythos) return HTTP 400 for a manual budget.
func anthropicUsesAdaptiveThinking(model string) bool {
	m := strings.ToLower(model)
	if anthropicHaikuAtLeast5(m) {
		return true
	}
	if strings.Contains(m, "claude-fable") || strings.Contains(m, "claude-mythos") {
		return true
	}
	for _, family := range []string{"claude-opus-", "claude-sonnet-"} {
		after, ok := strings.CutPrefix(m, family)
		if !ok {
			continue
		}
		majorPart, afterMajor, hasMinor := strings.Cut(after, "-")
		major, err := strconv.Atoi(majorPart)
		if err != nil {
			continue
		}
		if major > 4 {
			return true
		}
		if major != 4 || !hasMinor {
			continue
		}
		minorPart, _, _ := strings.Cut(afterMajor, "-")
		minor, err := strconv.Atoi(minorPart)
		// Dated snapshots such as claude-sonnet-4-20250514 put an 8-digit
		// date in this position. Those are pre-4.5 models and still use
		// manual thinking.
		if err == nil && minor >= 7 && minor < 100 {
			return true
		}
	}
	return false
}

// anthropicHaikuAtLeast5 reports Claude Haiku 5 and newer. Haiku 4.5 (and its
// dated snapshots) still takes temperature and manual thinking budgets.
func anthropicHaikuAtLeast5(m string) bool {
	after, ok := strings.CutPrefix(m, "claude-haiku-")
	if !ok {
		return false
	}
	major, _, ok := parseLeadingInt(after)
	return ok && major >= 5
}

// anthropicManualThinking reports whether the body uses legacy
// thinking.type=enabled, which still needs the interleaved-thinking beta header.
func anthropicManualThinking(body map[string]any) bool {
	thinking, ok := body["thinking"].(map[string]any)
	if !ok {
		return false
	}
	typ, _ := thinking["type"].(string)
	return typ == "enabled"
}

func anthropicEffort(level string) string {
	switch level {
	case "low", "medium", "high", "xhigh", "max":
		return level
	default:
		return "high"
	}
}

// anthropicThinkingBudget maps a thinking level to a token budget.
func anthropicThinkingBudget(level string) int {
	switch level {
	case "low":
		return 4096
	case "medium":
		return 10000
	case "high":
		return 32000
	default:
		return 10000
	}
}
