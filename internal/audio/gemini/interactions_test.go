package gemini

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/audio"
)

// interactionResponseWith builds a completed Interactions API response holding
// one audio block.
func interactionResponseWith(mimeType string, data []byte) []byte {
	b, _ := json.Marshal(map[string]any{
		"status": "completed",
		"steps": []map[string]any{{
			"type": "model_output",
			"content": []map[string]any{{
				"type":      "audio",
				"mime_type": mimeType,
				"data":      base64.StdEncoding.EncodeToString(data),
			}},
		}},
	})
	return b
}

func jsonValue(t *testing.T, raw string) any {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(raw), &v); err != nil {
		t.Fatalf("bad fixture: %v", err)
	}
	return v
}

func TestInteractions_DefaultModelRequestShape(t *testing.T) {
	srv, got := newMockServer(t, http.StatusOK, interactionResponseWith("audio/wav", Wrap(make([]byte, 64))))
	p := NewProvider(Config{APIKey: "test-key", APIBase: srv.URL + "/"})

	opts := audio.TTSOptions{Params: map[string]any{"seed": 7, "temperature": 0.5, "presencePenalty": 0.1}}
	if _, err := p.Synthesize(t.Context(), "Hello world", opts); err != nil {
		t.Fatalf("Synthesize: %v", err)
	}

	if got.path != "/v1beta/interactions" {
		t.Errorf("path = %q, want /v1beta/interactions", got.path)
	}
	if key := got.header.Get("x-goog-api-key"); key != "test-key" {
		t.Errorf("x-goog-api-key = %q, want test-key", key)
	}
	// The transcript is read verbatim by 3.8, so it must not carry the style prefix.
	want := jsonValue(t, `{
		"model": "gemini-3.8-flash-tts",
		"input": [{"type": "user_input", "content": [{"type": "text", "text": "Hello world"}]}],
		"response_format": {"type": "audio"},
		"generation_config": {"speech_config": [{"voice": "Kore"}], "seed": 7},
		"store": false
	}`)
	if !reflect.DeepEqual(any(got.body), want) {
		t.Errorf("body = %v\nwant   %v", got.body, want)
	}
}

func TestInteractions_MultiSpeakerRequestShape(t *testing.T) {
	srv, got := newMockServer(t, http.StatusOK, interactionResponseWith("audio/wav", Wrap(make([]byte, 64))))
	p := NewProvider(Config{APIKey: "k", APIBase: srv.URL, Model: "gemini-3.8-flash-lite-tts"})

	opts := audio.TTSOptions{Speakers: []audio.SpeakerVoice{
		{Speaker: "Joe", VoiceID: "Puck"},
		{Speaker: "Jane", VoiceID: "Kore"},
	}}
	if _, err := p.Synthesize(t.Context(), "Joe: Hi\nJane: Hello\nNote: bring tea", opts); err != nil {
		t.Fatalf("Synthesize: %v", err)
	}

	want := jsonValue(t, `{
		"model": "gemini-3.8-flash-lite-tts",
		"input": [{"type": "user_input", "content": [
			{"type": "text", "text": "Hi", "annotations": [{"type": "speech_metadata", "speaker": "Joe"}]},
			{"type": "text", "text": "Hello\nNote: bring tea", "annotations": [{"type": "speech_metadata", "speaker": "Jane"}]}
		]}],
		"response_format": {"type": "audio"},
		"generation_config": {"speech_config": {"speakers": [
			{"speaker": "Joe", "voice": "Puck"},
			{"speaker": "Jane", "voice": "Kore"}
		]}},
		"store": false
	}`)
	if !reflect.DeepEqual(any(got.body), want) {
		t.Errorf("body = %v\nwant   %v", got.body, want)
	}
}

func TestSplitTurns(t *testing.T) {
	speakers := []audio.SpeakerVoice{{Speaker: "Joe"}, {Speaker: "Jane"}}
	cases := []struct {
		name, text string
		want       []speakerTurn
	}{
		{"unlabelled text goes to the first speaker", "Hello there", []speakerTurn{{"Joe", "Hello there"}}},
		{"leading text before a label", "Intro\nJane: Hi", []speakerTurn{{"Joe", "Intro"}, {"Jane", "Hi"}}},
		{"case and spacing", " joe : Hi\r\nJANE:Yo", []speakerTurn{{"Joe", "Hi"}, {"Jane", "Yo"}}},
		{"label on its own line", "Joe:\nHi\n\nJane:\n", []speakerTurn{{"Joe", "Hi"}}},
		{"full-width colon", "Joe：你好\nJane：再见", []speakerTurn{{"Joe", "你好"}, {"Jane", "再见"}}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := splitTurns(c.text, speakers); !reflect.DeepEqual(got, c.want) {
				t.Errorf("splitTurns = %v, want %v", got, c.want)
			}
		})
	}
}

// TestSynthesize_WAVNotWrappedTwice covers both audio paths: a WAV payload must
// pass through untouched, headerless PCM must gain exactly one header.
func TestSynthesize_WAVNotWrappedTwice(t *testing.T) {
	pcm := bytes.Repeat([]byte{0x01, 0x02}, 256)
	wav := Wrap(pcm)
	cases := []struct {
		name, model string
		resp        []byte
	}{
		{"interactions WAV", "gemini-3.8-flash-tts", interactionResponseWith("audio/wav", wav)},
		{"interactions L16", "gemini-3.8-flash-tts", interactionResponseWith("audio/l16", pcm)},
		{"legacy L16", "gemini-3.1-flash-tts-preview", geminiResponseWith(base64.StdEncoding.EncodeToString(pcm))},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, _ := newMockServer(t, http.StatusOK, c.resp)
			p := NewProvider(Config{APIKey: "k", APIBase: srv.URL, Model: c.model})
			res, err := p.Synthesize(t.Context(), "hi", audio.TTSOptions{})
			if err != nil {
				t.Fatalf("Synthesize: %v", err)
			}
			if !bytes.Equal(res.Audio, wav) {
				t.Errorf("audio = %d bytes, want the %d-byte WAV with one header", len(res.Audio), len(wav))
			}
			if res.MimeType != "audio/wav" || res.Extension != "wav" {
				t.Errorf("got %s/%s, want audio/wav and wav", res.MimeType, res.Extension)
			}
		})
	}
}

func TestInteractions_Errors(t *testing.T) {
	cases := []struct {
		name   string
		status int
		body   string
		want   string
	}{
		{"auth", http.StatusUnauthorized, `{}`, "auth error"},
		{"rate limit", http.StatusTooManyRequests, `{}`, "rate limit"},
		{"bad request", http.StatusBadRequest, `{"error":{"message":"invalid voice"}}`, "unexpected status 400"},
		{"failed", http.StatusOK, `{"status":"failed","errors":[{"message":"blocked by safety"}]}`, "status=failed): blocked by safety"},
		{"no audio", http.StatusOK, `{"status":"completed","steps":[]}`, "no audio"},
		{"bad base64", http.StatusOK, `{"steps":[{"type":"model_output","content":[{"type":"audio","data":"!!"}]}]}`, "base64"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, _ := newMockServer(t, c.status, []byte(c.body))
			p := NewProvider(Config{APIKey: "k", APIBase: srv.URL, Model: "gemini-3.8-flash-tts"})
			_, err := p.Synthesize(t.Context(), "hi", audio.TTSOptions{})
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("err = %v, want it to contain %q", err, c.want)
			}
		})
	}
}
