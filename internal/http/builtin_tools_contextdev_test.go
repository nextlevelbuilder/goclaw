package http

import (
	"encoding/json"
	"testing"
)

func TestContextDevSecretExtraction(t *testing.T) {
	secrets := newMockSecretsStore()
	h := &BuiltinToolsHandler{secretsStore: secrets}
	raw := json.RawMessage(`{"contextdev":{"enabled":true,"api_key":"fixture-token"}}`)
	const want = `{"contextdev":{"enabled":true}}`
	if string(h.extractAndSaveSecrets(t.Context(), "web_search", raw)) != want {
		t.Fatal("secret persisted in settings")
	}
	const key = "tools.web.contextdev.api_key"
	if secrets.data[key] != "fixture-token" || !h.getSecretsStatus(t.Context(), "web_search")[key] {
		t.Fatal("secret not set")
	}
	h.secretsStore = nil
	if string(h.extractAndSaveSecrets(t.Context(), "web_search", raw)) != want {
		t.Fatal("secret persisted when store unavailable")
	}
}
