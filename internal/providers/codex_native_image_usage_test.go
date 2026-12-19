package providers

import (
	"strings"
	"testing"
)

func TestParseNativeImageResponse_UsageDetails(t *testing.T) {
	const usage = `{"input_tokens":100,"output_tokens":40,"total_tokens":140,"input_tokens_details":{"cached_tokens":60},"output_tokens_details":{"reasoning_tokens":25}}`
	const item = `{"type":"image_generation_call","output_format":"png","result":"aW1n"}`
	bodies := map[string]string{
		"json": `{"output":[` + item + `],"usage":` + usage + `}`,
		"sse":  "data: " + `{"type":"response.completed","response":{"output":[` + item + `],"usage":` + usage + `}}` + "\n\n",
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			res, err := parseNativeImageResponse([]byte(body))
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if res.Usage == nil {
				t.Fatal("Usage is nil")
			}
			if res.Usage.CacheReadTokens != 60 || res.Usage.ThinkingTokens != 25 || !res.Usage.PromptTokensIncludeCachedSegments {
				t.Errorf("CacheReadTokens=%d ThinkingTokens=%d IncludeCached=%v, want 60 25 true",
					res.Usage.CacheReadTokens, res.Usage.ThinkingTokens, res.Usage.PromptTokensIncludeCachedSegments)
			}
		})
	}
}

func TestParseNativeImageResponse_SSEErrors(t *testing.T) {
	cases := map[string]struct{ event, want string }{
		"response.failed": {
			event: `{"type":"response.failed","response":{"status":"failed","error":{"code":"moderation_blocked","message":"request was rejected by the safety system"}}}`,
			want:  "codex: response failed: request was rejected by the safety system",
		},
		"error": {
			event: `{"type":"error","code":"rate_limit_exceeded","message":"Rate limit reached"}`,
			want:  "codex: stream error: Rate limit reached",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := parseNativeImageResponse([]byte("data: " + tc.event + "\n\n"))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}
