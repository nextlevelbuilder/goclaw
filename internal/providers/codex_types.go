package providers

import "encoding/json"

// Wire types for the OpenAI Responses API (Codex flow).

type codexAPIResponse struct {
	ID     string            `json:"id"`
	Object string            `json:"object"`
	Model  string            `json:"model"`
	Output []codexItem       `json:"output"`
	Usage  *codexUsage       `json:"usage,omitempty"`
	Status string            `json:"status"`
	Error  *codexErrorDetail `json:"error,omitempty"` // set when status="failed"
}

type codexErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type codexItem struct {
	ID           string         `json:"id"`
	Type         string         `json:"type"` // "message", "function_call", "reasoning", "image_generation_call"
	Role         string         `json:"role,omitempty"`
	Phase        string         `json:"phase,omitempty"` // gpt-5.3-codex: "commentary" or "final_answer"
	Content      []codexContent `json:"content,omitempty"`
	CallID       string         `json:"call_id,omitempty"`
	Name         string         `json:"name,omitempty"`
	Arguments    string         `json:"arguments,omitempty"`
	Summary      []codexSummary `json:"summary,omitempty"`
	OutputFormat string         `json:"output_format,omitempty"` // image_generation_call: "png", "jpeg", "webp"
	Result       string         `json:"result,omitempty"`        // image_generation_call: base64 final image
}

type codexContent struct {
	Type    string `json:"type"` // "output_text", "refusal"
	Text    string `json:"text"`
	Refusal string `json:"refusal,omitempty"`
}

// visibleText returns the assistant-visible text of a message content part.
// A refusal carries its explanation in the refusal field instead of text.
func (c codexContent) visibleText() string {
	switch c.Type {
	case "output_text":
		return c.Text
	case "refusal":
		return c.Refusal
	}
	return ""
}

type codexSummary struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type codexUsage struct {
	InputTokens         int                       `json:"input_tokens"`
	OutputTokens        int                       `json:"output_tokens"`
	TotalTokens         int                       `json:"total_tokens"`
	InputTokensDetails  *codexInputTokensDetails  `json:"input_tokens_details,omitempty"`
	PromptTokensDetails *codexInputTokensDetails  `json:"prompt_tokens_details,omitempty"`
	OutputTokensDetails *codexOutputTokensDetails `json:"output_tokens_details,omitempty"`
}

type codexInputTokensDetails struct {
	CachedTokens int `json:"cached_tokens"`
}

type codexOutputTokensDetails struct {
	ReasoningTokens int `json:"reasoning_tokens"`
}

// SSE streaming types

type codexSSEEvent struct {
	Type              string            `json:"type"`
	Delta             string            `json:"delta,omitempty"`
	Text              string            `json:"text,omitempty"`
	Refusal           string            `json:"refusal,omitempty"` // response.refusal.done
	ItemID            string            `json:"item_id,omitempty"`
	OutputIndex       int               `json:"output_index,omitempty"`
	ContentIndex      int               `json:"content_index,omitempty"`
	Item              *codexItem        `json:"item,omitempty"`
	Part              *codexContentPart `json:"part,omitempty"`
	Response          *codexAPIResponse `json:"response,omitempty"`
	OutputFormat      string            `json:"output_format,omitempty"`       // response.image_generation_call.partial_image
	PartialImageB64   string            `json:"partial_image_b64,omitempty"`   // response.image_generation_call.partial_image
	PartialImageIndex int               `json:"partial_image_index,omitempty"` // response.image_generation_call.partial_image
	Code              json.RawMessage   `json:"code,omitempty"`                // error
	Message           string            `json:"message,omitempty"`             // error
	Error             json.RawMessage   `json:"error,omitempty"`               // error (nested form)
}

type codexToolCallAcc struct {
	seq     int // order in which the item was first seen in the stream
	callID  string
	name    string
	rawArgs string
}

type codexContentPart struct {
	Type    string `json:"type"`
	Text    string `json:"text,omitempty"`
	Refusal string `json:"refusal,omitempty"`
}
