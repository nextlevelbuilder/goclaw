package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nextlevelbuilder/goclaw/internal/security"
)

// canaryServer records any request that reaches the fake "internal" media host.
// On the vulnerable code, the provider-returned URL is fetched with a plain
// http.Client and these hits are > 0; with the SSRF-safe downloader, hits == 0.
func canaryServer(t *testing.T, hits *atomic.Int32) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("internal-canary-video"))
	}))
}

// TestCreateVideo_BlocksProviderReturnedLoopbackURL is the end-to-end SSRF
// regression for issue #1199: a malicious upstream returning a loopback media
// URL must not cause the gateway to fetch it for any create_video backend.
// Provider API polling itself stays on the configured provider endpoint.
func TestCreateVideo_BlocksProviderReturnedLoopbackURL(t *testing.T) {
	backends := []struct {
		name string
		run  func(t *testing.T, mediaURL string) ([]byte, error)
	}{
		{
			name: "byteplus",
			run: func(t *testing.T, mediaURL string) ([]byte, error) {
				t.Helper()
				orig := bytePlusVideoPollInterval
				bytePlusVideoPollInterval = time.Millisecond
				defer func() { bytePlusVideoPollInterval = orig }()

				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/api/v3/text-to-video-pro/run":
						_ = json.NewEncoder(w).Encode(map[string]any{"id": "task-1"})
					case "/api/v3/text-to-video-pro/status/task-1":
						_ = json.NewEncoder(w).Encode(map[string]any{
							"status": "succeeded",
							"output": map[string]any{"video_url": mediaURL},
						})
					default:
						http.NotFound(w, r)
					}
				}))
				defer srv.Close()
				got, _, err := callBytePlusVideoGen(context.Background(), "sk-test", srv.URL, "seedance", "a clip", 5, "16:9", nil)
				return got, err
			},
		},
		{
			name: "gemini",
			run: func(t *testing.T, mediaURL string) ([]byte, error) {
				t.Helper()
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch {
					case r.URL.Path == "/models/veo:predictLongRunning":
						_ = json.NewEncoder(w).Encode(map[string]any{"name": "operations/op-1", "done": false})
					case r.URL.Path == "/operations/op-1":
						_ = json.NewEncoder(w).Encode(map[string]any{
							"done": true,
							"response": map[string]any{
								"generatedVideos": []map[string]any{
									{"video": map[string]any{"uri": mediaURL}},
								},
							},
						})
					default:
						http.NotFound(w, r)
					}
				}))
				defer srv.Close()
				got, _, err := (&CreateVideoTool{}).callGeminiVideoGen(context.Background(), "sk-test", srv.URL, "veo", "a clip", 5, "16:9", nil)
				return got, err
			},
		},
		{
			name: "minimax",
			run: func(t *testing.T, mediaURL string) ([]byte, error) {
				t.Helper()
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/video_generation":
						_ = json.NewEncoder(w).Encode(map[string]any{"task_id": "task-1"})
					case "/query/video_generation":
						_ = json.NewEncoder(w).Encode(map[string]any{"status": "Success", "file_id": "file-1"})
					case "/files/retrieve":
						_ = json.NewEncoder(w).Encode(map[string]any{
							"file": map[string]any{"download_url": mediaURL},
						})
					default:
						http.NotFound(w, r)
					}
				}))
				defer srv.Close()
				got, _, err := callMinimaxVideoGen(context.Background(), "sk-test", srv.URL, "video-01", map[string]any{"prompt": "a clip"})
				return got, err
			},
		},
		{
			name: "dashscope",
			run: func(t *testing.T, mediaURL string) ([]byte, error) {
				t.Helper()
				orig := dashScopeVideoPollInterval
				dashScopeVideoPollInterval = time.Millisecond
				defer func() { dashScopeVideoPollInterval = orig }()

				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					switch r.URL.Path {
					case "/api/v1/services/aigc/video-generation/video-synthesis":
						_ = json.NewEncoder(w).Encode(map[string]any{
							"output": map[string]any{"video_url": mediaURL},
						})
					default:
						http.NotFound(w, r)
					}
				}))
				defer srv.Close()
				got, _, err := callDashScopeVideoGen(context.Background(), "sk-test", srv.URL+"/compatible-mode/v1", "wan2.6-t2v", "a clip", 5, "16:9", nil)
				return got, err
			},
		},
	}

	for _, backend := range backends {
		t.Run(backend.name, func(t *testing.T) {
			var hits atomic.Int32
			canary := canaryServer(t, &hits)
			defer canary.Close()

			got, err := backend.run(t, canary.URL+"/private-video.mp4")
			if err == nil {
				t.Fatalf("expected SSRF rejection for provider-returned loopback URL, got %q bytes", got)
			}
			if !strings.Contains(err.Error(), "SSRF protection") {
				t.Errorf("expected SSRF protection error, got: %v", err)
			}
			if n := hits.Load(); n != 0 {
				t.Errorf("internal canary was reached %d times; provider media URL bypassed SSRF guard", n)
			}
		})
	}
}

