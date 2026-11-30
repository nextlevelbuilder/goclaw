package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nextlevelbuilder/goclaw/internal/providers"
)

func TestCreateImageMinimaxH3(t *testing.T) {
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewGray(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	success := fmt.Sprintf(`{"data":[{"b64_json":"%s"}],"usage":{"input_tokens":2,"output_tokens":3,"total_tokens":5,"generated_images":1}}`, base64.StdEncoding.EncodeToString(img.Bytes()))
	for _, tc := range []struct {
		name, model     string
		status          int
		body, wantError string
	}{
		{"standard", "MiniMax-H3-Image", 200, success, ""},
		{"highspeed", "MiniMax-H3-Image-Highspeed", 200, success, ""},
		{"item error", "MiniMax-H3-Image", 200, `{"data":[{"error":{"code":"1027","message":"image withheld"}}]}`, "1027: image withheld"},
		{"service error", "MiniMax-H3-Image", 422, `{"error":{"type":"unprocessable_entity_error","http_code":"422","message":"invalid prompt"}}`, "invalid prompt"},
		{"redirect", "MiniMax-H3-Image", 307, "", "HTTP 307"},
		{"empty data", "MiniMax-H3-Image", 200, `{"data":[]}`, "expected one image"},
		{"malformed image", "MiniMax-H3-Image", 200, `{"data":[{"b64_json":"!"}]}`, "decode image"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posts atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				if r.Method != http.MethodPost || r.URL.Path != "/v1/images/generations" || r.Header.Get("Authorization") != "Bearer test-key" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				var body map[string]string
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				want := map[string]string{
					"model": tc.model, "prompt": "a tree", "aspect_ratio": "16:9",
					"response_format": "b64_json", "output_format": "png",
				}
				if !maps.Equal(body, want) {
					t.Errorf("request body: %v", body)
				}
				if tc.status == 307 {
					w.Header().Set("Location", "/redirected")
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			reg := providers.NewRegistry(nil)
			reg.Register(providers.NewOpenAIProvider("minimax", "test-key", srv.URL+"/v1", tc.model))
			entry := MediaProviderEntry{Provider: "minimax", Model: tc.model, Enabled: true, MaxRetries: 3, Timeout: 1}
			settings, err := json.Marshal(mediaProviderChain{Providers: []MediaProviderEntry{entry, entry}})
			if err != nil {
				t.Fatal(err)
			}
			ctx := WithBuiltinToolSettings(WithToolWorkspace(t.Context(), t.TempDir()), BuiltinToolSettings{"create_image": settings})
			result := NewCreateImageTool(reg).Execute(ctx, map[string]any{"prompt": "a tree", "aspect_ratio": "16:9"})
			if posts.Load() != 1 {
				t.Errorf("sent %d requests, want 1", posts.Load())
			}
			if tc.wantError != "" {
				if !result.IsError || !strings.Contains(result.ForLLM, tc.wantError) {
					t.Fatalf("error: %s", result.ForLLM)
				}
				return
			}
			if result.IsError || len(result.Media) != 1 || result.Usage == nil || result.Usage.TotalTokens != 5 || result.Usage.ImageCount != 1 {
				t.Fatalf("unexpected result: %+v", result)
			}
			out, err := os.ReadFile(result.Media[0].Path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := png.Decode(bytes.NewReader(out)); err != nil {
				t.Fatalf("saved image: %v", err)
			}
		})
	}
}

func TestMinimaxH3ChainTimeout(t *testing.T) {
	reg := providers.NewRegistry(nil)
	reg.Register(providers.NewOpenAIProvider("minimax", "test-key", "https://example.test/v1", "MiniMax-H3-Image"))
	for _, tc := range []struct {
		model            string
		configured, want int
	}{
		{"MiniMax-H3-Image", 1, 600}, {"MiniMax-H3-Image-Highspeed", 900, 900}, {"image-01", 12, 12},
	} {
		t.Run(tc.model, func(t *testing.T) {
			entry := MediaProviderEntry{Provider: "minimax", Model: tc.model, Timeout: tc.configured, MaxRetries: 1}
			before := time.Now()
			_, err := ExecuteWithChain(t.Context(), []MediaProviderEntry{entry}, reg, func(ctx context.Context, _ credentialProvider, _, _ string, _ map[string]any) ([]byte, *providers.Usage, error) {
				deadline, ok := ctx.Deadline()
				expected := time.Duration(tc.want) * time.Second
				if !ok || deadline.Before(before.Add(expected)) || deadline.After(time.Now().Add(expected)) {
					t.Errorf("unexpected chain deadline %v for %ds", deadline, tc.want)
				}
				return nil, nil, nil
			})
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMinimaxH3Endpoint(t *testing.T) {
	for _, tc := range []struct{ base, want string }{
		{"https://api.minimax.io/v1", "https://api.minimax.io/v1/images/generations"},
		{"https://api.minimax.cn/v1/", "https://api.minimax.cn/v1/images/generations"},
		{"https://api.minimaxi.com/v1", "https://api.minimax.cn/v1/images/generations"},
		{"https://gateway.example/region/v1", "https://gateway.example/region/v1/images/generations"},
	} {
		if got := minimaxH3Endpoint(tc.base); got != tc.want {
			t.Errorf("endpoint for %s = %s, want %s", tc.base, got, tc.want)
		}
	}
}
