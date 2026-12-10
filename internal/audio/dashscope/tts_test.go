package dashscope_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/audio"
	"github.com/nextlevelbuilder/goclaw/internal/audio/dashscope"
)

func TestSynthesize_URLResponse(t *testing.T) {
	wantAudio := []byte("fake-mp3-audio-bytes")
	var srvURL string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/services/audio/tts/SpeechSynthesizer":
			if r.Header.Get("Authorization") != "Bearer sk-sp-tts" {
				t.Errorf("unexpected auth header: %q", r.Header.Get("Authorization"))
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode body: %v", err)
			}
			if body["model"] != "qwen-audio-3.0-tts-plus" {
				t.Errorf("unexpected model: %v", body["model"])
			}
			in, _ := body["input"].(map[string]any)
			if in["voice"] != "Cherry" || in["text"] != "hello world" {
				t.Errorf("unexpected input: %v", in)
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"output": map[string]any{
					"audio": map[string]any{
						"url": srvURL + "/audio.mp3",
					},
				},
			})
		case "/audio.mp3":
			_, _ = w.Write(wantAudio)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	p := dashscope.NewProvider(dashscope.Config{
		APIKey:  "sk-sp-tts",
		APIBase: srv.URL + "/compatible-mode/v1",
		Model:   "qwen-audio-3.0-tts-plus",
	})

	res, err := p.Synthesize(context.Background(), "hello world", audio.TTSOptions{})
	if err != nil {
		t.Fatalf("Synthesize error: %v", err)
	}
	if string(res.Audio) != string(wantAudio) {
		t.Fatalf("got %q, want %q", string(res.Audio), string(wantAudio))
	}
	if res.Extension != "mp3" || res.MimeType != "audio/mpeg" {
		t.Fatalf("unexpected format meta: ext=%q mime=%q", res.Extension, res.MimeType)
	}
}

func TestSynthesize_Base64ResponseAndTokenPlanAnthropicBase(t *testing.T) {
	wantAudio := []byte("fake-wav-data")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/services/audio/tts/SpeechSynthesizer" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"output": map[string]any{
				"audio": map[string]any{
					"data": base64.StdEncoding.EncodeToString(wantAudio),
				},
			},
		})
	}))
	defer srv.Close()

	p := dashscope.NewProvider(dashscope.Config{
		APIKey:  "sk-sp-tts",
		APIBase: srv.URL + "/apps/anthropic",
		Format:  "wav",
	})

	res, err := p.Synthesize(context.Background(), "hi", audio.TTSOptions{Format: "wav"})
	if err != nil {
		t.Fatalf("Synthesize error: %v", err)
	}
	if string(res.Audio) != string(wantAudio) {
		t.Fatalf("got %q, want %q", string(res.Audio), string(wantAudio))
	}
	if res.Extension != "wav" || res.MimeType != "audio/wav" {
		t.Fatalf("unexpected format meta: ext=%q mime=%q", res.Extension, res.MimeType)
	}
}

func TestCapabilities(t *testing.T) {
	caps := (&dashscope.Provider{}).Capabilities()
	if caps.Provider != "dashscope" || !caps.RequiresAPIKey {
		t.Fatalf("unexpected capabilities: %+v", caps)
	}
	if len(caps.Models) == 0 || len(caps.Voices) == 0 {
		t.Fatalf("expected non-empty models and voices: %+v", caps)
	}
}
