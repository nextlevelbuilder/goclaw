package providers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// parseJSONResponse parses the CLI JSON output into a ChatResponse.
func parseJSONResponse(data []byte) (*ChatResponse, error) {
	// Try parsing as JSON array first (CLI may output all events as a single array).
	resp := parseJSONArray(data)

	// Fallback: CLI may output one JSON object per line.
	if resp == nil {
		for line := range bytes.SplitSeq(data, []byte("\n")) {
			line = bytes.TrimSpace(line)
			if len(line) == 0 {
				continue
			}
			resp = parseSingleJSONResult(line)
			if resp != nil {
				break
			}
		}
	}
	if resp != nil {
		if resp.FinishReason == "error" && strings.TrimSpace(resp.Content) == "" {
			if msg := strings.TrimSpace(cliResultError(data)); msg != "" {
				return nil, fmt.Errorf("claude-cli: result error: %s", msg)
			}
			return nil, fmt.Errorf("claude-cli: result error (no message)")
		}
		return resp, nil
	}

	// Last resort: treat entire output as text response
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return nil, fmt.Errorf("claude-cli: empty response")
	}
	return &ChatResponse{
		Content:      trimmed,
		FinishReason: "stop",
	}, nil
}

// parseJSONArray tries to parse data as a JSON array of CLI events, extracting
// the "result" event's text content and "assistant" event's text blocks.
func parseJSONArray(data []byte) *ChatResponse {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil
	}

	var events []json.RawMessage
	if err := json.Unmarshal(trimmed, &events); err != nil {
		return nil
	}

	var resultText string
	var assistantText strings.Builder
	var usage *Usage
	finishReason := "stop"

	for _, raw := range events {
		var ev struct {
			Type    string          `json:"type"`
			Subtype string          `json:"subtype,omitempty"`
			Result  string          `json:"result,omitempty"`
			Message json.RawMessage `json:"message,omitempty"`
			Usage   *cliUsage       `json:"usage,omitempty"`
			IsError bool            `json:"is_error,omitempty"`
		}
		if err := json.Unmarshal(raw, &ev); err != nil {
			continue
		}

		switch ev.Type {
		case "result":
			resultText = ev.Result
			if ev.Subtype == "error" || ev.IsError {
				finishReason = "error"
			}
			if ev.Usage != nil {
				usage = usageFromCLI(ev.Usage)
			}

		case "assistant":
			// Extract text from content blocks
			if ev.Message != nil {
				var msg cliStreamMsg
				if err := json.Unmarshal(ev.Message, &msg); err == nil {
					for _, block := range msg.Content {
						if block.Type == "text" {
							assistantText.WriteString(block.Text)
						}
					}
				}
			}
		}
	}

	// Prefer "result" text, fall back to concatenated assistant text blocks
	content := resultText
	if finishReason != "error" {
		if content == "" {
			content = assistantText.String()
		}
		if content == "" {
			return nil
		}
	}

	return &ChatResponse{
		Content:      content,
		FinishReason: finishReason,
		Usage:        usage,
	}
}

// parseSingleJSONResult tries to parse a single JSON line as a "result" event.
func parseSingleJSONResult(line []byte) *ChatResponse {
	var resp cliJSONResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil
	}
	if resp.Type != "result" {
		return nil
	}
	cr := &ChatResponse{
		Content:      resp.Result,
		FinishReason: "stop",
	}
	if resp.Subtype == "error" || resp.IsError {
		cr.FinishReason = "error"
	}
	if resp.Usage != nil {
		cr.Usage = usageFromCLI(resp.Usage)
	}
	return cr
}

// cliResultError returns the message of a failed "result" event in the CLI
// output (JSON array or one object per line), or "" if there is none.
func cliResultError(data []byte) string {
	var events []json.RawMessage
	if err := json.Unmarshal(bytes.TrimSpace(data), &events); err != nil {
		for line := range bytes.SplitSeq(data, []byte("\n")) {
			events = append(events, line)
		}
	}
	for _, raw := range events {
		var ev cliStreamEvent
		if err := json.Unmarshal(raw, &ev); err != nil || ev.Type != "result" {
			continue
		}
		if ev.Subtype != "error" && !ev.IsError {
			continue
		}
		// Prefer ev.Error (result may be empty for usage/rate limit errors).
		if ev.Error != "" {
			return ev.Error
		}
		return ev.Result
	}
	return ""
}

// extractStreamContent extracts text and thinking from a stream message.
func extractStreamContent(msg *cliStreamMsg) (text, thinking string) {
	var textBuf, thinkBuf strings.Builder
	for _, block := range msg.Content {
		switch block.Type {
		case "text":
			textBuf.WriteString(block.Text)
		case "thinking":
			thinkBuf.WriteString(block.Thinking)
		}
	}
	return textBuf.String(), thinkBuf.String()
}
