package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nextlevelbuilder/goclaw/internal/providers"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

// MediaProviderEntry represents a single provider in an ordered fallback chain.
type MediaProviderEntry struct {
	ProviderID string         `json:"provider_id,omitempty"` // UUID for tracing (optional)
	Provider   string         `json:"provider"`              // name for registry.Get()
	Model      string         `json:"model"`
	Enabled    bool           `json:"enabled"`
	Timeout    int            `json:"timeout"`          // seconds, default 600 (10 min — image/video gen is slow)
	MaxRetries int            `json:"max_retries"`      // default 1 (image gen rarely succeeds on retry)
	Params     map[string]any `json:"params,omitempty"` // provider-specific config
}

// mediaProviderChain is the settings JSON structure for media tools.
// Only supports chain format: {"providers":[...]}.
// Legacy flat format is auto-migrated at startup (see cmd/gateway_builtin_tools.go).
type mediaProviderChain struct {
	Providers []MediaProviderEntry `json:"providers,omitempty"`
}

// applyDefaults fills in zero-value fields with sensible defaults.
//
// Timeout: 600s (10 min). Native image_generation on gpt-image-2 can legitimately
// take 4-8 min for complex prompts with heavy in-image text (e.g. infographics).
// 120s — the old default — routinely truncated real work mid-generation and
// surfaced as 'context deadline exceeded'. Lowering this risks re-introducing
// that footgun; operators can still set a tighter value explicitly.
//
// MaxRetries: 1. Image generation is stateful per upstream run — a mid-flight
// timeout leaves orphan server-side work. Retrying a fresh generation (new
// upstream run) doubles cost and rarely succeeds where the first attempt timed
// out. Surface the failure fast so the user can adjust the timeout.
func (e *MediaProviderEntry) applyDefaults() {
	if e.Timeout <= 0 {
		e.Timeout = 600
	}
	if e.MaxRetries <= 0 {
		e.MaxRetries = 1
	}
}

// ResolveMediaProviderChain parses builtin_tools.settings for a media tool and
// returns an ordered list of enabled provider entries. Falls back to hardcoded
// defaults when no user-configured chain exists, or when none of its providers
// is registered.
//
// Resolution priority:
//  1. Per-agent config override (provider/model from context) — wrapped as single entry
//  2. builtin_tools.settings (new chain format or legacy flat format)
//  3. Hardcoded default chain for the tool
func ResolveMediaProviderChain(
	ctx context.Context,
	toolName string,
	perAgentProvider, perAgentModel string,
	defaultPriority []string,
	defaultModels map[string]string,
	registry *providers.Registry,
) []MediaProviderEntry {
	// 1. Per-agent override takes highest priority
	if perAgentProvider != "" {
		model := perAgentModel
		if model == "" {
			model = defaultModels[perAgentProvider]
		}
		entry := MediaProviderEntry{
			Provider: perAgentProvider,
			Model:    model,
			Enabled:  true,
		}
		entry.applyDefaults()
		return []MediaProviderEntry{entry}
	}

	// 2. Parse from builtin_tools.settings
	if settings := BuiltinToolSettingsFromCtx(ctx); settings != nil {
		if raw, ok := settings[toolName]; ok && len(raw) > 0 {
			chain := parseChainSettings(raw, defaultModels)
			if available := registeredEntries(ctx, toolName, chain, registry); len(available) > 0 {
				return available
			}
			if len(chain) > 0 {
				// Do not fall back to a provider that was switched off for this tool.
				disabled := disabledProviders(raw)
				fallback := slices.DeleteFunc(
					buildDefaultChain(ctx, defaultPriority, defaultModels, registry),
					func(e MediaProviderEntry) bool { return disabled[e.Provider] },
				)
				if len(fallback) == 0 {
					// Keep the configured chain, so the error names its provider.
					return chain
				}
				slog.Warn("media_chain: no configured provider is registered, using defaults", "tool", toolName)
				return fallback
			}
		}
	}

	// 3. Hardcoded default chain — use first available provider
	return buildDefaultChain(ctx, defaultPriority, defaultModels, registry)
}

// registeredEntries returns the entries whose provider is registered.
func registeredEntries(ctx context.Context, toolName string, chain []MediaProviderEntry, registry *providers.Registry) []MediaProviderEntry {
	var available []MediaProviderEntry
	for _, e := range chain {
		if _, err := registry.Get(ctx, e.Provider); err != nil {
			slog.Warn("media_chain: configured provider not registered, skipping",
				"tool", toolName, "provider", e.Provider)
			continue
		}
		available = append(available, e)
	}
	return available
}

