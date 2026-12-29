package tools

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/nextlevelbuilder/goclaw/internal/security"
)

// maxProviderMediaRedirects caps the number of HTTP redirects followed while
// fetching a provider-returned media URL. Every hop is validated at dial time.
const maxProviderMediaRedirects = 5

// providerMediaClient validates the resolved destination IP of EVERY hop at
// dial time (via net.Dialer.Control), including the initial request and all
// redirects. This blocks loopback, link-local (cloud metadata), private,
// multicast, and unspecified ranges and defeats DNS rebinding, while still
// allowing legitimate provider CDN URLs that redirect to a public host.
// Timeout is governed by the caller's context.
var providerMediaClient = security.NewRedirectFollowingSafeClient(0, maxProviderMediaRedirects)

// downloadProviderMedia fetches a provider-returned media URL (video_url,
// video URI, download_url) through the shared SSRF boundary. These URLs are
// attacker-influenced: a malicious or compromised upstream can return a
// loopback/private URL that would otherwise be fetched from the gateway host.
//
// The SSRF check is used both for the initial URL and (via dial-time IP
// validation on every redirect hop) for any redirect target. Provider API
// polling endpoints are deliberately separate and are not passed through
// this helper.
func downloadProviderMedia(ctx context.Context, rawURL string, headers http.Header) ([]byte, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid media URL: %w", err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("SSRF protection: scheme %q not allowed (only http/https)", parsed.Scheme)
	}
	if parsed.Hostname() == "" {
		return nil, fmt.Errorf("SSRF protection: empty media URL host")
	}
	if err := CheckSSRF(rawURL); err != nil {
		return nil, fmt.Errorf("SSRF protection: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, fmt.Errorf("create download request: %w", err)
	}
	for key, values := range headers {
		for _, value := range values {
			req.Header.Add(key, value)
		}
	}

	resp, err := providerMediaClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download video: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return nil, fmt.Errorf("download error %d: %s", resp.StatusCode, truncateBytes(body, 300))
	}

	slog.Debug("create_video: downloaded provider media", "host", parsed.Hostname())
	return limitedReadAll(resp.Body, maxMediaDownloadBytes)
}
