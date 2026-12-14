package cmd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/providers"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

// A local Ollama provider has no API key and registers as *providers.OllamaProvider.
func TestBuildEmbeddingProviderLocalOllamaWithoutAPIKey(t *testing.T) {
	t.Cleanup(config.SetInDockerForTest(false))

	var path string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{
				"embedding": make([]float32, store.RequiredMemoryEmbeddingDimensions),
				"index":     0,
			}},
		})
	}))
	defer server.Close()

	dbp := &store.LLMProviderData{
		Name:         "local-ollama",
		ProviderType: store.ProviderOllama,
		APIBase:      server.URL + "/v1",
		Enabled:      true,
	}
	reg := providers.NewRegistry(nil)
	reg.Register(providers.NewOllamaProvider(dbp.Name, dbp.APIBase, "llama3.3", nil, nil))

	ep := buildEmbeddingProvider(dbp, &store.EmbeddingSettings{Enabled: true, Model: "qwen3-embedding"}, nil, reg)
	if ep == nil {
		t.Fatal("buildEmbeddingProvider() = nil, want provider")
	}
	if _, err := ep.Embed(context.Background(), []string{"hello"}); err != nil {
		t.Fatalf("Embed() error = %v", err)
	}
	if path != "/v1/embeddings" {
		t.Fatalf("request path = %q, want /v1/embeddings", path)
	}
}
