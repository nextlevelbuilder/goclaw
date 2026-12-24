package modelsdev

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func catalogServer(t *testing.T, handler http.HandlerFunc) string {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv.URL
}

func ids(models []Model) string {
	out := make([]string, 0, len(models))
	for _, m := range models {
		out = append(out, m.ID)
	}
	return strings.Join(out, ",")
}

func TestParseCatalogSkipsBadEntriesAndSorts(t *testing.T) {
	s, err := ParseCatalog(strings.NewReader(`{
	  "bad": "nope",
	  "empty": {"models": {}},
	  "a": {"api": "https://Host.test/x/v1/", "models": {
	    "img": {"id": "img", "type": "image", "release_date": "2026-12-01"},
	    "old": {"id": "old", "release_date": "2025-01"},
	    "new": {"id": "new", "type": "chat", "release_date": "2026-05-05"},
	    "gone": {"id": "gone", "status": "deprecated", "release_date": "2026-06-01"},
	    "broken": {"id": 7}}},
	  "dup1": {"api": "https://dup.test", "models": {"m": {"id": "m"}}},
	  "dup2": {"api": "https://dup.test/v1", "models": {"m": {"id": "m"}}}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(s.models("a")); got != "new,old,img" {
		t.Errorf("models = %s, want new,old,img", got)
	}
	if got := s.byBase[normalizeBase("https://host.test/x")]; got != "a" {
		t.Errorf("base resolves to %q, want a", got)
	}
	if got := s.byBase[normalizeBase("https://dup.test")]; got != "" {
		t.Errorf("shared base resolves to %q, want none", got)
	}
	for _, doc := range []string{`{}`, `[]`, `<html>`, `{"a": {"models": {}}}`} {
		if _, err := ParseCatalog(strings.NewReader(doc)); err == nil {
			t.Errorf("ParseCatalog(%s) succeeded, want error", doc)
		}
	}
}

func TestParseCatalogBoundsSize(t *testing.T) {
	const doc = `{"a": {"models": {"m": {"id": "m"}}}}`
	padding := strings.Repeat(" ", maxCatalogBytes)
	if _, err := ParseCatalog(io.MultiReader(strings.NewReader(padding), strings.NewReader(doc))); err == nil {
		t.Error("catalog over the size limit was accepted")
	}
}

func TestRefreshUsesETagAndSurvivesFailure(t *testing.T) {
	status := http.StatusOK
	var sentETag string
	url := catalogServer(t, func(w http.ResponseWriter, r *http.Request) {
		sentETag = r.Header.Get("If-None-Match")
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		_, _ = w.Write([]byte(`{"a": {"models": {"m": {"id": "m"}}}}`))
	})
	cache := filepath.Join(t.TempDir(), "cache", "models.json.gz")
	c := New(Options{URL: url, CachePath: cache})
	if len(c.Models("anthropic")) == 0 {
		t.Fatal("embedded snapshot not served before the first refresh")
	}
	if err := c.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	if sentETag != "" {
		t.Errorf("sent ETag %q of another URL", sentETag)
	}

	status = http.StatusNotModified
	if err := c.Refresh(t.Context()); err != nil || sentETag != `"v1"` {
		t.Errorf("conditional refresh: err = %v, ETag sent = %q", err, sentETag)
	}
	status = http.StatusInternalServerError
	if err := c.Refresh(t.Context()); err == nil {
		t.Error("Refresh() on HTTP 500 = nil, want error")
	}
	if got := ids(c.Models("a")); got != "m" {
		t.Errorf("models after failures = %q, want m", got)
	}

	// A restart reads the cache; a different URL or a corrupt file does not.
	if got := ids(New(Options{URL: url, CachePath: cache}).Models("a")); got != "m" {
		t.Errorf("models from cache = %q, want m", got)
	}
	if got := New(Options{CachePath: cache}).Models("a"); len(got) != 0 {
		t.Errorf("cache of another URL was used: %v", got)
	}
	if err := os.WriteFile(cache, []byte("junk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if len(New(Options{URL: url, CachePath: cache}).Models("anthropic")) == 0 {
		t.Error("corrupt cache hid the embedded snapshot")
	}
}

func TestDisableFetchNeverContactsURL(t *testing.T) {
	url := catalogServer(t, func(http.ResponseWriter, *http.Request) { t.Error("catalog URL was contacted") })
	c := New(Options{URL: url, DisableFetch: true})
	c.Start(t.Context())
	if err := c.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
}
