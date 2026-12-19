package http

import (
	"context"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nextlevelbuilder/goclaw/internal/i18n"
	"github.com/nextlevelbuilder/goclaw/internal/providers"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

// ModelInfo is a normalized model entry returned by the list-models endpoint.
type ModelInfo struct {
	ID        string                         `json:"id"`
	Name      string                         `json:"name,omitempty"`
	Reasoning *providers.ReasoningCapability `json:"reasoning,omitempty"`
}

type ProviderModelsResponse struct {
	Models            []ModelInfo                    `json:"models"`
	ReasoningDefaults *store.ProviderReasoningConfig `json:"reasoning_defaults,omitempty"`
}

// handleListProviderModels proxies to the upstream provider API to list
// available models for the given provider.
//
//	GET /v1/providers/{id}/models
func (h *ProvidersHandler) handleListProviderModels(w http.ResponseWriter, r *http.Request) {
	locale := extractLocale(r)
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": i18n.T(locale, i18n.MsgInvalidID, "provider")})
		return
	}

	p, err := h.store.GetProvider(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": i18n.T(locale, i18n.MsgNotFound, "provider", id.String())})
		return
	}

	respond := func(models []ModelInfo) {
		writeJSON(w, http.StatusOK, ProviderModelsResponse{
			Models:            models,
			ReasoningDefaults: reasoningDefaultsForModels(p.Settings, models),
		})
	}

	// Claude CLI doesn't need an API key — return hardcoded models
	if p.ProviderType == store.ProviderClaudeCLI {
		respond(claudeCLIModels())
		return
	}

	if p.ProviderType == store.ProviderChatGPTOAuth {
		respond(chatGPTOAuthModels())
		return
	}

	// ACP agents don't need an API key — return hardcoded models
	if p.ProviderType == store.ProviderACP {
		respond(acpModels())
		return
	}

	// models.dev is the source for every provider it covers at its own endpoint.
	// Anything else (proxies, self-hosted, uncovered providers) is asked directly.
	apiBase := h.resolveAPIBase(p)
	catalogID, catalogFirst := h.catalogProvider(p.ProviderType, apiBase)
	catalog := h.catalogModels(p.ProviderType, catalogID)
	if catalogFirst && len(catalog) > 0 {
		respond(catalog)
		return
	}

	// Vertex credentials are a service-account JSON, not a bearer key, and its
	// endpoint has no OpenAI-style model listing: never send them upstream here.
	if p.ProviderType == store.ProviderVertex {
		respond(catalog)
		return
	}

	isOllama := p.ProviderType == store.ProviderOllama || p.ProviderType == store.ProviderOllamaCloud
	if p.APIKey == "" && !isOllama {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": i18n.T(locale, i18n.MsgRequired, "API key")})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), time.Duration(loadProviderRequestTimeoutSec(r.Context(), h.sysConfigStore))*time.Second)
	defer cancel()

	models, err := h.fetchLiveModels(ctx, p, apiBase)
	if err != nil {
		slog.Warn("providers.models", "provider", p.Name, "error", err)
	}
	if len(models) == 0 {
		// The provider may not support model listing; an empty list is not an error.
		respond(catalog)
		return
	}
	respond(models)
}

// fetchLiveModels asks the provider's own API which models it serves.
func (h *ProvidersHandler) fetchLiveModels(ctx context.Context, p *store.LLMProviderData, apiBase string) ([]ModelInfo, error) {
	var models []ModelInfo
	var err error
	switch p.ProviderType {
	case store.ProviderOllama, store.ProviderOllamaCloud:
		// Native /api/tags has richer metadata (parameter size, quantization, family).
		if apiBase == "" {
			apiBase = "http://localhost:11434"
		}
		return h.fetchOllamaModels(ctx, apiBase, p.APIKey)
	case store.ProviderAnthropicNative:
		models, err = fetchAnthropicModels(ctx, p.APIKey, apiBase)
	case store.ProviderGeminiNative:
		models, err = fetchGeminiModels(ctx, p.APIKey)
	case store.ProviderRequesty:
		models, err = fetchRequestyModels(ctx, openAIModelsAPIBase(p.ProviderType, apiBase), p.APIKey)
	default:
		// All other types use OpenAI-compatible /models endpoint
		models, err = fetchOpenAIModels(ctx, openAIModelsAPIBase(p.ProviderType, apiBase), p.APIKey, openAIModelsExtraHeaders(p.ProviderType))
	}
	if err != nil {
		return nil, err
	}
	// Gateways keep listing retired MiniMax text models; suggest current ones only.
	if p.ProviderType == store.ProviderMiniMax || p.ProviderType == store.ProviderOpenRouter {
		models = currentMiniMaxTextModels(models)
	}
	return withReasoningCapabilities(models), nil
}

func openAIModelsAPIBase(providerType, apiBase string) string {
	base := strings.TrimRight(apiBase, "/")
	if base != "" {
		return base
	}
	switch providerType {
	case store.ProviderAtlasCloud:
		return store.AtlasCloudDefaultAPIBase
	case store.ProviderAPIRoute:
		return store.APIRouteDefaultAPIBase
	case store.ProviderRequesty:
		return store.RequestyDefaultAPIBase
	case store.ProviderKimiCoding:
		return store.KimiCodingDefaultAPIBase
	default:
		return "https://api.openai.com/v1"
	}
}

func openAIModelsExtraHeaders(providerType string) map[string]string {
	if providerType != store.ProviderKimiCoding {
		return nil
	}
	return map[string]string{
		"User-Agent": store.KimiCodingRequiredUserAgent,
	}
}

func reasoningDefaultsForModels(
	settings []byte,
	models []ModelInfo,
) *store.ProviderReasoningConfig {
	if len(models) == 0 {
		return nil
	}
	for _, model := range models {
		if model.Reasoning != nil {
			return store.ParseProviderReasoningConfig(settings)
		}
	}
	return nil
}

func withReasoningCapabilities(models []ModelInfo) []ModelInfo {
	result := make([]ModelInfo, 0, len(models))
	for _, model := range models {
		next := model
		if next.Reasoning == nil {
			next.Reasoning = providers.LookupReasoningCapability(model.ID)
		}
		result = append(result, next)
	}
	return result
}
