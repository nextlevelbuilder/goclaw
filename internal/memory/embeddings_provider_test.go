package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nextlevelbuilder/goclaw/internal/config"
)

func TestOpenAIEmbeddingProviderRestoresResponseOrder(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{
				{"index": 1, "embedding": []float32{2, 2, 2}},
				{"index": 0, "embedding": []float32{1, 1, 1}},
			},
		})
	}))
	defer server.Close()

	provider := NewOpenAIEmbeddingProvider("test", "key", server.URL, "model").WithDimensions(3)
	embeddings, err := provider.Embed(context.Background(), []string{"first", "second"})
	if err != nil {
		t.Fatalf("Embed() error = %v", err)
	}
	if embeddings[0][0] != 1 || embeddings[1][0] != 2 {
		t.Fatalf("embeddings returned in response order: %v", embeddings)
	}
}

func TestOpenAIEmbeddingProviderRejectsWrongDimension(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,2]}]}`))
	}))
	defer server.Close()

	provider := NewOpenAIEmbeddingProvider("test", "key", server.URL, "model").WithDimensions(3)
	if _, err := provider.Embed(context.Background(), []string{"text"}); err == nil {
		t.Fatal("Embed() error = nil, want dimension validation error")
	}
}

func TestOpenAIEmbeddingProviderUsesBoundedHTTPClient(t *testing.T) {
	provider := NewOpenAIEmbeddingProvider("test", "key", "http://example.invalid", "model")
	if provider.httpClient == nil || provider.httpClient.Timeout != 60*time.Second {
		t.Fatalf("HTTP timeout = %v, want 60s", provider.httpClient)
	}
}

func TestOpenAIEmbeddingProviderTimeoutEnvOverride(t *testing.T) {
	t.Setenv("GOCLAW_EMBEDDING_TIMEOUT_SEC", "120")
	provider := NewOpenAIEmbeddingProvider("test", "key", "http://example.invalid", "model")
	if provider.httpClient.Timeout != 120*time.Second {
		t.Fatalf("HTTP timeout = %v, want 120s from GOCLAW_EMBEDDING_TIMEOUT_SEC", provider.httpClient.Timeout)
	}
}

func TestOpenAIEmbeddingProviderRetriesOnServerError(t *testing.T) {
	var calls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if atomic.AddInt32(&calls, 1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"boom"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": []map[string]any{{"index": 0, "embedding": []float32{1, 1, 1}}},
		})
	}))
	defer server.Close()

	provider := NewOpenAIEmbeddingProvider("test", "key", server.URL, "model").WithDimensions(3)
	embeddings, err := provider.Embed(context.Background(), []string{"text"})
	if err != nil {
		t.Fatalf("Embed() error = %v, want success after retry", err)
	}
	if len(embeddings) != 1 || embeddings[0][0] != 1 {
		t.Fatalf("embeddings = %v, want [[1 1 1]]", embeddings)
	}
	if calls != 2 {
		t.Fatalf("server calls = %d, want 2 (one 500 + one success)", calls)
	}
}

func TestOpenAIEmbeddingProviderNoRetryOnClientError(t *testing.T) {
	var calls int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"bad"}`))
	}))
	defer server.Close()

	provider := NewOpenAIEmbeddingProvider("test", "key", server.URL, "model")
	if _, err := provider.Embed(context.Background(), []string{"text"}); err == nil {
		t.Fatal("Embed() error = nil, want error on 400")
	}
	if calls != 1 {
		t.Fatalf("server calls = %d, want 1 (no retry on 400)", calls)
	}
}

func TestOpenAIEmbeddingProviderRewritesLoopbackInDocker(t *testing.T) {
	restore := config.SetInDockerForTest(true)
	defer restore()

	provider := NewOpenAIEmbeddingProvider("ollama", "", "http://localhost:11434/v1", "nomic-embed-text")
	if provider.apiURL != "http://host.docker.internal:11434/v1" {
		t.Fatalf("apiURL = %q, want Docker localhost rewrite applied in constructor", provider.apiURL)
	}
}