// disabledProviders returns the names of the providers that the settings JSON
// lists only as disabled.
func disabledProviders(raw []byte) map[string]bool {
	var chain mediaProviderChain
	if err := json.Unmarshal(raw, &chain); err != nil {
		return nil // parseChainSettings already logged it
	}
	disabled := make(map[string]bool)
	for _, e := range chain.Providers {
		if !e.Enabled {
			disabled[e.Provider] = true
		}
	}
	for _, e := range chain.Providers {
		if e.Enabled {
			delete(disabled, e.Provider)
		}
	}
	return disabled
}

// parseChainSettings parses the settings JSON into a chain, handling both new
// and legacy formats. Returns nil if parsing fails or result is empty.
func parseChainSettings(raw []byte, defaultModels map[string]string) []MediaProviderEntry {
	var chain mediaProviderChain
	if err := json.Unmarshal(raw, &chain); err != nil {
		slog.Warn("media_chain: failed to parse settings", "error", err)
		return nil
	}

	var result []MediaProviderEntry
	for _, e := range chain.Providers {
		if !e.Enabled {
			continue
		}
		if e.Provider == "" {
			continue
		}
		if e.Model == "" {
			e.Model = defaultModels[e.Provider]
		}
		e.applyDefaults()
		result = append(result, e)
	}
	return result
}

// buildDefaultChain creates a chain from the hardcoded priority list of
// provider types, including only providers that are currently registered.
// Within a type, the provider named after it comes first.
func buildDefaultChain(
	ctx context.Context,
	priority []string,
	defaultModels map[string]string,
	registry *providers.Registry,
) []MediaProviderEntry {
	namesByKey := make(map[string][]string)
	for _, name := range registry.List(ctx) {
		p, err := registry.Get(ctx, name)
		if err != nil {
			continue
		}
		key := defaultChainKey(name, p)
		if name == key {
			namesByKey[key] = slices.Insert(namesByKey[key], 0, name)
		} else {
			namesByKey[key] = append(namesByKey[key], name)
		}
	}

	var chain []MediaProviderEntry
	for _, key := range priority {
		for _, name := range namesByKey[key] {
			entry := MediaProviderEntry{
				Provider: name,
				Model:    defaultModels[key],
				Enabled:  true,
			}
			entry.applyDefaults()
			chain = append(chain, entry)
		}
	}
	return chain
}

// defaultChainKey returns the key of a provider in the default priority and
// model tables: its known type, or else its exact name. It does not guess from
// a name prefix as ResolveProviderType does: a provider called "gemini-proxy"
// may be another service, and its key must not go to Google by default.
// Coding plans also count only by name, because they offer a limited model list
// that may not include the default media models.
func defaultChainKey(name string, p providers.Provider) string {
	if tp, ok := p.(typedProvider); ok {
		switch tp.ProviderType() {
		case store.ProviderBailian, store.ProviderBytePlusCoding:
			return name
		}
	}
	if mt := knownMediaType(p); mt != "" {
		return mt
	}
	return name
}

// ChainCallFn is the function signature for provider-specific API calls.
// Receives the credential provider, provider name, model, and params.
type ChainCallFn func(ctx context.Context, cp credentialProvider, providerName, model string, params map[string]any) ([]byte, *providers.Usage, error)

// ChainResult holds the result of ExecuteWithChain.
type ChainResult struct {
	Data     []byte
	Usage    *providers.Usage
	Provider string
	Model    string
}

