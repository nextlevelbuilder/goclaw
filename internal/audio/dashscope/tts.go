// Package dashscope implements TTS synthesis via Alibaba Cloud Model Studio
// (DashScope / Bailian / Token Plan) SpeechSynthesizer REST API.
package dashscope

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nextlevelbuilder/goclaw/internal/audio"
)

const (
	defaultAPIBase    = "https://dashscope-intl.aliyuncs.com"
	defaultModel      = "qwen3-tts-flash"
	defaultVoice      = "Cherry"
	defaultFormat     = "mp3"
	defaultSampleRate = 24000
	defaultTimeoutMs  = 30000
	maxAudioBytes     = 50 * 1024 * 1024 // 50 MB safety cap
)

// Config bundles credentials and TTS defaults for Alibaba DashScope / Token Plan.
type Config struct {
	APIKey    string
	APIBase   string // optional; defaults to https://dashscope-intl.aliyuncs.com (supports Token Plan URLs)
	Model     string // default "qwen3-tts-flash"
	Voice     string // default "Cherry"
	Format    string // default "mp3" ("mp3", "wav", "opus", "pcm")
	TimeoutMs int    // default 30000
}

// Provider implements audio.TTSProvider and audio.DescribableProvider for DashScope.
type Provider struct {
	cfg    Config
	client *http.Client
}

// NewProvider constructs a DashScope TTS provider with defaults applied.
func NewProvider(cfg Config) *Provider {
	if cfg.APIBase == "" {
		cfg.APIBase = defaultAPIBase
	}
	if cfg.Model == "" {
		cfg.Model = defaultModel
	}
	if cfg.Voice == "" {
		cfg.Voice = defaultVoice
	}
	if cfg.Format == "" {
		cfg.Format = defaultFormat
	}
	timeout := defaultTimeoutMs
	if cfg.TimeoutMs > 0 {
		timeout = cfg.TimeoutMs
	}
	return &Provider{
		cfg:    cfg,
		client: &http.Client{Timeout: time.Duration(timeout) * time.Millisecond},
	}
}

// Name returns the stable provider identifier.
func (p *Provider) Name() string { return "dashscope" }

// speechEndpoint strips OpenAI/Anthropic compatibility path suffixes from apiBase
// and appends the DashScope / Token Plan SpeechSynthesizer endpoint.
func speechEndpoint(apiBase string) string {
	base := strings.TrimRight(strings.TrimSpace(apiBase), "/")
	if base == "" {
		base = defaultAPIBase
	}
	for _, suffix := range []string{
		"/compatible-mode/v1",
		"/compatible-mode",
		"/apps/anthropic/v1",
		"/apps/anthropic",
		"/openai/v1",
		"/openai",
		"/v1",
	} {
		if before, ok := strings.CutSuffix(base, suffix); ok {
			base = before
			break
		}
	}
	return base + "/api/v1/services/audio/tts/SpeechSynthesizer"
}

// Synthesize converts text to audio via the DashScope / Token Plan SpeechSynthesizer API.
// MUST NOT mutate opts.Params — reads only.
func (p *Provider) Synthesize(ctx context.Context, text string, opts audio.TTSOptions) (*audio.SynthResult, error) {
	if strings.TrimSpace(p.cfg.APIKey) == "" {
		return nil, fmt.Errorf("dashscope tts: api key is required")
	}

	model := opts.Model
	if model == "" {
		model = p.cfg.Model
	}
	voice := opts.Voice
	if voice == "" {
		voice = p.cfg.Voice
	}
	format := opts.Format
	if format == "" {
		if f, ok := opts.Params["format"].(string); ok && f != "" {
			format = f
		} else {
			format = p.cfg.Format
		}
	}
	format = strings.ToLower(strings.TrimSpace(format))
	if format == "" {
		format = defaultFormat
	}

	sampleRate := defaultSampleRate
	if sr, ok := extractIntParam(opts.Params, "sample_rate"); ok && sr > 0 {
		sampleRate = sr
	}

	reqPayload := map[string]any{
		"model": model,
		"input": map[string]any{
			"text":        text,
			"voice":       voice,
			"format":      format,
			"sample_rate": sampleRate,
		},
	}

	bodyBytes, err := json.Marshal(reqPayload)
	if err != nil {
		return nil, fmt.Errorf("dashscope tts: marshal request: %w", err)
	}

	endpoint := speechEndpoint(p.cfg.APIBase)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("dashscope tts: create request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.cfg.APIKey)

	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("dashscope tts: http request: %w", err)
	}
	defer resp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, maxAudioBytes))
	if err != nil {
		return nil, fmt.Errorf("dashscope tts: read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("dashscope tts: API error %d: %s", resp.StatusCode, truncateString(string(respBody), 500))
	}

	var apiResp struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Output  *struct {
			Audio *struct {
				Data string `json:"data"`
				URL  string `json:"url"`
			} `json:"audio"`
		} `json:"output"`
	}
	if err := json.Unmarshal(respBody, &apiResp); err != nil {
		return nil, fmt.Errorf("dashscope tts: parse response: %w", err)
	}
	if apiResp.Code != "" {
		return nil, fmt.Errorf("dashscope tts: %s: %s", apiResp.Code, apiResp.Message)
	}
	if apiResp.Output == nil || apiResp.Output.Audio == nil {
		return nil, fmt.Errorf("dashscope tts: missing output.audio in response")
	}

	var audioBytes []byte
	switch {
	case apiResp.Output.Audio.Data != "":
		audioBytes, err = base64.StdEncoding.DecodeString(apiResp.Output.Audio.Data)
		if err != nil {
			return nil, fmt.Errorf("dashscope tts: decode base64 audio: %w", err)
		}
	case apiResp.Output.Audio.URL != "":
		audioBytes, err = p.downloadAudio(ctx, apiResp.Output.Audio.URL)
		if err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("dashscope tts: empty audio data and url in response")
	}

	ext, mimeType := formatMeta(format)
	return &audio.SynthResult{
		Audio:     audioBytes,
		Extension: ext,
		MimeType:  mimeType,
	}, nil
}

func (p *Provider) downloadAudio(ctx context.Context, audioURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, audioURL, nil)
	if err != nil {
		return nil, fmt.Errorf("dashscope tts: create download request: %w", err)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("dashscope tts: download audio: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("dashscope tts: download error %d: %s", resp.StatusCode, string(body))
	}

	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAudioBytes+1))
	if err != nil {
		return nil, fmt.Errorf("dashscope tts: read audio: %w", err)
	}
	if len(data) > maxAudioBytes {
		return nil, fmt.Errorf("dashscope tts: audio exceeds max size of %d bytes", maxAudioBytes)
	}
	return data, nil
}

func formatMeta(format string) (ext, mimeType string) {
	switch format {
	case "wav":
		return "wav", "audio/wav"
	case "opus":
		return "opus", "audio/opus"
	case "pcm":
		return "pcm", "audio/pcm"
	default:
		return "mp3", "audio/mpeg"
	}
}

func extractIntParam(params map[string]any, key string) (int, bool) {
	if params == nil {
		return 0, false
	}
	switch v := params[key].(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		return int(v), true
	case string:
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
			return n, true
		}
		return 0, false
	default:
		return 0, false
	}
}

func truncateString(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}
