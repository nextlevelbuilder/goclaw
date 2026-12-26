package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nextlevelbuilder/goclaw/internal/i18n"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

func TestContextDevWebSearch(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/other" {
			fmt.Fprint(w, `{"results":[{"url":"https://go.dev","snippet":"Other tenant"}]}`)
			return
		}
		if r.Header.Get("Authorization") == "Bearer rotated-token" {
			fmt.Fprint(w, `{"results":[{"url":"https://go.dev","snippet":"Rotated result"}]}`)
			return
		}
		if r.Method != http.MethodPost || r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer fixture-token" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("incorrect search request")
		}
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil || len(body) != 2 || body["query"] != "Go channels" || body["limit"] != float64(1) {
			t.Error("unexpected payload")
		}
		fmt.Fprint(w, `{"results":[{"url":"javascript:alert(0)"},{"url":"http://127.0.0.1"},{"url":"https://go.dev","snippet":"Channel types"},{"url":"https://example.org"}]}`)
	}))
	defer server.Close()
	secrets := newFakeSecretsStore()
	tool := NewWebSearchTool(secrets, nil)
	tid := uuid.New()
	ctx := store.WithTenantID(t.Context(), tid)
	ctx = WithBuiltinToolSettings(ctx, BuiltinToolSettings{"web_search": json.RawMessage(`{"contextdev":{"max_results":1}}`)})
	const key = "tools.web.contextdev.api_key"
	secrets.Set(ctx, key, "fixture-token")
	chain := tool.resolveChain(ctx)
	if len(chain) != 2 || chain[0].Name() != "contextdev" || chain[1].Name() != "duckduckgo" {
		t.Fatal(chainNames(chain))
	}
	chain[0].(*contextDevSearchProvider).endpoint = server.URL
	args := map[string]any{"query": "Go channels", "provider": "contextdev", "count": float64(5)}
	result := tool.Execute(ctx, args)
	if result.IsError || !strings.Contains(result.ForLLM, "Channel types") || strings.Contains(result.ForLLM, "example.org") {
		t.Fatal(result.ForLLM)
	}
	other := store.WithTenantID(ctx, uuid.New())
	if !tool.Execute(other, args).IsError {
		t.Fatal("another tenant read cached results")
	}
	// Even identical provider chains must use independent result caches.
	secrets.Set(other, key, "fixture-token")
	tool.chainCache.Invalidate(store.TenantIDFromContext(other))
	tool.resolveChain(other)[0].(*contextDevSearchProvider).endpoint = server.URL + "/other"
	if got := tool.Execute(other, args); got.IsError || !strings.Contains(got.ForLLM, "Other tenant") {
		t.Fatal("matched a different tenant's search results")
	}
	secrets.Set(ctx, key, "rotated-token")
	tool.chainCache.Invalidate(tid)
	tool.resolveChain(ctx)[0].(*contextDevSearchProvider).endpoint = server.URL
	if got := tool.Execute(ctx, args); got.IsError || !strings.Contains(got.ForLLM, "Rotated result") {
		t.Fatal("rotated key reused stale results")
	}
	secrets.Delete(ctx, key)
	tool.chainCache.Invalidate(tid)
	if !tool.Execute(ctx, args).IsError {
		t.Fatal("removed provider served cached results")
	}
}

func TestContextDevFailures(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"unauthorized", 401, "fixture-token"},
		{"rate limited", 429, "fixture-token"},
		{"invalid JSON", 200, "{"},
		{"missing results", 200, `{}`},
		{"API error", 200, `{"error":"fixture-token","results":[]}`},
		{"failed", 200, `{"success":false,"results":[]}`},
		{"oversized", 200, `{"results":[]}` + strings.Repeat(" ", contextDevResponseLimit)},
		{"credentials", 200, `{"results":[{"url":"https://admin:pass@example.com"}]}`},
		{"reflected key", 200, `{"results":[{"url":"https://go.dev","title":"fixture-\u0074oken"}]}`},
		{"private", 200, `{"results":[{"url":"http://169.254.169.254/"}]}`},
		{"redirect", 307, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/" {
					t.Error("followed redirect")
				}
				w.Header().Set("Location", "/unexpected")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()
			p := newContextDevSearchProvider("fixture-token", 5)
			p.endpoint = server.URL
			if _, err := p.Search(t.Context(), searchParams{Query: "query"}); err == nil || strings.Contains(err.Error(), "fixture-token") {
				t.Fatal("expected sanitized failure")
			}
		})
	}
}

func TestContextDevCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	p := newContextDevSearchProvider("fixture-token", 5)
	if _, err := p.Search(ctx, searchParams{Query: "query"}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// TestContextDevLive makes one billable search only when explicitly enabled.
func TestContextDevLive(t *testing.T) {
	if os.Getenv("GOCLAW_CONTEXTDEV_LIVE") != "1" {
		t.Skip("opt-in live example")
	}
	key := strings.TrimSpace(os.Getenv("CONTEXT_DEV_API_KEY"))
	if key == "" {
		t.Fatal("set CONTEXT_DEV_API_KEY")
	}
	secrets := newFakeSecretsStore()
	ctx := store.WithTenantID(t.Context(), uuid.New())
	secrets.Set(ctx, "tools.web.contextdev.api_key", key)
	tool := NewWebSearchTool(secrets, nil)
	result := tool.Execute(ctx, map[string]any{"provider": "contextdev", "query": "Go programming language specification", "count": float64(2)})
	if result.IsError || !strings.Contains(result.ForLLM, "(via contextdev)") || !strings.Contains(result.ForLLM, "https://") || strings.Contains(result.ForLLM, key) {
		t.Fatal("expected public Context.dev results")
	}
	t.Log("Received web_search results via Context.dev")
}

func TestContextDevLocalizedFailures(t *testing.T) {
	secrets := newFakeSecretsStore()
	tool := NewWebSearchTool(secrets, nil)
	ctx := store.WithTenantID(t.Context(), uuid.New())
	secrets.Set(ctx, "tools.web.contextdev.api_key", "fixture-token")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "fixture-token", http.StatusTooManyRequests)
	}))
	defer server.Close()
	tool.resolveChain(ctx)[0].(*contextDevSearchProvider).endpoint = server.URL
	// Reuse the same tenant and provider to catch a locale cached on the provider.
	for _, locale := range []string{"en", "vi", "zh", "ko", "ru", "unknown"} {
		t.Run(locale, func(t *testing.T) {
			local := store.WithLocale(ctx, locale)
			args := map[string]any{"query": "Go channels", "provider": "contextdev"}
			check := func(detail string) {
				t.Helper()
				got := tool.Execute(local, args)
				want := i18n.T(locale, i18n.MsgWebSearchFailed, detail)
				if !got.IsError || got.ForLLM != want {
					t.Fatalf("got %q, want %q", got.ForLLM, want)
				}
			}
			check(i18n.T(locale, i18n.MsgContextDevHTTPStatus, 429))
			for _, filter := range []string{"country", "search_lang", "ui_lang", "freshness"} {
				args[filter] = "unsupported"
				check(i18n.T(locale, i18n.MsgContextDevUnsupportedFilters))
				delete(args, filter)
			}
		})
	}
}

func TestContextDevCacheAcrossChainRefresh(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"results":[{"url":"https://go.dev"},{"url":"https://example.org"}]}`)
	}))
	defer server.Close()
	secrets := newFakeSecretsStore()
	tool := NewWebSearchTool(secrets, nil)
	now := time.Now()
	tool.chainCache.now = func() time.Time { return now }
	ctx := store.WithTenantID(t.Context(), uuid.New())
	secrets.Set(ctx, "tools.web.contextdev.api_key", "fixture-token")
	args := map[string]any{"query": "Go channels", "provider": "contextdev", "count": float64(2)}
	var previous *contextDevSearchProvider
	for _, limit := range []int{2, 2, 1, 1} {
		now = now.Add(tenantChainTTL + time.Second)
		settings := fmt.Sprintf(`{"contextdev":{"max_results":%d}}`, limit)
		local := WithBuiltinToolSettings(ctx, BuiltinToolSettings{"web_search": json.RawMessage(settings)})
		provider := tool.resolveChain(local)[0].(*contextDevSearchProvider)
		if provider == previous {
			t.Fatal("expected chain refresh")
		}
		previous = provider
		provider.endpoint = server.URL
		got := tool.Execute(local, args)
		if got.IsError || !strings.Contains(got.ForLLM, "go.dev") || strings.Contains(got.ForLLM, "example.org") != (limit == 2) {
			t.Fatalf("unexpected result for limit %d: %s", limit, got.ForLLM)
		}
	}
	for key := range tool.cache.entries {
		if strings.Contains(key, "fixture-token") {
			t.Fatal("credential retained in result cache key")
		}
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("got %d requests, want one per effective limit", n)
	}
}

type countingExaProvider struct {
	calls int
}

func (p *countingExaProvider) Name() string { return searchProviderExa }
func (p *countingExaProvider) Search(context.Context, searchParams) ([]searchResult, error) {
	p.calls++
	return []searchResult{{URL: "https://go.dev"}}, nil
}

func TestContextDevRefreshKeepsEarlierProviderCached(t *testing.T) {
	tool := NewWebSearchTool(newFakeSecretsStore(), nil)
	tid := uuid.New()
	ctx := store.WithTenantID(t.Context(), tid)
	first := &countingExaProvider{}
	for _, key := range []string{"fixture-token", " fixture-token "} {
		tool.chainCache.Set(tid, []SearchProvider{first, newContextDevSearchProvider(key, 5)})
		if got := tool.Execute(ctx, map[string]any{"query": "Go channels"}); got.IsError || !strings.Contains(got.ForLLM, "go.dev") {
			t.Fatal(got.ForLLM)
		}
	}
	if first.calls != 1 {
		t.Fatalf("got %d calls to earlier provider, want 1", first.calls)
	}
}