// ExecuteWithChain tries each provider in the chain sequentially.
// For each provider, it retries up to MaxRetries times (with the configured timeout).
// Returns the first successful result or the last error encountered.
// A budget refusal ends the chain immediately: see the check inside the retry loop.
func ExecuteWithChain(
	ctx context.Context,
	chain []MediaProviderEntry,
	registry *providers.Registry,
	fn ChainCallFn,
) (*ChainResult, error) {
	if len(chain) == 0 {
		return nil, fmt.Errorf("no providers configured")
	}

	var lastErr error
	for _, entry := range chain {
		p, err := registry.Get(ctx, entry.Provider)
		if err != nil {
			slog.Warn("media_chain: provider not found, skipping",
				"provider", entry.Provider, "error", err)
			lastErr = fmt.Errorf("provider %q not available", entry.Provider)
			continue
		}

		// Wrap Codex pool-base providers in a ChatGPTOAuthRouter so that
		// _native_provider delivers pool-aware image generation to callProvider.
		// Solo Codex providers (no routing defaults) pass through unchanged.
		p = wrapPoolProvider(ctx, registry, entry.Provider, p)

		// credentialProvider is optional — providers that don't expose static
		// credentials (e.g. OAuth-based CodexProvider) pass nil and each
		// callProvider falls back to using the provider's Chat() API.
		cp, _ := p.(credentialProvider)

		// Inject resolved provider type and the raw provider object into params so
		// callProvider can route correctly. Clone params to avoid mutating entry config.
		resolvedType := ResolveProviderType(p)
		if resolvedType == "minimax" && isMinimaxH3Image(entry.Model) {
			entry.Timeout = max(entry.Timeout, 600)
			entry.MaxRetries = 1
		}
		callParams := make(map[string]any, len(entry.Params)+2)
		maps.Copy(callParams, entry.Params)
		callParams["_provider_type"] = resolvedType
		// "_native_provider" carries the providers.Provider instance so callProvider
		// can type-assert to NativeImageProvider without a separate registry lookup.
		callParams["_native_provider"] = p

		// Retry loop for this provider
		for attempt := 1; attempt <= entry.MaxRetries; attempt++ {
			timeoutCtx, cancel := context.WithTimeout(ctx, time.Duration(entry.Timeout)*time.Second)

			data, usage, callErr := fn(timeoutCtx, cp, entry.Provider, entry.Model, callParams)
			cancel()

			if callErr == nil {
				return &ChainResult{
					Data:     data,
					Usage:    usage,
					Provider: entry.Provider,
					Model:    entry.Model,
				}, nil
			}

			lastErr = callErr

			// A submitted H3 generation can complete and be billed after a disconnect.
			// Retrying or falling through to another provider could generate twice.
			if errors.Is(callErr, errMinimaxH3Submitted) {
				return nil, callErr
			}

			// A budget refusal is a decision about this payload, not a sick
			// provider: falling through would hand the same bytes to the next
			// entry and bill them there instead.
			if isBudgetRefusal(callErr) {
				slog.Warn("media_chain: budget refused the payload, not falling through",
					"provider", entry.Provider, "model", entry.Model,
					"error", truncateError(callErr))
				return nil, callErr
			}

			// Don't retry on context cancellation (parent ctx cancelled)
			if ctx.Err() != nil {
				return nil, fmt.Errorf("context cancelled: %w", lastErr)
			}

			if attempt < entry.MaxRetries {
				slog.Warn("media_chain: attempt failed, retrying",
					"provider", entry.Provider, "model", entry.Model,
					"attempt", attempt, "max_retries", entry.MaxRetries,
					"error", truncateError(callErr))
			}
		}

		slog.Warn("media_chain: provider exhausted retries, moving to next",
			"provider", entry.Provider, "model", entry.Model,
			"max_retries", entry.MaxRetries, "error", truncateError(lastErr))
	}

	return nil, fmt.Errorf("all providers failed: %w", lastErr)
}

// maxMediaDownloadBytes is the maximum size for media file downloads (200 MB).
const maxMediaDownloadBytes = 200 * 1024 * 1024

// limitedReadAll reads up to maxMediaDownloadBytes from r, returning an error if the limit is exceeded.
func limitedReadAll(r io.Reader, maxBytes int64) ([]byte, error) {
	lr := io.LimitReader(r, maxBytes+1)
	data, err := io.ReadAll(lr)
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("response exceeds %d bytes limit", maxBytes)
	}
	return data, nil
}

// truncateError returns a short string representation of an error for logging.
func truncateError(err error) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	if len(s) > 200 {
		return s[:200] + "..."
	}
	return s
}

// GetParamString extracts a string param from the params map, returning fallback if not found.
func GetParamString(params map[string]any, key, fallback string) string {
	if params == nil {
		return fallback
	}
	if v, ok := params[key].(string); ok && v != "" {
		return v
	}
	return fallback
}

// GetParamBool extracts a bool param from the params map, returning fallback if not found.
func GetParamBool(params map[string]any, key string, fallback bool) bool {
	if params == nil {
		return fallback
	}
	if v, ok := params[key].(bool); ok {
		return v
	}
	return fallback
}

// GetParamInt extracts an int param from the params map, returning fallback if not found.
func GetParamInt(params map[string]any, key string, fallback int) int {
	if params == nil {
		return fallback
	}
	switch v := params[key].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case string:
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}

// typedProvider is optionally implemented by providers that carry their DB provider_type.
type typedProvider interface {
	ProviderType() string
}

