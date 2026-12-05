package providers

import "slices"

import "strings"

// ReasoningCapability describes the supported reasoning levels for a model.
// The registry is intentionally narrow: only model families we can validate
// reliably get explicit entries.
type ReasoningCapability struct {
	Levels        []string `json:"levels,omitempty"`
	DefaultEffort string   `json:"default_effort,omitempty"`
	// ToolsIncompatibleWithReasoningEffort marks models whose
	// /v1/chat/completions endpoint rejects reasoning_effort when the request
	// also carries function tools (HTTP 400).
	ToolsIncompatibleWithReasoningEffort bool `json:"-"`
}

func (c *ReasoningCapability) Supports(level string) bool {
	if c == nil || level == "" {
		return false
	}
	return slices.Contains(c.Levels, level)
}

type reasoningCapabilityEntry struct {
	id         string
	capability ReasoningCapability
}

// GPT-6 and GPT-5.6 models also accept "max" (and most accept "ultra"); those
// stay out of Levels until their capability rollout explicitly enables them.
var reasoningCapabilityEntries = []reasoningCapabilityEntry{
	{id: "minimax-m3.1-flash", capability: ReasoningCapability{Levels: []string{"low", "medium", "high", "xhigh", "max"}, DefaultEffort: "max"}},
	{id: "minimax-m4", capability: ReasoningCapability{Levels: []string{"low", "medium", "high", "xhigh", "max"}, DefaultEffort: "max"}},
	{id: "gpt-6.1-sol", capability: ReasoningCapability{Levels: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "low"}},
	{id: "gpt-6.1-terra", capability: ReasoningCapability{Levels: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "low"}},
	{id: "gpt-6-astra", capability: ReasoningCapability{Levels: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "low"}},
	{id: "gpt-6-sol", capability: ReasoningCapability{Levels: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "medium"}},
	{id: "gpt-6-luna", capability: ReasoningCapability{Levels: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "medium"}},
	// TODO: flag the other GPT-5.6/6.x entries too once their chat/completions
	// endpoint is confirmed to reject reasoning_effort with function tools.
	{id: "gpt-5.6-sol", capability: ReasoningCapability{Levels: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "low", ToolsIncompatibleWithReasoningEffort: true}},
	{id: "gpt-5.6-terra", capability: ReasoningCapability{Levels: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "medium"}},
	{id: "gpt-5.6-luna", capability: ReasoningCapability{Levels: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "medium"}},
	{id: "gpt-5.5", capability: ReasoningCapability{Levels: []string{"none", "low", "medium", "high", "xhigh"}, DefaultEffort: "medium"}},
	{id: "gpt-5.4-mini", capability: ReasoningCapability{Levels: []string{"none", "low", "medium", "high", "xhigh"}, DefaultEffort: "none"}},
	{id: "gpt-5-mini", capability: ReasoningCapability{Levels: []string{"none", "low", "medium", "high", "xhigh"}, DefaultEffort: "none"}},
	{id: "gpt-5.4", capability: ReasoningCapability{Levels: []string{"none", "low", "medium", "high", "xhigh"}, DefaultEffort: "none"}},
	{id: "gpt-5.3-codex-spark", capability: ReasoningCapability{Levels: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "medium"}},
	{id: "gpt-5.3-codex", capability: ReasoningCapability{Levels: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "medium"}},
	{id: "gpt-5.2-codex", capability: ReasoningCapability{Levels: []string{"low", "medium", "high", "xhigh"}, DefaultEffort: "medium"}},
	{id: "gpt-5.2", capability: ReasoningCapability{Levels: []string{"none", "low", "medium", "high", "xhigh"}, DefaultEffort: "none"}},
	{id: "gpt-5.1-codex-max", capability: ReasoningCapability{Levels: []string{"none", "medium", "high", "xhigh"}, DefaultEffort: "none"}},
	{id: "gpt-5.1-codex-mini", capability: ReasoningCapability{Levels: []string{"low", "medium", "high"}, DefaultEffort: "medium"}},
	{id: "gpt-5.1-codex", capability: ReasoningCapability{Levels: []string{"low", "medium", "high"}, DefaultEffort: "medium"}},
	{id: "gpt-5.1", capability: ReasoningCapability{Levels: []string{"none", "low", "medium", "high"}, DefaultEffort: "none"}},
	{id: "gpt-5-codex-mini", capability: ReasoningCapability{Levels: []string{"low", "medium", "high"}, DefaultEffort: "medium"}},
	{id: "gpt-5-codex", capability: ReasoningCapability{Levels: []string{"low", "medium", "high"}, DefaultEffort: "medium"}},
	{id: "gpt-5", capability: ReasoningCapability{Levels: []string{"minimal", "low", "medium", "high"}, DefaultEffort: "medium"}},
}

func LookupReasoningCapability(model string) *ReasoningCapability {
	normalized := normalizeReasoningModel(model)
	if normalized == "" {
		return nil
	}
	for _, entry := range reasoningCapabilityEntries {
		if normalized == entry.id {
			capability := entry.capability
			capability.Levels = append([]string(nil), capability.Levels...)
			return &capability
		}
	}
	return nil
}

func normalizeReasoningModel(model string) string {
	normalized := strings.ToLower(strings.TrimSpace(model))
	if normalized == "" {
		return ""
	}
	if idx := strings.LastIndex(normalized, "/"); idx >= 0 {
		normalized = normalized[idx+1:]
	}
	return normalized
}
