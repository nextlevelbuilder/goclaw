package http

import (
	"net/url"
	"slices"
	"strings"

	"github.com/nextlevelbuilder/goclaw/internal/modelsdev"
	"github.com/nextlevelbuilder/goclaw/internal/providers"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

// catalogProviderByType maps a provider type to the models.dev provider behind
// its default endpoint. Types that are absent (atlascloud, yescale, api_route,
// byteplus_coding) are not in models.dev and are listed live.
var catalogProviderByType = map[string]string{
	store.ProviderAnthropicNative: "anthropic",
	store.ProviderOpenAICompat:    "openai",
	store.ProviderGeminiNative:    "google",
	store.ProviderVertex:          "google-vertex",
	store.ProviderOpenRouter:      "openrouter",
	store.ProviderRequesty:        "requesty",
	store.ProviderAIMLAPI:         "aimlapi",
	store.ProviderGroq:            "groq",
	store.ProviderDeepSeek:        "deepseek",
	store.ProviderMistral:         "mistral",
	store.ProviderXAI:             "xai",
	store.ProviderMiniMax:         "minimax",
	store.ProviderCohere:          "cohere",
	store.ProviderPerplexity:      "perplexity",
	store.ProviderDashScope:       "alibaba",
	store.ProviderBailian:         "alibaba-coding-plan",
	store.ProviderZai:             "zai",
	store.ProviderZaiCoding:       "zai-coding-plan",
	store.ProviderOllamaCloud:     "ollama-cloud",
	store.ProviderNovita:          "novita-ai",
	store.ProviderBytePlus:        "byteplus",
	store.ProviderKimiCoding:      "kimi-code-plan-cn", // api.kimi.com
}

// catalogProviderByHost covers official hosts whose URL models.dev omits, or
// lists in a different form than GoClaw uses. Other endpoints are matched
// through the catalog's own URLs.
var catalogProviderByHost = map[string]string{
	"api.anthropic.com":                 "anthropic",
	"api.openai.com":                    "openai",
	"generativelanguage.googleapis.com": "google",
	"api.groq.com":                      "groq",
	"api.mistral.ai":                    "mistral",
	"api.x.ai":                          "xai",
	"api.cohere.ai":                     "cohere",
	"api.cohere.com":                    "cohere",
	"api.perplexity.ai":                 "perplexity",
	"api.minimax.io":                    "minimax",
	"api.minimax.cn":                    "minimax-cn",
	"api.minimaxi.com":                  "minimax-cn",
}

// catalogDefaultModels lists models GoClaw uses when none is chosen. They lead
// the picker if the catalog still has them.
var catalogDefaultModels = map[string]string{
	store.ProviderMiniMax:    store.MiniMaxDefaultModel,
	store.ProviderZai:        store.ZaiDefaultModel,
	store.ProviderZaiCoding:  store.ZaiDefaultModel,
	store.ProviderNovita:     store.NovitaDefaultModel,
	store.ProviderBytePlus:   store.BytePlusDefaultModel,
	store.ProviderKimiCoding: store.KimiCodingDefaultModel,
	store.ProviderAIMLAPI:    providers.AIMLAPIDefaultModel,
}

// SetModelCatalog replaces the embedded models.dev snapshot with a catalog that
// is kept up to date. Must be called before serving requests (not thread-safe).
func (h *ProvidersHandler) SetModelCatalog(c *modelsdev.Catalog) {
	h.modelCatalog = c
}

// catalogProvider resolves the models.dev provider for a configured provider.
// catalogFirst is false when the endpoint is not the vendor's own (a proxy or
// an unknown host): its real model list is then better than the vendor's, which
// only serves as a fallback.
func (h *ProvidersHandler) catalogProvider(providerType, apiBase string) (id string, catalogFirst bool) {
	byType := catalogProviderByType[providerType]
	switch {
	case providerType == store.ProviderOllama:
		return "", false // lists what is installed locally
	case providerType == store.ProviderRequesty:
		return byType, false // managed policies exist only in Requesty's own API
	case providerType == store.ProviderVertex, apiBase == "":
		return byType, byType != ""
	}
	if u, err := url.Parse(apiBase); err == nil {
		if id := catalogProviderByHost[strings.ToLower(u.Hostname())]; id != "" {
			return id, true
		}
	}
	if id := h.modelCatalog.ProviderForBase(apiBase); id != "" {
		return id, true
	}
	if providerType == store.ProviderOpenAICompat {
		return "", false // an unknown endpoint says nothing about its vendor
	}
	return byType, false
}

// catalogModels returns a models.dev provider's current models as picker
// entries: GoClaw's default first, then newest first.
func (h *ProvidersHandler) catalogModels(providerType, catalogID string) []ModelInfo {
	models := []ModelInfo{}
	if catalogID == "" {
		return models
	}
	for _, m := range h.modelCatalog.Models(catalogID) {
		id := m.ID
		if providerType == store.ProviderVertex {
			if id = vertexOpenAIModelID(id); id == "" {
				continue
			}
		}
		models = append(models, ModelInfo{ID: id, Name: m.Name})
	}
	if len(models) == 0 {
		return models
	}
	if def := catalogDefaultModels[providerType]; def != "" {
		if i := slices.IndexFunc(models, func(m ModelInfo) bool { return m.ID == def }); i > 0 {
			m := models[i]
			models = slices.Insert(slices.Delete(models, i, i+1), 0, m)
		}
	}
	for _, media := range localMediaModels(providerType) {
		if !slices.ContainsFunc(models, func(m ModelInfo) bool { return m.ID == media.ID }) {
			models = append(models, media)
		}
	}
	return withReasoningCapabilities(models)
}

// vertexOpenAIModelID converts a models.dev Vertex ID to the "publisher/model"
// form Vertex's OpenAI-compatible endpoint needs. It returns "" for models that
// endpoint does not serve, such as Claude.
func vertexOpenAIModelID(id string) string {
	if strings.Contains(id, "/") {
		return id
	}
	if strings.HasPrefix(id, "gemini-") {
		return "google/" + id
	}
	return ""
}

// localMediaModels returns media models used by the image, video, music and TTS
// tools that models.dev does not list for the provider.
func localMediaModels(providerType string) []ModelInfo {
	switch providerType {
	case store.ProviderMiniMax:
		return []ModelInfo{
			// Image generation
			{ID: "MiniMax-H3-Image", Name: "MiniMax H3 Image"},
			{ID: "MiniMax-H3-Image-Highspeed", Name: "MiniMax H3 Image Highspeed"},
			{ID: "image-01", Name: "Image 01"},
			// Video generation
			{ID: "MiniMax-Hailuo-2.3", Name: "Hailuo Video 2.3"},
			{ID: "MiniMax-Hailuo-2", Name: "Hailuo Video 2"},
			{ID: "T2V-01-Director", Name: "T2V-01 Director"},
			// Music generation
			{ID: "music-2.5+", Name: "Music 2.5+"},
			{ID: "music-2.5", Name: "Music 2.5"},
			// TTS
			{ID: "speech-02-hd", Name: "Speech 02 HD"},
			{ID: "speech-02-turbo", Name: "Speech 02 Turbo"},
		}
	case store.ProviderDashScope:
		return []ModelInfo{
			// Image generation
			{ID: "wan2.6-image", Name: "Wan 2.6 Image"},
			{ID: "wan2.1-image", Name: "Wan 2.1 Image"},
			// Video generation
			{ID: "wan2.6-video", Name: "Wan 2.6 Video"},
		}
	default:
		return nil
	}
}

// claudeCLIModels returns the model aliases accepted by the Claude CLI.
func claudeCLIModels() []ModelInfo {
	return []ModelInfo{
		{ID: "sonnet", Name: "Sonnet"},
		{ID: "opus", Name: "Opus"},
		{ID: "haiku", Name: "Haiku"},
	}
}

// acpModels returns the model aliases for ACP-compatible coding agents.
func acpModels() []ModelInfo {
	return []ModelInfo{
		{ID: "claude", Name: "Claude"},
		{ID: "codex", Name: "Codex"},
		{ID: "gemini", Name: "Gemini"},
	}
}

// chatGPTOAuthModels returns models available via ChatGPT OAuth integration.
// Order and names follow the listed entries in the openai/codex model catalog
// (codex-rs/models-manager/models.json), with the default moved to the front.
// gpt-5.5 stays listed there, but OpenAI retired it for ChatGPT sign-in on
// 2026-10-14, so it is only reachable with an API key.
func chatGPTOAuthModels() []ModelInfo {
	return withReasoningCapabilities([]ModelInfo{
		{ID: providers.DefaultCodexModel, Name: "GPT-6.1-Sol"},
		{ID: "gpt-6-astra", Name: "GPT-6-Astra"},
		{ID: "gpt-6.1-terra", Name: "GPT-6.1 Terra"},
		{ID: "gpt-6-sol", Name: "GPT-6-Sol"},
		{ID: "gpt-6-luna", Name: "GPT-6-Luna"},
		{ID: "gpt-5.6-sol", Name: "GPT-5.6-Sol"},
		{ID: "gpt-5.6-terra", Name: "GPT-5.6-Terra"},
		{ID: "gpt-5.6-luna", Name: "GPT-5.6-Luna"},
	})
}
