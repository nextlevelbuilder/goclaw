package tools

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSearchAPISearchRequestAndResponse(t *testing.T) {
	t.Parallel()
	var got url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("method = %q, want GET", r.Method)
		}
		if auth := r.Header.Get("Authorization"); auth != "Bearer test-key-searchapi" {
			t.Errorf("Authorization = %q, want Bearer test-key-searchapi", auth)
		}
		got = r.URL.Query()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"search_metadata":{"status":"Success"},"organic_results":[
			{"position":1,"title":"Go releases","link":"https://go.dev/doc/devel/release","snippet":" Current release notes. ","domain":"go.dev"},
			{"position":2,"title":"","link":"https://go.dev/","snippet":""}
		]}`)
	}))
	defer server.Close()

	provider := &searchAPISearchProvider{apiKey: "test-key-searchapi", maxResults: 5, client: server.Client(), endpoint: server.URL}
	results, err := provider.Search(context.Background(), searchParams{
		Query: "current Go release", Count: 2, Country: "DE", SearchLang: "de", Freshness: "pw",
	})
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ key, want string }{
		{"engine", "google"},
		{"q", "current Go release"},
		{"gl", "de"},
		{"hl", "de"},
		{"time_period", "last_week"},
	} {
		if v := got.Get(tc.key); v != tc.want {
			t.Errorf("query %s = %q, want %q", tc.key, v, tc.want)
		}
	}
	// Google ignores a page size, and sending num can shrink the page.
	if _, ok := got["num"]; ok {
		t.Errorf("num sent, want omitted")
	}

	want := []searchResult{
		{Title: "Go releases", URL: "https://go.dev/doc/devel/release", Description: "Current release notes."},
		{Title: "https://go.dev/", URL: "https://go.dev/"},
	}
	if !reflect.DeepEqual(results, want) {
		t.Fatalf("results = %#v, want %#v", results, want)
	}
}

func TestSearchAPISearchFreshnessMapping(t *testing.T) {
	t.Parallel()
	tests := []struct {
		freshness string
		want      map[string]string
	}{
		{freshness: "pd", want: map[string]string{"time_period": "last_day"}},
		{freshness: "pw", want: map[string]string{"time_period": "last_week"}},
		{freshness: "pm", want: map[string]string{"time_period": "last_month"}},
		{freshness: "py", want: map[string]string{"time_period": "last_year"}},
		{freshness: "2024-01-01to2024-01-31", want: map[string]string{"time_period_min": "01/01/2024", "time_period_max": "01/31/2024"}},
		{freshness: "2024-02-01to2024-01-01", want: map[string]string{}},
		{freshness: "nonsense", want: map[string]string{}},
		{freshness: "", want: map[string]string{}},
	}
	for _, tc := range tests {
		t.Run(tc.freshness, func(t *testing.T) {
			t.Parallel()
			var got url.Values
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = r.URL.Query()
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, `{"organic_results":[]}`)
			}))
			defer server.Close()

			provider := &searchAPISearchProvider{maxResults: 5, client: server.Client(), endpoint: server.URL}
			if _, err := provider.Search(context.Background(), searchParams{Query: "q", Count: 1, Freshness: tc.freshness}); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"time_period", "time_period_min", "time_period_max"} {
				want, wantSet := tc.want[key]
				_, present := got[key]
				if present != wantSet || got.Get(key) != want {
					t.Errorf("%s = %q (present %v), want %q (present %v)", key, got.Get(key), present, want, wantSet)
				}
			}
		})
	}
}

// 'ALL' is a documented country value for the tool but not a Google gl code.
func TestSearchAPISearchOmitsAllCountry(t *testing.T) {
	t.Parallel()
	var got url.Values
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Query()
		fmt.Fprint(w, `{"organic_results":[]}`)
	}))
	defer server.Close()

	provider := &searchAPISearchProvider{maxResults: 5, client: server.Client(), endpoint: server.URL}
	if _, err := provider.Search(context.Background(), searchParams{Query: "q", Count: 1, Country: "ALL"}); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["gl"]; ok {
		t.Errorf("gl = %q, want omitted", got.Get("gl"))
	}
}

func TestSearchAPISearchAppliesLimitAndSkipsMissingLink(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"organic_results":[
			{"title":"missing link","link":"","snippet":"skip"},
			{"title":"one","link":"https://example.com/1","snippet":"one"},
			{"title":"two","link":"https://example.com/2","snippet":"two"}
		]}`)
	}))
	defer server.Close()

	provider := &searchAPISearchProvider{maxResults: 1, client: server.Client(), endpoint: server.URL}
	results, err := provider.Search(context.Background(), searchParams{Query: "q", Count: 5})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || results[0].Title != "one" {
		t.Fatalf("results = %#v, want first valid result", results)
	}
}

