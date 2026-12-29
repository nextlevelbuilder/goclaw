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

func TestDashScopeBaseHost(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"empty defaults to intl", "", "https://dashscope-intl.aliyuncs.com"},
		{"dashscope compatible-mode/v1", "https://dashscope-intl.aliyuncs.com/compatible-mode/v1", "https://dashscope-intl.aliyuncs.com"},
		{"token plan singapore", "https://token-plan.ap-southeast-1.maas.aliyuncs.com/compatible-mode/v1", "https://token-plan.ap-southeast-1.maas.aliyuncs.com"},
		{"token plan beijing", "https://token-plan.cn-beijing.maas.aliyuncs.com/compatible-mode/v1/", "https://token-plan.cn-beijing.maas.aliyuncs.com"},
		{"token plan anthropic", "https://token-plan.ap-southeast-1.maas.aliyuncs.com/apps/anthropic", "https://token-plan.ap-southeast-1.maas.aliyuncs.com"},
		{"coding plan v1", "https://coding-intl.dashscope.aliyuncs.com/v1", "https://coding-intl.dashscope.aliyuncs.com"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := dashScopeBaseHost(tc.in); got != tc.want {
				t.Fatalf("dashScopeBaseHost(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestProviderTypeFromName_AlibabaVariants(t *testing.T) {
	for _, name := range []string{
		"alibaba",
		"alibaba-token-plan",
		"alibaba-coding-plan",
		"dashscope",
		"dashscope-token-plan",
		"bailian",
		"bailian-token-plan",
		"alicloud-api",
		"alicloud-sub",
	} {
		if got := providerTypeFromName(name); got != "dashscope" {
			t.Errorf("providerTypeFromName(%q) = %q, want %q", name, got, "dashscope")
		}
	}
}

func TestCallDashScopeImageGen_SyncChoices(t *testing.T) {
	wantBytes := []byte("fake-png-bytes")
	var srvURL string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/services/aigc/multimodal-generation/generation":
			if r.Header.Get("Authorization") != "Bearer sk-sp-test" {
				t.Errorf("unexpected auth header: %q", r.Header.Get("Authorization"))
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{
					"choices": []map[string]any{
						{
							"message": map[string]any{
								"content": []map[string]any{
									{"image": srvURL + "/img.png"},
								},
							},
						},
					},
				},
			})
		case "/img.png":
			_, _ = w.Write(wantBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	got, _, err := callDashScopeImageGen(
		context.Background(),
		"sk-sp-test",
		srv.URL+"/compatible-mode/v1",
		"qwen-image-3.0-pro",
		"a red fox",
		map[string]any{"aspect_ratio": "16:9"},
	)
	if err != nil {
		t.Fatalf("callDashScopeImageGen error: %v", err)
	}
	if string(got) != string(wantBytes) {
		t.Fatalf("got %q, want %q", string(got), string(wantBytes))
	}
}

func TestCallDashScopeVideoGen_AsyncSuccess(t *testing.T) {
	// The fake provider and its fake CDN both live on the loopback test server;
	// enable the test-only SSRF bypass for this fixture.
	security.SetAllowLoopbackForTest(true)
	defer security.SetAllowLoopbackForTest(false)
	restoreAllow := security.SetOperatorAllowlistForTest("127.0.0.0/8")
	defer restoreAllow()

	origInterval := dashScopeVideoPollInterval
	dashScopeVideoPollInterval = time.Millisecond
	defer func() { dashScopeVideoPollInterval = origInterval }()

	wantVideo := []byte("fake-mp4-data")
	var polls atomic.Int32
	var srvURL string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/services/aigc/video-generation/video-synthesis":
			if r.Method != http.MethodPost {
				t.Errorf("expected POST, got %s", r.Method)
			}
			if r.Header.Get("X-DashScope-Async") != "enable" {
				t.Errorf("missing X-DashScope-Async: enable header")
			}
			if r.Header.Get("Authorization") != "Bearer sk-sp-video" {
				t.Errorf("unexpected Authorization: %q", r.Header.Get("Authorization"))
			}
			var reqBody map[string]any
			if err := json.NewDecoder(r.Body).Decode(&reqBody); err != nil {
				t.Errorf("decode submit body: %v", err)
			}
			if reqBody["model"] != "happyhorse-1.1-i2v" {
				t.Errorf("unexpected model: %v", reqBody["model"])
			}
			input, _ := reqBody["input"].(map[string]any)
			if imgURL, _ := input["img_url"].(string); !strings.HasPrefix(imgURL, "data:image/png;base64,") {
				t.Errorf("expected data URI img_url, got %q", imgURL)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{
					"task_id":     "task-123",
					"task_status": "PENDING",
				},
			})
		case "/api/v1/tasks/task-123":
			if r.Header.Get("X-DashScope-Async") != "" {
				t.Errorf("X-DashScope-Async must not be sent on poll requests")
			}
			n := polls.Add(1)
			w.Header().Set("Content-Type", "application/json")
			if n == 1 {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"output": map[string]any{"task_status": "RUNNING"},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{
					"task_status": "SUCCEEDED",
					"video_url":   srvURL + "/out.mp4",
				},
			})
		case "/out.mp4":
			_, _ = w.Write(wantVideo)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	got, _, err := callDashScopeVideoGen(
		context.Background(),
		"sk-sp-video",
		srv.URL+"/compatible-mode/v1",
		"happyhorse-1.1-i2v",
		"a cat jumping",
		5,
		"16:9",
		map[string]any{
			"image_base64": "YWJj",
			"image_mime":   "image/png",
		},
	)
	if err != nil {
		t.Fatalf("callDashScopeVideoGen error: %v", err)
	}
	if string(got) != string(wantVideo) {
		t.Fatalf("got %q, want %q", string(got), string(wantVideo))
	}
	if polls.Load() != 2 {
		t.Fatalf("expected 2 polls, got %d", polls.Load())
	}
}

