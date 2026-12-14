package tools

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/nextlevelbuilder/goclaw/internal/providers"
)

var errMinimaxH3Submitted = errors.New("MiniMax H3 generation submitted")

func isMinimaxH3Image(model string) bool {
	return model == "MiniMax-H3-Image" || model == "MiniMax-H3-Image-Highspeed"
}

func minimaxH3Endpoint(apiBase string) string {
	base := strings.TrimRight(apiBase, "/")
	if base == "https://api.minimaxi.com/v1" {
		base = "https://api.minimax.cn/v1"
	}
	return base + "/images/generations"
}

func callMinimaxH3Image(ctx context.Context, key, apiBase, model, prompt string, params map[string]any) ([]byte, *providers.Usage, error) {
	body, err := json.Marshal(map[string]string{
		"model": model, "prompt": prompt, "aspect_ratio": minimaxImageAspectRatio(params),
		"response_format": "b64_json", "output_format": "png",
	})
	if err != nil {
		return nil, nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, minimaxH3Endpoint(apiBase), bytes.NewReader(body))
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+key)
	req.Header.Set("Content-Type", "application/json")
	// The POST is billable and non-idempotent, including on 307/308 redirects.
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errMinimaxH3Submitted, err)
	}
	defer resp.Body.Close()
	img, usage, err := readMinimaxH3Image(resp)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", errMinimaxH3Submitted, err)
	}
	return img, usage, nil
}

func readMinimaxH3Image(resp *http.Response) ([]byte, *providers.Usage, error) {
	if resp.StatusCode != http.StatusOK {
		var failure struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 32<<10)).Decode(&failure) == nil && failure.Error.Message != "" {
			return nil, nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, failure.Error.Message)
		}
		return nil, nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}

	var result struct {
		Data []struct {
			Base64 string `json:"b64_json"`
			Error  *struct {
				Code    string `json:"code"`
				Message string `json:"message"`
			} `json:"error"`
		} `json:"data"`
		Usage *struct {
			InputTokens     int `json:"input_tokens"`
			OutputTokens    int `json:"output_tokens"`
			TotalTokens     int `json:"total_tokens"`
			GeneratedImages int `json:"generated_images"`
		} `json:"usage"`
	}
	// create_image returns one PNG; the request uses the API default of n=1.
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxMediaDownloadBytes)).Decode(&result); err != nil {
		return nil, nil, fmt.Errorf("decode response: %w", err)
	}
	if len(result.Data) != 1 {
		return nil, nil, fmt.Errorf("expected one image, got %d", len(result.Data))
	}
	item := result.Data[0]
	if item.Error != nil {
		return nil, nil, fmt.Errorf("%s: %s", item.Error.Code, item.Error.Message)
	}
	if item.Base64 == "" {
		return nil, nil, fmt.Errorf("empty image data")
	}
	img, err := base64.StdEncoding.DecodeString(item.Base64)
	if err != nil {
		return nil, nil, fmt.Errorf("decode image: %w", err)
	}
	var usage *providers.Usage
	if u := result.Usage; u != nil {
		usage = &providers.Usage{
			PromptTokens: u.InputTokens, CompletionTokens: u.OutputTokens,
			TotalTokens: u.TotalTokens, ImageCount: u.GeneratedImages,
		}
	}
	return img, usage, nil
}