// Redirect links hide the destination host, so the site goes in the description.
func TestSearchAPISearchNamesSiteForRedirectLinks(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"organic_results":[
			{"title":"Release history","link":"https://www.google.com/goto?url=CAES","snippet":"All releases.","domain":"go.dev","source":"The Go Programming Language"},
			{"title":"Thread","link":"https://www.google.com/goto?url=CAET","snippet":"","source":"Reddit · r/golang"},
			{"title":"Direct","link":"https://go.dev/doc/","snippet":"Docs.","domain":"go.dev"}
		]}`)
	}))
	defer server.Close()

	provider := &searchAPISearchProvider{maxResults: 5, client: server.Client(), endpoint: server.URL}
	results, err := provider.Search(context.Background(), searchParams{Query: "q", Count: 5})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"go.dev — All releases.", "Reddit · r/golang", "Docs."}
	if len(results) != len(want) {
		t.Fatalf("results = %#v, want %d", results, len(want))
	}
	for i, r := range results {
		if r.Description != want[i] {
			t.Errorf("results[%d].Description = %q, want %q", i, r.Description, want[i])
		}
	}
	if results[0].URL != "https://www.google.com/goto?url=CAES" {
		t.Errorf("redirect URL rewritten to %q, want it kept", results[0].URL)
	}
}

func TestSearchAPISearchZeroResults(t *testing.T) {
	t.Parallel()
	for _, body := range []string{
		`{"search_metadata":{"status":"Success"},"error":"Google didn't return any results."}`,
		`{"search_metadata":{"status":"Success"}}`,
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, body)
		}))
		provider := &searchAPISearchProvider{maxResults: 5, client: server.Client(), endpoint: server.URL}
		results, err := provider.Search(context.Background(), searchParams{Query: "q", Count: 5})
		server.Close()
		if err != nil || len(results) != 0 {
			t.Fatalf("body %s: results = %#v, err = %v, want empty and no error", body, results, err)
		}
	}
}

func TestSearchAPISearchResponseErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{name: "invalid key", status: http.StatusUnauthorized, body: `{"error":"Invalid API key."}`, want: "returned 401"},
		{name: "server error", status: http.StatusServiceUnavailable, body: ``, want: "returned 503"},
		{name: "error on 200", status: http.StatusOK, body: `{"error":"Unsupported parameter."}`, want: "Unsupported parameter."},
		{name: "malformed body", status: http.StatusOK, body: `{`, want: "parse response"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer server.Close()

			provider := &searchAPISearchProvider{maxResults: 1, client: server.Client(), endpoint: server.URL}
			_, err := provider.Search(context.Background(), searchParams{Query: "q", Count: 1})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestSearchAPISearchPropagatesCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	client := &http.Client{Transport: serplyRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		<-req.Context().Done()
		return nil, req.Context().Err()
	})}
	provider := &searchAPISearchProvider{maxResults: 1, client: client, endpoint: searchAPISearchEndpoint}
	_, err := provider.Search(ctx, searchParams{Query: "q", Count: 1})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want deadline exceeded", err)
	}
}

// SearchApi is key-gated like Serply, so it belongs in the default order: a
// tenant with no key is skipped by BuildChainFromStorage.
func TestSearchAPIProviderIsInDefaultOrder(t *testing.T) {
	if got := NormalizeWebSearchProviderOrder(nil); !containsString(got, searchProviderSearchAPI) {
		t.Fatalf("default provider order missing searchapi: %v", got)
	}
	got := NormalizeWebSearchProviderOrder([]string{searchProviderSearchAPI})
	if len(got) == 0 || got[0] != searchProviderSearchAPI {
		t.Fatalf("explicit provider order = %v, want searchapi first", got)
	}
	if provider := buildProviderByName(searchProviderSearchAPI, "k", 3); provider == nil || provider.Name() != searchProviderSearchAPI {
		t.Fatalf("searchapi provider construction failed: %T", provider)
	}
}
