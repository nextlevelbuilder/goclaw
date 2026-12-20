package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// --- SearchApi Search Provider ---
//
// SearchApi returns Google web results as JSON on a tenant-supplied key.
// Requests are GET with engine=google and the key as a Bearer token; results
// arrive under "organic_results" with title/link/snippet fields. Google always
// returns a page of up to 10 results and SearchApi has no reliable size
// parameter, so the response is trimmed to the requested count here.

type searchAPISearchProvider struct {
	apiKey     string
	maxResults int
	client     *http.Client
	endpoint   string
}

func newSearchAPISearchProvider(apiKey string, maxResults int) *searchAPISearchProvider {
	return &searchAPISearchProvider{
		apiKey:     apiKey,
		maxResults: normalizeProviderMaxResults(maxResults),
		client:     &http.Client{Timeout: time.Duration(searchTimeoutSeconds) * time.Second},
		endpoint:   searchAPISearchEndpoint,
	}
}

func (p *searchAPISearchProvider) Name() string { return searchProviderSearchAPI }

// searchAPITimePeriod maps the tool's freshness shortcuts onto SearchApi's
// time_period values. A YYYY-MM-DDtoYYYY-MM-DD range is sent as
// time_period_min/time_period_max instead (MM/DD/YYYY).
var searchAPITimePeriod = map[string]string{
	"pd": "last_day",
	"pw": "last_week",
	"pm": "last_month",
	"py": "last_year",
}

// searchAPINoResults is the error SearchApi reports with HTTP 200 when Google
// found nothing. It means an empty result set, not a failure.
const searchAPINoResults = "Google didn't return any results."

func (p *searchAPISearchProvider) Search(ctx context.Context, params searchParams) ([]searchResult, error) {
	limit := clampProviderResultCount(params.Count, p.maxResults)

	q := url.Values{}
	q.Set("engine", "google")
	q.Set("q", params.Query)

	// The tool documents 'ALL' as a country value; Google has no such gl, so
	// it means no country filter.
	if country := strings.ToLower(strings.TrimSpace(params.Country)); country != "" && country != "all" {
		q.Set("gl", country)
	}
	if lang := coalesceSearchText(params.SearchLang, params.UILang); lang != "" {
		q.Set("hl", strings.ToLower(lang))
	}
	freshness := normalizeFreshness(params.Freshness)
	if period, ok := searchAPITimePeriod[freshness]; ok {
		q.Set("time_period", period)
	} else if m := freshnessRangeRe.FindStringSubmatch(freshness); len(m) == 3 {
		start, _ := time.Parse("2006-01-02", m[1])
		end, _ := time.Parse("2006-01-02", m[2])
		q.Set("time_period_min", start.Format("01/02/2006"))
		q.Set("time_period_max", end.Format("01/02/2006"))
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.endpoint+"?"+q.Encode(), nil)
	if err != nil {
		return nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.apiKey)
	req.Header.Set("User-Agent", "goclaw")

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("request failed: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("searchapi API returned %d: %s", resp.StatusCode, truncateStr(string(body), 200))
	}

	var searchAPIResp struct {
		Error          string `json:"error"`
		OrganicResults []struct {
			Title   string `json:"title"`
			Link    string `json:"link"`
			Snippet string `json:"snippet"`
			Domain  string `json:"domain"`
			Source  string `json:"source"`
		} `json:"organic_results"`
	}
	if err := json.Unmarshal(body, &searchAPIResp); err != nil {
		return nil, fmt.Errorf("parse response: %w", err)
	}
	if msg := strings.TrimSpace(searchAPIResp.Error); msg != "" {
		if msg == searchAPINoResults {
			return []searchResult{}, nil
		}
		return nil, fmt.Errorf("searchapi API error: %s", truncateStr(msg, 200))
	}

	results := make([]searchResult, 0, min(limit, len(searchAPIResp.OrganicResults)))
	for _, r := range searchAPIResp.OrganicResults {
		if len(results) >= limit {
			break
		}
		link := strings.TrimSpace(r.Link)
		if link == "" {
			continue
		}
		description := strings.TrimSpace(r.Snippet)
		// Many links, top results included, are google.com/goto redirects that
		// still lead to the page but hide its host. Name the site in the
		// description so the model does not read every such result as Google.
		if isSearchAPIRedirectLink(link) {
			if site := coalesceSearchText(r.Domain, r.Source); site != "" {
				if description == "" {
					description = site
				} else {
					description = site + " — " + description
				}
			}
		}
		results = append(results, searchResult{
			Title:       coalesceSearchText(r.Title, link, "Untitled"),
			URL:         link,
			Description: truncateStr(description, 240),
		})
	}
	return results, nil
}

func isSearchAPIRedirectLink(link string) bool {
	u, err := url.Parse(link)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return (host == "google.com" || host == "www.google.com") && u.Path == "/goto"
}
