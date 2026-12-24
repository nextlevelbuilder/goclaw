package http

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/nextlevelbuilder/goclaw/internal/modelsdev"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

const testModelsDevCatalog = `{
  "zai": {"api": "https://api.z.ai/api/paas/v4", "models": {
    "glm-5.4": {"id": "glm-5.4", "name": "GLM-5.4", "release_date": "2026-11-23"},
    "glm-5.3-flash": {"id": "glm-5.3-flash", "name": "GLM-5.3-Flash", "release_date": "2026-08-26"},
    "glm-5.2": {"id": "glm-5.2", "name": "GLM-5.2", "release_date": "2026-06-16"},
    "glm-4": {"id": "glm-4", "name": "GLM-4", "release_date": "2024-01-01", "status": "deprecated"}}},
  "zai-coding-plan": {"api": "https://api.z.ai/api/coding/paas/v4", "models": {
    "glm-5.4": {"id": "glm-5.4", "name": "GLM-5.4", "release_date": "2026-11-23"},
    "glm-5.3-flash": {"id": "glm-5.3-flash", "name": "GLM-5.3-Flash", "release_date": "2026-08-26"}}},
  "minimax": {"api": "https://api.minimax.io/anthropic/v1", "models": {
    "MiniMax-M4": {"id": "MiniMax-M4", "name": "MiniMax-M4", "release_date": "2026-12-03"},
    "MiniMax-M3.1-Flash": {"id": "MiniMax-M3.1-Flash", "name": "MiniMax-M3.1-Flash", "release_date": "2026-10-19"}}},
  "alibaba": {"api": "https://dashscope-intl.aliyuncs.com/compatible-mode/v1", "models": {
    "qwen4-max": {"id": "qwen4-max", "name": "Qwen4 Max", "release_date": "2026-11-16"}}},
  "alibaba-cn": {"api": "https://dashscope.aliyuncs.com/compatible-mode/v1", "models": {
    "qwen-cn": {"id": "qwen-cn", "name": "Qwen CN", "release_date": "2026-11-16"}}},
  "anthropic": {"models": {
    "claude-opus-5-5": {"id": "claude-opus-5-5", "name": "Claude Opus 5.5", "release_date": "2026-09-22"}}},
  "openai": {"models": {
    "gpt-6-sol": {"id": "gpt-6-sol", "name": "GPT-6 Sol", "release_date": "2026-09-01"}}},
  "google-vertex": {"models": {
    "gemini-4-neon": {"id": "gemini-4-neon", "name": "Gemini 4 Neon", "release_date": "2026-12-01"},
    "claude-opus-5-5@default": {"id": "claude-opus-5-5@default", "name": "Claude Opus 5.5", "release_date": "2026-09-22"},
    "xai/grok-4.7": {"id": "xai/grok-4.7", "name": "Grok 4.7", "release_date": "2026-10-01"}}}
}`

func testModelCatalog(t *testing.T, doc string) *modelsdev.Catalog {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(doc))
	}))
	defer srv.Close()
	catalog := modelsdev.New(modelsdev.Options{URL: srv.URL})
	if err := catalog.Refresh(t.Context()); err != nil {
		t.Fatalf("Refresh() error = %v", err)
	}
	return catalog
}

func listCatalogModels(t *testing.T, provider *store.LLMProviderData) (*httptest.ResponseRecorder, ProviderModelsResponse) {
	t.Helper()
	return listModelsWithCatalog(t, testModelsDevCatalog, provider)
}

func listModelsWithCatalog(t *testing.T, catalogDoc string, provider *store.LLMProviderData) (*httptest.ResponseRecorder, ProviderModelsResponse) {
	t.Helper()
	token := setupProvidersAdminToken(t)
	provider.BaseModel = store.BaseModel{ID: uuid.New()}
	provider.Name = "test"
	provider.Enabled = true
	providerStore := newMockProviderStore()
	if err := providerStore.CreateProvider(t.Context(), provider); err != nil {
		t.Fatalf("CreateProvider() error = %v", err)
	}
	handler := NewProvidersHandler(providerStore, newMockSecretsStore(), nil, "")
	handler.SetModelCatalog(testModelCatalog(t, catalogDoc))
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)
	result, code := ollamaModelsRequest(t, mux, provider.ID, token)
	return &httptest.ResponseRecorder{Code: code}, result
}

func modelIDs(models []ModelInfo) []string {
	ids := make([]string, 0, len(models))
	for _, m := range models {
		ids = append(ids, m.ID)
	}
	return ids
}

// forbidLiveRequests replaces the default client so that any attempt to ask a
// provider directly fails the test.
func forbidLiveRequests(t *testing.T) {
	t.Helper()
	original := http.DefaultClient
	http.DefaultClient = &http.Client{Transport: geminiModelsTransport(func(r *http.Request) (*http.Response, error) {
		t.Errorf("unexpected live request to %s", r.URL.Host)
		return nil, http.ErrHandlerTimeout
	})}
	t.Cleanup(func() { http.DefaultClient = original })
}

