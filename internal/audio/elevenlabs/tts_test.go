package elevenlabs

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/audio"
)

func TestSynthesize_RejectsUnknownModel(t *testing.T) {
	t.Parallel()
	// Server must never be reached — validation runs before HTTP.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected upstream request for invalid model")
	}))
	defer srv.Close()

	p := NewTTSProvider(Config{APIKey: "k", BaseURL: srv.URL, VoiceID: "V"})
	_, err := p.Synthesize(context.Background(), "hi", audio.TTSOptions{Model: "bogus-model"})
	if err == nil {
		t.Fatal("expected error for unknown model, got nil")
	}
}

func TestSynthesize_EmptyModelPassesValidation(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/mpeg")
		_, _ = w.Write([]byte("AUDIO"))
	}))
	defer srv.Close()

	p := NewTTSProvider(Config{APIKey: "k", BaseURL: srv.URL, VoiceID: "V"})
	res, err := p.Synthesize(context.Background(), "hi", audio.TTSOptions{})
	if err != nil {
		t.Fatalf("Synthesize with empty model: %v", err)
	}
	if string(res.Audio) != "AUDIO" {
		t.Errorf("audio: got %q, want AUDIO", res.Audio)
	}
}

func TestSynthesize_AgentVoiceSettings(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			VoiceSettings map[string]json.RawMessage `json:"voice_settings"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for key, want := range map[string]float64{"speed": 1.1, "style": 0.4, "stability": 0.7} {
			var got float64
			if err := json.Unmarshal(request.VoiceSettings[key], &got); err != nil || got != want {
				t.Errorf("voice_settings.%s = %s, want %g", key, request.VoiceSettings[key], want)
			}
		}
		_, _ = w.Write([]byte("AUDIO"))
	}))
	defer srv.Close()

	manager := audio.NewManager(audio.ManagerConfig{})
	manager.RegisterTTS(NewTTSProvider(Config{APIKey: "k", BaseURL: srv.URL, VoiceID: "V"}))
	params := map[string]any{
		"voice_settings": map[string]any{"speed": 0.9, "style": 0.2, "stability": 0.7},
	}
	_, err := manager.SynthesizeWithFallbackAdapted(context.Background(), "hi",
		audio.TTSOptions{Params: params}, map[string]any{"speed": 1.1, "style": 0.4})
	if err != nil {
		t.Fatal(err)
	}
}
