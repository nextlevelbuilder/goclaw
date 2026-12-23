package gemini

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"unicode/utf8"

	"github.com/nextlevelbuilder/goclaw/internal/audio"
)

// synthesizeInteraction runs one unary request against the Interactions API,
// which serves the Gemini 3.8 TTS models.
//
// These models read the text verbatim, so no style prefix is added. The API
// accepts seed; temperature is deprecated there and penalties do not exist, so
// those are not sent.
func (p *Provider) synthesizeInteraction(ctx context.Context, model, voice, text string, opts audio.TTSOptions) (*audio.SynthResult, error) {
	var content []map[string]any
	var speechConfig any
	if len(opts.Speakers) > 0 {
		speakers := make([]map[string]any, len(opts.Speakers))
		for i, s := range opts.Speakers {
			speakers[i] = map[string]any{"speaker": s.Speaker, "voice": s.VoiceID}
		}
		speechConfig = map[string]any{"speakers": speakers}
		for _, turn := range splitTurns(text, opts.Speakers) {
			content = append(content, map[string]any{
				"type":        "text",
				"text":        turn.text,
				"annotations": []map[string]any{{"type": "speech_metadata", "speaker": turn.speaker}},
			})
		}
	} else {
		speechConfig = []map[string]any{{"voice": voice}}
		content = []map[string]any{{"type": "text", "text": text}}
	}

	generationConfig := map[string]any{"speech_config": speechConfig}
	if seed, ok := resolveGeminiIntExplicit(opts.Params, "seed"); ok {
		generationConfig["seed"] = seed
	}
	body, err := json.Marshal(map[string]any{
		"model":             model,
		"input":             []map[string]any{{"type": "user_input", "content": content}},
		"response_format":   map[string]any{"type": "audio"},
		"generation_config": generationConfig,
		// Interactions are retained by default; generateContent never stored them.
		"store": false,
	})
	if err != nil {
		return nil, fmt.Errorf("gemini: marshal request: %w", err)
	}

	respBytes, status, err := p.c.post(ctx, interactionsURL(p.c.apiBase), body)
	if err != nil {
		return nil, err
	}
	if err := checkStatus(status, respBytes); err != nil {
		return nil, err
	}
	return parseInteraction(respBytes)
}

// parseInteraction extracts the last audio block of the model output.
func parseInteraction(respBytes []byte) (*audio.SynthResult, error) {
	var resp struct {
		Status string `json:"status"`
		Steps  []struct {
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
				Data string `json:"data"`
			} `json:"content"`
		} `json:"steps"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(respBytes, &resp); err != nil {
		return nil, fmt.Errorf("gemini: parse response: %w", err)
	}

	var b64 string
	for _, step := range resp.Steps {
		if step.Type != "model_output" {
			continue
		}
		for _, c := range step.Content {
			if c.Type == "audio" && c.Data != "" {
				b64 = c.Data
			}
		}
	}
	if b64 == "" {
		if len(resp.Errors) > 0 {
			return nil, fmt.Errorf("gemini: interaction returned no audio (status=%s): %s", resp.Status, resp.Errors[0].Message)
		}
		return nil, fmt.Errorf("gemini: interaction returned no audio (status=%s)", resp.Status)
	}
	if resp.Status != "completed" {
		slog.Warn("tts.gemini.interaction-not-completed", "status", resp.Status)
	}

	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return nil, fmt.Errorf("gemini: base64 decode error: %w", err)
	}
	// Unary responses are already complete WAV files; only headerless PCM needs a header.
	if !isWAV(data) {
		data = Wrap(data)
	}
	return &audio.SynthResult{Audio: data, Extension: "wav", MimeType: "audio/wav"}, nil
}

// isWAV reports whether data starts with a RIFF/WAVE header.
func isWAV(data []byte) bool {
	return len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WAVE"))
}

type speakerTurn struct {
	speaker, text string
}

// splitTurns turns a "Name: line" transcript into one turn per speaker label,
// because 3.8 models would read an inline label aloud. Only configured speaker
// names count as labels; text before the first label goes to the first speaker.
func splitTurns(text string, speakers []audio.SpeakerVoice) []speakerTurn {
	var turns []speakerTurn
	current := speakerTurn{speaker: speakers[0].Speaker}
	flush := func() {
		if current.text = strings.TrimSpace(current.text); current.text != "" {
			turns = append(turns, current)
		}
	}
	for line := range strings.Lines(text) {
		if i := strings.IndexAny(line, ":："); i >= 0 {
			if name, known := matchSpeaker(line[:i], speakers); known {
				flush()
				current = speakerTurn{speaker: name}
				_, size := utf8.DecodeRuneInString(line[i:])
				line = line[i+size:]
			}
		}
		current.text += line
	}
	flush()
	return turns
}

func matchSpeaker(label string, speakers []audio.SpeakerVoice) (string, bool) {
	label = strings.TrimSpace(label)
	for _, s := range speakers {
		if label != "" && strings.EqualFold(label, strings.TrimSpace(s.Speaker)) {
			return s.Speaker, true
		}
	}
	return "", false
}