func TestListProviderModelsFromCatalog(t *testing.T) {
	forbidLiveRequests(t)

	for _, tt := range []struct {
		name, providerType, apiBase string
		want                        []string
	}{
		{"default first, then newest, no deprecated", store.ProviderZai, "", []string{"glm-5.3-flash", "glm-5.4", "glm-5.2"}},
		{"coding plan has its own list", store.ProviderZaiCoding, store.ZaiCodingDefaultAPIBase, []string{"glm-5.3-flash", "glm-5.4"}},
		{"openai_compat matched by URL", store.ProviderOpenAICompat, "https://api.z.ai/api/coding/paas/v4/", []string{"glm-5.4", "glm-5.3-flash"}},
		{"openai_compat without a base is OpenAI", store.ProviderOpenAICompat, "", []string{"gpt-6-sol"}},
		{"anthropic", store.ProviderAnthropicNative, "https://api.anthropic.com", []string{"claude-opus-5-5"}},
		{"region follows the base", store.ProviderDashScope, "https://dashscope.aliyuncs.com/compatible-mode/v1", []string{"qwen-cn", "wan2.6-image", "wan2.1-image", "wan2.6-video"}},
		{"media models are kept", store.ProviderMiniMax, store.MiniMaxDefaultAPIBase, []string{
			"MiniMax-M3.1-Flash", "MiniMax-M4",
			"MiniMax-H3-Image", "MiniMax-H3-Image-Highspeed", "image-01",
			"MiniMax-Hailuo-2.3", "MiniMax-Hailuo-2", "T2V-01-Director",
			"music-2.5+", "music-2.5", "speech-02-hd", "speech-02-turbo"}},
		{"vertex IDs carry a publisher", store.ProviderVertex, "", []string{"google/gemini-4-neon", "xai/grok-4.7"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			w, result := listCatalogModels(t, &store.LLMProviderData{ProviderType: tt.providerType, APIBase: tt.apiBase, APIKey: "key"})
			if w.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200", w.Code)
			}
			if got := modelIDs(result.Models); !slices.Equal(got, tt.want) {
				t.Fatalf("models = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestListProviderModelsCatalogKeepsReasoningMetadata(t *testing.T) {
	_, result := listCatalogModels(t, &store.LLMProviderData{ProviderType: store.ProviderMiniMax, APIKey: "key"})
	if len(result.Models) == 0 || result.Models[0].Reasoning == nil || result.Models[0].Reasoning.DefaultEffort != "max" {
		t.Fatalf("first model = %#v, want MiniMax Flash with reasoning metadata", result.Models)
	}
}

func TestListProviderModelsCustomBaseAsksEndpointFirst(t *testing.T) {
	var fail atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail.Load() {
			http.Error(w, "no", http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"proxy-model"}]}`))
	}))
	t.Cleanup(upstream.Close)

	for _, tt := range []struct {
		name, providerType string
		fail               bool
		want               []string
	}{
		{"live list wins", store.ProviderZai, false, []string{"proxy-model"}},
		{"catalog when the endpoint fails", store.ProviderZai, true, []string{"glm-5.3-flash", "glm-5.4", "glm-5.2"}},
		{"unknown compatible endpoint has no fallback", store.ProviderOpenAICompat, true, []string{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fail.Store(tt.fail)
			_, result := listCatalogModels(t, &store.LLMProviderData{ProviderType: tt.providerType, APIBase: upstream.URL, APIKey: "key"})
			if got := modelIDs(result.Models); !slices.Equal(got, tt.want) {
				t.Fatalf("models = %v, want %v", got, tt.want)
			}
		})
	}
}

// A Vertex "API key" is a service-account JSON. It must not be sent to an
// OpenAI-style endpoint even when the catalog (e.g. a trimmed mirror) has no
// Vertex models to answer with.
func TestListProviderModelsVertexNeverSendsCredentials(t *testing.T) {
	forbidLiveRequests(t)

	const catalogWithoutVertex = `{"openai": {"models": {"gpt-6-sol": {"id": "gpt-6-sol"}}}}`
	for _, apiBase := range []string{"", "https://vertex-proxy.test/v1"} {
		w, result := listModelsWithCatalog(t, catalogWithoutVertex, &store.LLMProviderData{
			ProviderType: store.ProviderVertex, APIBase: apiBase, APIKey: `{"type":"service_account"}`,
		})
		if w.Code != http.StatusOK || len(result.Models) != 0 {
			t.Errorf("base %q: status = %d, models = %v, want 200 and none", apiBase, w.Code, modelIDs(result.Models))
		}
	}
}

func TestListProviderModelsUncoveredProviderRequiresKey(t *testing.T) {
	w, _ := listCatalogModels(t, &store.LLMProviderData{ProviderType: store.ProviderYesScale})
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
}

// The mapped provider IDs are models.dev's; a typo or an upstream rename would
// silently empty a picker, so check them against the embedded snapshot.
func TestCatalogProviderIDsExistInEmbeddedSnapshot(t *testing.T) {
	catalog := modelsdev.New(modelsdev.Options{})
	for _, mapping := range []map[string]string{catalogProviderByType, catalogProviderByHost} {
		for key, id := range mapping {
			if id == "perplexity" {
				continue // listed, but every model is currently deprecated
			}
			if len(catalog.Models(id)) == 0 {
				t.Errorf("%s -> %q has no models in the embedded snapshot", key, id)
			}
		}
	}
}
