package providers

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

func (p *AnthropicProvider) ChatStream(ctx context.Context, req ChatRequest, onChunk func(StreamChunk)) (*ChatResponse, error) {
	cfg := p.retryConfig
	if cfg.Attempts <= 0 {
		cfg.Attempts = 1
	}

	var lastErr error
	for attempt := 1; attempt <= cfg.Attempts; attempt++ {
		result, emitted, err := p.chatStreamOnce(ctx, req, onChunk)
		if err == nil {
			return result, nil
		}
		lastErr = err

		// Anthropic can accept the request (HTTP 200) and then report a transient
		// failure such as overloaded_error as an SSE `error` event. Retry those only
		// while nothing user-visible has been streamed yet, so text/thinking chunks
		// are never duplicated.
		if emitted || !IsRetryableError(err) || attempt == cfg.Attempts {
			return result, err
		}

		delay := computeDelay(cfg, attempt, err)
		if hook := retryHookFromContext(ctx); hook != nil {
			hook(attempt, cfg.Attempts, err)
		}
		select {
		case <-ctx.Done():
			return result, ctx.Err()
		case <-time.After(delay):
		}
	}

	return nil, lastErr
}

func (p *AnthropicProvider) chatStreamOnce(ctx context.Context, req ChatRequest, onChunk func(StreamChunk)) (*ChatResponse, bool, error) {
	model := resolveAnthropicModel(req.Model, p.defaultModel, p.registry)
	// stripThinking: when true, drop reasoning tokens from user-visible output.
	// Billing counters (thinkingChars → Usage.ThinkingTokens) and tool-passback
	// RawAssistantContent remain untouched so billing and Anthropic's thinking
	// block replay continue to work.
	stripThinking, _ := req.Options[OptStripThinking].(bool)

	body := p.buildRequestBody(model, req, true)
	body = ApplyMiddlewares(body, p.middlewares, p.middlewareConfig(model, req))

	respBody, err := p.doRequest(ctx, body)
	if err != nil {
		return nil, false, err
	}
	// Wrap respBody so ctx cancellation closes the socket, unblocking bufio.Scanner.
	cb := NewCtxBody(ctx, respBody)
	defer cb.Close()

	result := &ChatResponse{FinishReason: "stop"}
	emitted := false
	if onChunk != nil {
		userOnChunk := onChunk
		onChunk = func(chunk StreamChunk) {
			if chunk.Content != "" || chunk.Thinking != "" {
				emitted = true
			}
			userOnChunk(chunk)
		}
	}
	// Accumulate raw JSON fragments for each tool call by index
	toolCallJSON := make(map[int]string)

	// Track content blocks for RawAssistantContent (needed for thinking block passback)
	var rawContentBlocks []json.RawMessage
	var currentBlockType string
	// Track thinking token count by accumulated chunk size
	thinkingChars := 0
	var thinkingSignature strings.Builder
	// Per-block text and signature. content_block_stop runs before
	// result.ThinkingSignature is assigned, and each thinking block needs its
	// own signature for tool-loop passback.
	var blockText strings.Builder
	var blockThinking strings.Builder
	var blockSignature strings.Builder
	var redactedData string

	sawMessageStop := false
	sawStopReason := false

	sse := NewSSEScanner(cb)
	for sse.Next() {
		if ctx.Err() != nil {
			return nil, emitted, ctx.Err()
		}
		data := sse.Data()

		switch sse.EventType() {
		case "message_start":
			var ev anthropicMessageStartEvent
			if err := json.Unmarshal([]byte(data), &ev); err == nil {
				if result.Usage == nil {
					result.Usage = &Usage{}
				}
				if ev.Message.Usage.InputTokens > 0 {
					result.Usage.PromptTokens = ev.Message.Usage.InputTokens
				}
				result.Usage.CacheCreationTokens = ev.Message.Usage.CacheCreationInputTokens
				result.Usage.CacheReadTokens = ev.Message.Usage.CacheReadInputTokens
			}

		case "content_block_start":
			var ev anthropicContentBlockStartEvent
			if err := json.Unmarshal([]byte(data), &ev); err == nil {
				blockText.Reset()
				blockThinking.Reset()
				blockSignature.Reset()
				redactedData = ev.ContentBlock.Data
				currentBlockType = ev.ContentBlock.Type
				if ev.ContentBlock.Type == "tool_use" {
					result.ToolCalls = append(result.ToolCalls, ToolCall{
						ID:        ev.ContentBlock.ID,
						Name:      strings.TrimSpace(ev.ContentBlock.Name),
						Arguments: make(map[string]any),
					})
				}
			}

		case "content_block_delta":
			var ev anthropicContentBlockDeltaEvent
			if err := json.Unmarshal([]byte(data), &ev); err == nil {
				switch ev.Delta.Type {
				case "text_delta":
					result.Content += ev.Delta.Text
					blockText.WriteString(ev.Delta.Text)
					if onChunk != nil {
						onChunk(StreamChunk{Content: ev.Delta.Text})
					}
				case "thinking_delta":
					// Always count raw thinking bytes for billing estimation
					// below, even when stripping user-visible output.
					thinkingChars += len(ev.Delta.Thinking)
					blockThinking.WriteString(ev.Delta.Thinking)
					if !stripThinking {
						result.Thinking += ev.Delta.Thinking
						if onChunk != nil {
							onChunk(StreamChunk{Thinking: ev.Delta.Thinking})
						}
					}
				case "input_json_delta":
					if len(result.ToolCalls) > 0 {
						idx := len(result.ToolCalls) - 1
						toolCallJSON[idx] += ev.Delta.PartialJSON
					}
				case "signature_delta":
					blockSignature.WriteString(ev.Delta.Signature)
					thinkingSignature.WriteString(ev.Delta.Signature)
				}
			}

		case "content_block_stop":
			// Reconstruct the complete content block for RawAssistantContent
			if currentBlockType != "" {
				block := p.buildRawBlock(currentBlockType, result, toolCallJSON, blockText.String(), blockThinking.String(), blockSignature.String(), redactedData)
				if block != nil {
					rawContentBlocks = append(rawContentBlocks, block)
				}
			}
			currentBlockType = ""

		case "message_delta":
			var ev anthropicMessageDeltaEvent
			if err := json.Unmarshal([]byte(data), &ev); err == nil {
				if ev.Delta.StopReason != "" {
					sawStopReason = true
					switch ev.Delta.StopReason {
					case "tool_use":
						result.FinishReason = "tool_calls"
					case "max_tokens", "model_context_window_exceeded":
						result.FinishReason = "length"
					case "refusal":
						result.FinishReason = "content_filter"
					default:
						result.FinishReason = "stop"
					}
				}
				if result.Content == "" && ev.Delta.StopDetails != nil && ev.Delta.StopDetails.Explanation != "" {
					result.Content = ev.Delta.StopDetails.Explanation
					if onChunk != nil {
						onChunk(StreamChunk{Content: ev.Delta.StopDetails.Explanation})
					}
				}
				if u := ev.Usage; u.OutputTokens > 0 || u.InputTokens > 0 ||
					u.CacheCreationInputTokens > 0 || u.CacheReadInputTokens > 0 {
					if result.Usage == nil {
						result.Usage = &Usage{}
					}
					// message_delta usage is cumulative. Some Anthropic-compatible
					// endpoints report the real input/cache counts here instead of
					// in message_start, so a non-zero value overrides it.
					if u.InputTokens > 0 {
						result.Usage.PromptTokens = u.InputTokens
					}
					if u.CacheCreationInputTokens > 0 {
						result.Usage.CacheCreationTokens = u.CacheCreationInputTokens
					}
					if u.CacheReadInputTokens > 0 {
						result.Usage.CacheReadTokens = u.CacheReadInputTokens
					}
					if u.OutputTokens > 0 {
						result.Usage.CompletionTokens = u.OutputTokens
					}
				}
			}

		case "error":
			var ev anthropicErrorEvent
			if err := json.Unmarshal([]byte(data), &ev); err == nil {
				return nil, emitted, fmt.Errorf("anthropic stream error: %s: %s", ev.Error.Type, ev.Error.Message)
			}

		case "message_stop":
			// Stream complete
			sawMessageStop = true
		}
	}

	if err := sse.Err(); err != nil {
		return result, emitted, fmt.Errorf("anthropic stream read error: %w", err)
	}

	// A clean EOF is not a completed reply. Anthropic streams signal completion
	// with message_stop, or with a stop_reason in message_delta when proxies omit
	// message_stop. Without either, the default FinishReason "stop" would present
	// a cut stream as complete.
	if !sawMessageStop && !sawStopReason {
		result.FinishReason = ""
		return result, emitted, fmt.Errorf("anthropic: stream ended before message_stop without stop_reason")
	}

	// Parse accumulated tool call JSON arguments
	for i, rawJSON := range toolCallJSON {
		if rawJSON != "" && i < len(result.ToolCalls) {
			args := make(map[string]any)
			if err := json.Unmarshal([]byte(rawJSON), &args); err != nil {
				result.ToolCalls[i].ParseError = fmt.Sprintf("malformed JSON (%d chars): %v", len(rawJSON), err)
			}
			result.ToolCalls[i].Arguments = args
		}
	}

	if result.Usage != nil {
		result.Usage.TotalTokens = result.Usage.PromptTokens + result.Usage.CompletionTokens
		// Estimate thinking tokens from accumulated character count (~4 chars per token)
		if thinkingChars > 0 {
			result.Usage.ThinkingTokens = thinkingChars / 4
		}
	}

	// Preserve raw content blocks for tool use passback
	if len(rawContentBlocks) > 0 && len(result.ToolCalls) > 0 {
		if b, err := json.Marshal(rawContentBlocks); err == nil {
			result.RawAssistantContent = b
		}
	}

	result.ThinkingSignature = thinkingSignature.String()

	if onChunk != nil {
		onChunk(StreamChunk{Done: true})
	}

	return result, emitted, nil
}