// TestDownloadProviderMedia_BlocksSSRFTargets covers the shared helper's input
// validation directly, including private ranges and non-http(s) schemes.
func TestDownloadProviderMedia_BlocksSSRFTargets(t *testing.T) {
	cases := []struct {
		name string
		url  string
	}{
		{"loopback_ipv4", "http://127.0.0.1:9/video.mp4"},
		{"loopback_ipv6", "http://[::1]:9/video.mp4"},
		{"private_10", "http://10.0.0.5/video.mp4"},
		{"private_172", "http://172.16.5.5/video.mp4"},
		{"private_192", "http://192.168.1.1/video.mp4"},
		{"link_local_metadata", "http://169.254.169.254/latest/meta-data/"},
		{"alibaba_metadata", "http://100.100.100.200/latest/meta-data/"},
		{"blocked_hostname", "http://localhost/video.mp4"},
		{"internal_hostname", "http://metadata.google.internal/video.mp4"},
		{"file_scheme", "file:///etc/passwd"},
		{"gopher_scheme", "gopher://127.0.0.1:70/_GET"},
		{"empty_host", "https:///video.mp4"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := downloadProviderMedia(context.Background(), tc.url, nil); err == nil {
				t.Fatalf("expected %q to be blocked by SSRF guard, got nil error", tc.url)
			}
		})
	}
}

// TestDownloadProviderMedia_AllowsPublicMediaAndRedirects proves legitimate
// provider media downloads (including CDN redirects and auth headers) still
// work. Public CDN hosts cannot be dialed deterministically in unit tests, so
// the fixture uses the repo's standard test-only loopback bypass + allowlist.
func TestDownloadProviderMedia_AllowsPublicMediaAndRedirects(t *testing.T) {
	security.SetAllowLoopbackForTest(true)
	defer security.SetAllowLoopbackForTest(false)
	restoreAllow := security.SetOperatorAllowlistForTest("127.0.0.0/8")
	defer restoreAllow()

	want := []byte("real-mp4-bytes")
	var gotAPIKey string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/signed/video.mp4":
			gotAPIKey = r.Header.Get("X-Goog-Api-Key")
			http.Redirect(w, r, "/cdn/video.mp4", http.StatusFound)
		case "/cdn/video.mp4":
			_, _ = w.Write(want)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	headers := http.Header{"X-Goog-Api-Key": []string{"sk-test"}}
	got, err := downloadProviderMedia(context.Background(), srv.URL+"/signed/video.mp4", headers)
	if err != nil {
		t.Fatalf("legitimate media URL should succeed: %v", err)
	}
	if string(got) != string(want) {
		t.Errorf("body = %q, want %q", got, want)
	}
	if gotAPIKey != "sk-test" {
		t.Errorf("auth header = %q, want sk-test", gotAPIKey)
	}
}

// TestProviderMediaClient_RedirectGuards verifies that redirects are capped
// and refuse non-http(s) targets even when the initial URL was valid.
func TestProviderMediaClient_RedirectGuards(t *testing.T) {
	mk := func(u string) *http.Request {
		r, _ := http.NewRequest(http.MethodGet, u, nil)
		return r
	}
	if err := providerMediaClient.CheckRedirect(mk("file:///etc/passwd"), nil); err == nil {
		t.Error("expected non-http(s) redirect to be rejected")
	}
	via := make([]*http.Request, maxProviderMediaRedirects)
	for i := range via {
		via[i] = mk("https://cdn.example/video.mp4")
	}
	if err := providerMediaClient.CheckRedirect(mk("https://cdn.example/video.mp4"), via); err == nil {
		t.Error("expected redirect count cap to be enforced")
	}
}
