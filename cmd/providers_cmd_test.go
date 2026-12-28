package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/store"
)

func TestCreateGatewayProviderKeepsCustomAPIBase(t *testing.T) {
	const base = "https://gateway.example.com/v1"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/providers" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		// Use the same request type as handleCreateProvider.
		var p store.LLMProviderData
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			t.Error(err)
		}
		if p.APIBase != base {
			t.Errorf("gateway decoded api_base = %q, want %q", p.APIBase, base)
		}
		_, _ = w.Write([]byte(`{"id":"created"}`))
	}))
	t.Cleanup(server.Close)
	t.Setenv("GOCLAW_SERVER", server.URL)
	t.Setenv("GOCLAW_GATEWAY_TOKEN", "test-token")
	if _, err := createGatewayProvider("custom", store.ProviderOpenAICompat, "test-key", base); err != nil {
		t.Fatal(err)
	}
}
