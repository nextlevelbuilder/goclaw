package http

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A local Ollama provider may be saved without api_base. Verification must then
// target the local Ollama server, not the OpenAI default of the embedding client.
func TestVerifyEmbeddingLocalOllamaDefaultAPIBase(t *testing.T) {
	var gotURL string
	orig := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		gotURL = r.URL.String()
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": []string{"application/json"}},
			Body:       io.NopCloser(strings.NewReader(`{"data":[{"embedding":[0.1,0.2],"index":0}]}`)),
			Request:    r,
		}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = orig })

	s := newMockProviderStore()
	p := &store.LLMProviderData{Name: "ollama-local", ProviderType: store.ProviderOllama}
	p.ID = uuid.New()
	s.providers[p.Name] = p

	h := NewProvidersHandler(s, nil, nil, "")
	req := httptest.NewRequest(http.MethodPost, "/v1/providers/"+p.ID.String()+"/verify-embedding",
		strings.NewReader(`{"model":"nomic-embed-text"}`))
	req.SetPathValue("id", p.ID.String())
	w := httptest.NewRecorder()

	h.handleVerifyEmbedding(w, req)

	want := config.DockerLocalhost("http://localhost:11434/v1") + "/embeddings"
	if gotURL != want {
		t.Fatalf("embedding request URL = %q, want %q (response: %s)", gotURL, want, w.Body.String())
	}
}
