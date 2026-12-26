package cmd

import (
	"errors"
	"strings"
	"testing"
)

func TestFormatAgentErrorHidesProviderPayload(t *testing.T) {
	t.Parallel()

	const secret = "sk-live-SECRETVALUE"
	cases := []struct {
		name   string
		err    error
		want   string
		forbid []string
	}{
		{
			name:   "usage limit type without http status",
			err:    errors.New(`llm call: openai-codex: {"type":"usage_limit_reached","api_key":"` + secret + `"}`),
			want:   "⚠️ API rate limit reached. Please try again later.",
			forbid: []string{secret, "usage_limit_reached", "api_key", "openai-codex", "{"},
		},
		{
			name:   "http 429 payload",
			err:    errors.New(`HTTP 429: {"error":{"message":"slow down","token":"` + secret + `"}}`),
			want:   "⚠️ API rate limit reached. Please try again later.",
			forbid: []string{secret, "slow down", "{"},
		},
		{
			name: "timeout before context-overflow heuristic",
			err:  errors.New("context deadline exceeded"),
			want: "⚠️ Request timed out. Please try again.",
		},
		{
			name: "overloaded",
			err:  errors.New("provider overloaded"),
			want: "⚠️ The AI service is temporarily overloaded. Please try again in a moment.",
		},
		{
			name:   "panic stack",
			err:    errors.New("run panic: runtime error: invalid memory address\ngoroutine 1 [running]:\nmain.main()\n\t/home/ops/.goclaw/secrets/key.json:12"),
			want:   "⚠️ Sorry, something went wrong processing your message. Please try again.",
			forbid: []string{"goroutine", "key.json", "invalid memory address"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := formatAgentError(tc.err)
			if got != tc.want {
				t.Fatalf("formatAgentError() = %q, want %q", got, tc.want)
			}
			for _, leak := range tc.forbid {
				if strings.Contains(got, leak) {
					t.Fatalf("formatAgentError leaked %q in %q", leak, got)
				}
			}
		})
	}
}
