package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/nextlevelbuilder/goclaw/internal/providers"
)

// dashScopeVideoPollInterval is the delay between task polls (overridable in tests).
var dashScopeVideoPollInterval = 10 * time.Second

// dashScopeVideoEndpoint derives the DashScope / Alibaba Token Plan video synthesis
// endpoint from the stored api_base.
func dashScopeVideoEndpoint(apiBase string) string {
	return dashScopeBaseHost(apiBase) + "/api/v1/services/aigc/video-generation/video-synthesis"
}

// aspectRatioToDashScopeVideoSize converts aspect_ratio (or explicit size param)
// into DashScope video size format ("1280*720", "720*1280", "960*960").
func aspectRatioToDashScopeVideoSize(aspectRatio string, params map[string]any) string {
	if s := GetParamString(params, "size", ""); s != "" {
		return s
	}
	switch aspectRatio {
	case "9:16":
		return "720*1280"
	case "1:1":
		return "960*960"
	default:
		return "1280*720"
	}
}

// callDashScopeVideoGen calls the Alibaba Cloud DashScope / Model Studio Token Plan
// video generation API (async submit-and-poll).
// Supports both text-to-video and image-to-video (when image_base64 is present in params).
// Flow: POST /api/v1/services/aigc/video-generation/video-synthesis (X-DashScope-Async: enable)
// → GET /api/v1/tasks/{task_id} → download output.video_url.
func callDashScopeVideoGen(ctx context.Context, apiKey, apiBase, model, prompt string, duration int, aspectRatio string, params map[string]any) ([]byte, *providers.Usage, error) {
	endpoint := dashScopeVideoEndpoint(apiBase)

	inputBody := map[string]any{
		"prompt": prompt,
	}
	if imgB64 := GetParamString(params, "image_base64", ""); imgB64 != "" {
		imgMime := GetParamString(params, "image_mime", "image/png")
		inputBody["img_url"] = fmt.Sprintf("data:%s;base64,%s", imgMime, imgB64)
	}

	parametersBody := map[string]any{
		"size":          aspectRatioToDashScopeVideoSize(aspectRatio, params),
		"prompt_extend": GetParamBool(params, "prompt_extend", true),
	}
	if duration > 0 {
		parametersBody["duration"] = duration
	}

	body := map[string]any{
		"model":      model,
		"input":      inputBody,
		"parameters": parametersBody,
	}

	jsonBody, err := json.Marshal(body)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(jsonBody))
	if err != nil {
		return nil, nil, fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	req.Header.Set("X-DashScope-Async", "enable")

	client := &http.Client{} // timeout governed by chain context
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("http request: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, nil, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("API error %d: %s", resp.StatusCode, truncateBytes(respBody, 500))
	}

	var submitResp struct {
		Output *struct {
			TaskID   string `json:"task_id"`
			VideoURL string `json:"video_url"`
		} `json:"output"`
	}
	if err := json.Unmarshal(respBody, &submitResp); err != nil {
		return nil, nil, fmt.Errorf("parse submit response: %w", err)
	}
	if submitResp.Output == nil {
		return nil, nil, fmt.Errorf("no output in DashScope video response: %s", truncateBytes(respBody, 300))
	}

	// Handle synchronous video_url if returned directly.
	if submitResp.Output.VideoURL != "" {
		return downloadDashScopeVideo(ctx, submitResp.Output.VideoURL, client)
	}
	if submitResp.Output.TaskID == "" {
		return nil, nil, fmt.Errorf("no task_id in DashScope video response: %s", truncateBytes(respBody, 300))
	}

	return dashScopePollVideoTask(ctx, apiKey, apiBase, submitResp.Output.TaskID, client)
}

// dashScopePollVideoTask polls the DashScope task API until video synthesis completes,
// then downloads the video bytes. Max wait ~10 minutes (60 polls × 10s).
func dashScopePollVideoTask(ctx context.Context, apiKey, apiBase, taskID string, client *http.Client) ([]byte, *providers.Usage, error) {
	pollURL := dashScopeTaskEndpoint(apiBase, taskID)
	slog.Info("create_video: DashScope task started, polling", "task_id", taskID)

	const maxPolls = 60

	for i := range maxPolls {
		select {
		case <-ctx.Done():
			return nil, nil, ctx.Err()
		case <-time.After(dashScopeVideoPollInterval):
		}

		// Note: do NOT set X-DashScope-Async header on task status queries.
		pollReq, err := http.NewRequestWithContext(ctx, http.MethodGet, pollURL, nil)
		if err != nil {
			return nil, nil, fmt.Errorf("create poll request: %w", err)
		}
		pollReq.Header.Set("Authorization", "Bearer "+apiKey)

		pollResp, err := client.Do(pollReq)
		if err != nil {
			slog.Warn("create_video: DashScope poll error, retrying", "error", err, "attempt", i+1)
			continue
		}

		pollBody, _ := io.ReadAll(pollResp.Body)
		pollResp.Body.Close()

		if pollResp.StatusCode != http.StatusOK {
			return nil, nil, fmt.Errorf("poll API error %d: %s", pollResp.StatusCode, truncateBytes(pollBody, 500))
		}

		var taskResp struct {
			Output *struct {
				TaskStatus string `json:"task_status"`
				VideoURL   string `json:"video_url"`
				Message    string `json:"message"`
				Code       string `json:"code"`
			} `json:"output"`
		}
		if err := json.Unmarshal(pollBody, &taskResp); err != nil {
			return nil, nil, fmt.Errorf("parse poll response: %w", err)
		}
		if taskResp.Output == nil {
			continue
		}

		switch taskResp.Output.TaskStatus {
		case "SUCCEEDED":
			if taskResp.Output.VideoURL == "" {
				return nil, nil, fmt.Errorf("DashScope video task %s succeeded but no video_url returned", taskID)
			}
			return downloadDashScopeVideo(ctx, taskResp.Output.VideoURL, client)
		case "FAILED", "CANCELED":
			if taskResp.Output.Message != "" {
				return nil, nil, fmt.Errorf("DashScope video task %s %s: %s", taskID, taskResp.Output.TaskStatus, taskResp.Output.Message)
			}
			return nil, nil, fmt.Errorf("DashScope video task %s %s", taskID, taskResp.Output.TaskStatus)
		default:
			slog.Info("create_video: DashScope task pending", "attempt", i+1, "status", taskResp.Output.TaskStatus)
		}
	}

	return nil, nil, fmt.Errorf("DashScope video task %s timed out after %d polls", taskID, maxPolls)
}

func downloadDashScopeVideo(ctx context.Context, videoURL string, client *http.Client) ([]byte, *providers.Usage, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, videoURL, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("create download request: %w", err)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("download video: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(resp.Body)
		return nil, nil, fmt.Errorf("download error %d: %s", resp.StatusCode, truncateBytes(body, 300))
	}

	videoBytes, err := limitedReadAll(resp.Body, maxMediaDownloadBytes)
	if err != nil {
		return nil, nil, fmt.Errorf("read video data: %w", err)
	}
	return videoBytes, nil, nil
}
