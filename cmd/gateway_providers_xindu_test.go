package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/providers"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

func TestXinduChatUsesDedicatedKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/chat/completions" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer xindu-key" {
			t.Error("expected Xindu bearer token")
		}
		var body struct{ Model string }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.Model != store.XinduDefaultModel {
			t.Errorf("model = %q, want %q", body.Model, store.XinduDefaultModel)
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(server.Close)

	cfg := &config.Config{}
	cfg.Providers.OpenAI.APIKey = "other-key"
	cfg.Providers.Xindu = config.ProviderConfig{APIKey: "xindu-key", APIBase: server.URL + "/v1"}
	registry := providers.NewRegistry(nil)
	registerProviders(registry, cfg, providers.NewInMemoryRegistry())
	p, err := registry.GetForTenant(providers.MasterTenantID, "xindu")
	if err != nil {
		t.Fatal(err)
	}
	resp, err := p.Chat(t.Context(), providers.ChatRequest{
		Messages: []providers.Message{{Role: "user", Content: "hi"}},
	})
	if err != nil || resp.Content != "ok" {
		t.Fatalf("chat = %+v, error = %v", resp, err)
	}
}

func TestXinduRegistrationRequiresOwnKey(t *testing.T) {
	cfg := &config.Config{}
	cfg.Providers.OpenAI.APIKey = "other-key"
	cfg.Providers.Xindu.APIKey = "  "
	registry := providers.NewRegistry(nil)
	registerProviders(registry, cfg, providers.NewInMemoryRegistry())
	tenant := uuid.New()
	db := gatewayProvidersStoreStub{providers: []store.LLMProviderData{
		{Name: "blank", TenantID: tenant, ProviderType: store.ProviderXindu, APIKey: " \t", Enabled: true},
		{Name: "configured", TenantID: tenant, ProviderType: store.ProviderXindu, APIKey: "xindu-key", Enabled: true},
	}}
	registerProvidersFromDB(registry, db, nil, "", "", nil, cfg, providers.NewInMemoryRegistry())
	for _, name := range []string{"xindu", "blank"} {
		if _, err := registry.GetForTenant(tenant, name); err == nil {
			t.Errorf("%s registered without a key", name)
		}
	}
	assertProviderDefault(t, registry, tenant, "configured", "gpt-6.3-astra", "https://xindu.xyz/v1")
}