func TestCallDashScopeVideoGen_TaskFailed(t *testing.T) {
	origInterval := dashScopeVideoPollInterval
	dashScopeVideoPollInterval = time.Millisecond
	defer func() { dashScopeVideoPollInterval = origInterval }()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/services/aigc/video-generation/video-synthesis":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{"task_id": "task-fail"},
			})
		case "/api/v1/tasks/task-fail":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{
					"task_status": "FAILED",
					"message":     "content policy violation",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	_, _, err := callDashScopeVideoGen(
		context.Background(),
		"sk-sp-video",
		srv.URL+"/apps/anthropic",
		"wan2.6-t2v",
		"test",
		5,
		"16:9",
		nil,
	)
	if err == nil || !strings.Contains(err.Error(), "content policy violation") {
		t.Fatalf("expected failure error with message, got: %v", err)
	}
}

type fakeVideoCreds struct{ base string }

func (f fakeVideoCreds) APIKey() string  { return "sk-sp-video" }
func (f fakeVideoCreds) APIBase() string { return f.base }

func TestCreateVideoDashScopeModelForInputImage(t *testing.T) {
	var gotModel string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model string `json:"model"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode submit body: %v", err)
		}
		gotModel = body.Model
		// Stop after the submit request; only the model is under test.
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer srv.Close()

	tests := []struct {
		name  string
		model string
		image string
		want  string
	}{
		{"default with image", videoGenModelDefaults["dashscope"], "YWJj", "wan2.6-i2v"},
		{"default without image", videoGenModelDefaults["dashscope"], "", "wan2.6-t2v"},
		{"configured model with image", "happyhorse-1.1-i2v", "YWJj", "happyhorse-1.1-i2v"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotModel = ""
			params := map[string]any{"prompt": "a cat jumping"}
			if tc.image != "" {
				params["image_base64"] = tc.image
			}
			_, _, err := (&CreateVideoTool{}).callProvider(context.Background(), fakeVideoCreds{srv.URL}, "dashscope", tc.model, params)
			if err == nil {
				t.Fatal("expected the stubbed API error")
			}
			if gotModel != tc.want {
				t.Fatalf("model = %q, want %q", gotModel, tc.want)
			}
		})
	}
}
