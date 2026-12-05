package providers

import (
	"net/url"
	"strings"
)

func miniMaxSupportsReasoningEffort(model string) bool {
	return strings.EqualFold(model, "MiniMax-M4") || strings.EqualFold(model, "MiniMax-M3.1-Flash")
}

// isMiniMaxEndpoint keeps native-only wire options away from gateways and
// unrelated OpenAI-compatible providers, even when their display name matches.
func (p *OpenAIProvider) isMiniMaxEndpoint() bool {
	if p.providerType == "minimax_native" {
		return true
	}
	u, err := url.Parse(p.apiBase)
	if err != nil {
		return false
	}
	switch u.Hostname() {
	case "api.minimax.io", "api.minimax.cn", "api.minimaxi.com":
		return true
	}
	return false
}
