package tools

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nextlevelbuilder/goclaw/internal/i18n"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

const contextDevResponseLimit = 1 << 20

// The result cache lives only in this process. Keep its credential fingerprints
// stable across chain refreshes without storing API keys in cache entries.
var contextDevCacheKey = []byte(rand.Text())

type contextDevSearchProvider struct {
	apiKey     string
	cacheScope string
	maxResults int
	client     *http.Client
	endpoint   string
}

func newContextDevSearchProvider(key string, maxResults int) *contextDevSearchProvider {
	key = strings.TrimSpace(key)
	maxResults = normalizeProviderMaxResults(maxResults)
	mac := hmac.New(sha256.New, contextDevCacheKey)
	mac.Write([]byte(key))
	return &contextDevSearchProvider{
		apiKey:     key,
		cacheScope: fmt.Sprintf("%x:%d", mac.Sum(nil), maxResults),
		maxResults: maxResults,
		endpoint:   contextDevSearchEndpoint,
		client: &http.Client{
			Timeout:       searchTimeoutSeconds * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

func (p *contextDevSearchProvider) Name() string { return searchProviderContextDev }

func (p *contextDevSearchProvider) Search(ctx context.Context, params searchParams) ([]searchResult, error) {
	locale := store.LocaleFromContext(ctx)
	if p.apiKey == "" || strings.Contains(params.Query, p.apiKey) {
		return nil, errors.New(i18n.T(locale, i18n.MsgContextDevInvalidRequest))
	}
	if params.Freshness != "" || params.Country != "" || params.SearchLang != "" || params.UILang != "" {
		return nil, errors.New(i18n.T(locale, i18n.MsgContextDevUnsupportedFilters))
	}
	limit := clampProviderResultCount(params.Count, p.maxResults)
	payload, err := json.Marshal(struct {
		Query string `json:"query"`
		Limit int    `json:"limit"`
	}{params.Query, limit})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.apiKey)
	resp, err := p.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New(i18n.T(locale, i18n.MsgContextDevRequestFailed))
	}
	defer resp.Body.Close()
	// Raw API errors may echo tenant credentials or a private query.
	if resp.StatusCode != http.StatusOK {
		return nil, errors.New(i18n.T(locale, i18n.MsgContextDevHTTPStatus, resp.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, contextDevResponseLimit+1))
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || len(body) > contextDevResponseLimit {
		return nil, errors.New(i18n.T(locale, i18n.MsgContextDevUnreadableResponse))
	}
	var data struct {
		Success *bool           `json:"success"`
		Error   json.RawMessage `json:"error"`
		Results []struct {
			Title       string `json:"title"`
			URL         string `json:"url"`
			Description string `json:"description"`
			Snippet     string `json:"snippet"`
		} `json:"results"`
	}
	invalid := errors.New(i18n.T(locale, i18n.MsgContextDevInvalidResponse))
	if !utf8.Valid(body) || json.Unmarshal(body, &data) != nil || data.Results == nil ||
		(data.Success != nil && !*data.Success) || (data.Error != nil && string(data.Error) != "null") {
		return nil, invalid
	}
	results := make([]searchResult, 0, limit)
	for _, r := range data.Results {
		link := strings.TrimSpace(r.URL)
		u, err := url.Parse(link)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || len(link) > 4096 {
			continue
		}
		host := strings.TrimSuffix(u.Hostname(), ".")
		if host == "" || isBlockedHostname(host) || isPrivateIP(host) {
			continue
		}
		title := coalesceSearchText(r.Title, link)
		desc := coalesceSearchText(r.Description, r.Snippet)
		decoded, err := url.PathUnescape(link)
		if err != nil || strings.Contains(decoded, p.apiKey) || strings.Contains(link, p.apiKey) ||
			strings.Contains(title, p.apiKey) || strings.Contains(desc, p.apiKey) {
			return nil, invalid
		}
		results = append(results, searchResult{
			Title:       fmt.Sprintf("%.240s", strings.Join(strings.Fields(title), " ")),
			URL:         link,
			Description: fmt.Sprintf("%.240s", strings.Join(strings.Fields(desc), " ")),
		})
		if len(results) == limit {
			break
		}
	}
	if len(data.Results) > 0 && len(results) == 0 {
		return nil, invalid
	}
	return results, nil
}