// dbTypeToMediaType maps DB provider_type values to the media routing type
// used by callProvider switch statements.
var dbTypeToMediaType = map[string]string{
	"gemini_native":    "gemini",
	"openrouter":       "openrouter",
	"minimax_native":   "minimax",
	"dashscope":        "dashscope",
	"bailian":          "dashscope",
	"anthropic_native": "anthropic",
	"byteplus":         "byteplus",
	"byteplus_coding":  "byteplus",
}

// ResolveProviderType returns the media routing type for a provider.
// It first checks the provider's DB type (via typedProvider interface),
// then falls back to name-based heuristics for config-registered providers.
// Generic DB types like "openai_compat" are skipped in favor of name-based
// inference, since different openai_compat providers (OpenRouter, etc.)
// need different media API endpoints.
func ResolveProviderType(p providers.Provider) string {
	if mt := knownMediaType(p); mt != "" {
		return mt
	}
	// Fallback: infer from provider name (for config-registered and openai_compat providers)
	return providerTypeFromName(p.Name())
}

// knownMediaType returns the media routing type that the provider itself
// states, or "" when it has none or a generic one like "openai_compat".
func knownMediaType(p providers.Provider) string {
	if _, ok := p.(*providers.AnthropicProvider); ok {
		return "anthropic" // carries no provider_type
	}
	if tp, ok := p.(typedProvider); ok {
		return dbTypeToMediaType[tp.ProviderType()]
	}
	return ""
}

// wrapPoolProvider inspects the resolved provider and, when it is a
// *providers.CodexProvider whose RoutingDefaults indicate a multi-member pool
// (round_robin or priority_order strategy), wraps it in a *ChatGPTOAuthRouter.
// The router satisfies NativeImageProvider, enabling pool-aware image generation
// inside callProvider without changing any caller of ExecuteWithChain.
//
// Wrap conditions (all must hold):
//  1. resolved is *providers.CodexProvider
//  2. codex.RoutingDefaults() is non-nil
//  3. strategy is round_robin or priority_order (OR extras ≥ 1)
//  4. tenant UUID is present in ctx (uuid.Nil → safe degrade, return original)
//  5. router.HasRegisteredProviders() is true (broken router guard)
//
// Returns resolved unchanged for every other case.
func wrapPoolProvider(ctx context.Context, reg *providers.Registry, entryProvider string, resolved providers.Provider) providers.Provider {
	codex, ok := resolved.(*providers.CodexProvider)
	if !ok {
		return resolved
	}

	defaults := codex.RoutingDefaults()
	if defaults == nil {
		return resolved
	}

	// A pool needs at least one extra member to be worth wrapping; with zero
	// extras there is nothing to rotate or fail over to, so keep the bare
	// CodexProvider (skip router overhead for solo Codex entries).
	if len(defaults.ExtraProviderNames) == 0 {
		return resolved
	}

	tenantID := store.TenantIDFromContext(ctx)
	if tenantID.String() == "00000000-0000-0000-0000-000000000000" {
		// No tenant in context — cannot build a scoped router safely.
		return resolved
	}

	router := providers.NewChatGPTOAuthRouter(
		tenantID,
		reg,
		entryProvider,
		defaults.Strategy,
		defaults.ExtraProviderNames,
	)

	// Guard: if the router cannot resolve any member, injecting it would break
	// the image gen path. Fall back to the bare Codex provider.
	if !router.HasRegisteredProviders() {
		return resolved
	}

	return router
}

// providerTypeFromName infers provider type from naming patterns.
// Used as fallback when the provider doesn't carry its DB type.
func providerTypeFromName(name string) string {
	switch {
	case name == "gemini" || strings.HasPrefix(name, "gemini"):
		return "gemini"
	case name == "openrouter":
		return "openrouter"
	case name == "minimax" || strings.HasPrefix(name, "minimax"):
		return "minimax"
	case name == "alibaba" || strings.HasPrefix(name, "alibaba-") ||
		name == "dashscope" || strings.HasPrefix(name, "dashscope-") ||
		name == "bailian" || strings.HasPrefix(name, "bailian-") ||
		name == "alicloud" || strings.HasPrefix(name, "alicloud-"):
		return "dashscope"
	case name == "openai" || strings.HasPrefix(name, "openai-"):
		return "openai"
	case name == "anthropic":
		return "anthropic"
	case name == "byteplus" || strings.HasPrefix(name, "byteplus"):
		return "byteplus"
	case name == "yescale":
		return "openai"
	default:
		return "openai_compat"
	}
}