func TestOpenAIEmbeddingProviderKeepsLoopbackOutsideDocker(t *testing.T) {
	restore := config.SetInDockerForTest(false)
	defer restore()

	provider := NewOpenAIEmbeddingProvider("ollama", "", "http://localhost:11434/v1", "nomic-embed-text")
	if provider.apiURL != "http://localhost:11434/v1" {
		t.Fatalf("apiURL = %q, want unchanged outside Docker", provider.apiURL)
	}
}

func TestOpenAIEmbeddingProviderInfersSingleOmittedZeroIndex(t *testing.T) {
	// The omitted row is index 0, placed at each position in the payload.
	indexed := []string{
		`{"index":2,"embedding":[3,3,3]}`,
		`{"index":1,"embedding":[2,2,2]}`,
	}
	omitted := `{"embedding":[1,1,1]}`
	for position := 0; position <= len(indexed); position++ {
		body := `{"data":[` + strings.Join(insertAt(indexed, position, omitted), ",") + `]}`
		t.Run(fmt.Sprintf("omitted_at_%d", position), func(t *testing.T) {
			embeddings, err := embedFromJSON(t, body, 3)
			if err != nil {
				t.Fatalf("Embed() error = %v", err)
			}
			if embeddings[0][0] != 1 || embeddings[1][0] != 2 || embeddings[2][0] != 3 {
				t.Fatalf("embeddings = %v, want vectors for indices 0, 1, 2", embeddings)
			}
		})
	}
}

func TestOpenAIEmbeddingProviderRejectsAmbiguousOmittedIndex(t *testing.T) {
	bodies := []string{
		// The missing key is not the omitted zero: index 0 is already present.
		`{"data":[{"embedding":[1,1,1]},{"index":0,"embedding":[2,2,2]}]}`,
		// More than one row omitted the key.
		`{"data":[{"embedding":[1,1,1]},{"embedding":[2,2,2]},{"index":1,"embedding":[3,3,3]}]}`,
		// The gap is 1, not 0. Filling 0 would duplicate the explicit 0.
		`{"data":[{"index":0,"embedding":[1,1,1]},{"embedding":[2,2,2]},{"index":2,"embedding":[3,3,3]}]}`,
		// Explicit null is present, not omitted, and is not inferred.
		`{"data":[{"index":null,"embedding":[1,1,1]},{"index":1,"embedding":[2,2,2]}]}`,
	}
	for i, body := range bodies {
		t.Run(fmt.Sprintf("case_%d", i), func(t *testing.T) {
			n := strings.Count(body, `"embedding"`)
			_, err := embedFromJSON(t, body, n)
			if err == nil {
				t.Fatal("Embed() error = nil, want invalid index")
			}
			if !strings.Contains(err.Error(), "invalid index") {
				t.Fatalf("Embed() error = %v, want invalid index", err)
			}
		})
	}
}

func TestOpenAIEmbeddingProviderKeepsOrderWhenIndexAbsent(t *testing.T) {
	embeddings, err := embedFromJSON(t, `{"data":[{"embedding":[1,1,1]},{"embedding":[2,2,2]}]}`, 2)
	if err != nil {
		t.Fatalf("Embed() error = %v", err)
	}
	if embeddings[0][0] != 1 || embeddings[1][0] != 2 {
		t.Fatalf("embeddings = %v, want response order", embeddings)
	}
}

func embedFromJSON(t *testing.T, body string, n int) ([][]float32, error) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)

	texts := make([]string, n)
	for i := range texts {
		texts[i] = fmt.Sprintf("text-%d", i)
	}
	provider := NewOpenAIEmbeddingProvider("test", "key", server.URL, "model").WithDimensions(3)
	return provider.Embed(context.Background(), texts)
}

func insertAt(rows []string, position int, row string) []string {
	out := make([]string, 0, len(rows)+1)
	out = append(out, rows[:position]...)
	out = append(out, row)
	out = append(out, rows[position:]...)
	return out
}

// TestMain pins Docker detection off so the httptest-based Embed tests above
// stay deterministic even when the test binary itself runs inside a container.
func TestMain(m *testing.M) {
	restore := config.SetInDockerForTest(false)
	code := m.Run()
	restore()
	os.Exit(code)
}
