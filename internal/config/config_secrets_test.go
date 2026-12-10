package config

import "testing"

func TestTtsGeminiAndDashScopeSecrets(t *testing.T) {
	t.Run("MaskedCopy masks Gemini and DashScope TTS API keys", func(t *testing.T) {
		cfg := Default()
		cfg.Tts.Gemini.APIKey = "gemini-secret-key"
		cfg.Tts.DashScope.APIKey = "sk-sp-dashscope-secret"

		masked := cfg.MaskedCopy()
		if masked.Tts.Gemini.APIKey != secretMask {
			t.Errorf("MaskedCopy().Tts.Gemini.APIKey = %q, want %q", masked.Tts.Gemini.APIKey, secretMask)
		}
		if masked.Tts.DashScope.APIKey != secretMask {
			t.Errorf("MaskedCopy().Tts.DashScope.APIKey = %q, want %q", masked.Tts.DashScope.APIKey, secretMask)
		}
		// Original must remain unchanged.
		if cfg.Tts.Gemini.APIKey != "gemini-secret-key" {
			t.Errorf("original Tts.Gemini.APIKey mutated: %q", cfg.Tts.Gemini.APIKey)
		}
		if cfg.Tts.DashScope.APIKey != "sk-sp-dashscope-secret" {
			t.Errorf("original Tts.DashScope.APIKey mutated: %q", cfg.Tts.DashScope.APIKey)
		}
	})

	t.Run("StripSecrets clears Gemini and DashScope TTS API keys", func(t *testing.T) {
		cfg := Default()
		cfg.Tts.Gemini.APIKey = "gemini-secret-key"
		cfg.Tts.DashScope.APIKey = "sk-sp-dashscope-secret"

		cfg.StripSecrets()
		if cfg.Tts.Gemini.APIKey != "" {
			t.Errorf("Tts.Gemini.APIKey = %q, want empty", cfg.Tts.Gemini.APIKey)
		}
		if cfg.Tts.DashScope.APIKey != "" {
			t.Errorf("Tts.DashScope.APIKey = %q, want empty", cfg.Tts.DashScope.APIKey)
		}
	})

	t.Run("StripMaskedSecrets strips mask and preserves real values", func(t *testing.T) {
		cfg := Default()
		cfg.Tts.Gemini.APIKey = secretMask
		cfg.Tts.DashScope.APIKey = "real-dashscope-key"

		cfg.StripMaskedSecrets()
		if cfg.Tts.Gemini.APIKey != "" {
			t.Errorf("Tts.Gemini.APIKey = %q, want empty after stripping mask", cfg.Tts.Gemini.APIKey)
		}
		if cfg.Tts.DashScope.APIKey != "real-dashscope-key" {
			t.Errorf("Tts.DashScope.APIKey = %q, want real-dashscope-key", cfg.Tts.DashScope.APIKey)
		}

		cfg.Tts.DashScope.APIKey = secretMask
		cfg.StripMaskedSecrets()
		if cfg.Tts.DashScope.APIKey != "" {
			t.Errorf("Tts.DashScope.APIKey = %q, want empty after stripping mask", cfg.Tts.DashScope.APIKey)
		}
	})

	t.Run("ApplyDBSecrets and ExtractDBSecrets round-trip Gemini and DashScope TTS API keys", func(t *testing.T) {
		cfg := Default()
		cfg.ApplyDBSecrets(map[string]string{
			"tts.gemini.api_key":    "db-gemini-key",
			"tts.dashscope.api_key": "db-dashscope-key",
		})
		if cfg.Tts.Gemini.APIKey != "db-gemini-key" {
			t.Errorf("Tts.Gemini.APIKey = %q, want db-gemini-key", cfg.Tts.Gemini.APIKey)
		}
		if cfg.Tts.DashScope.APIKey != "db-dashscope-key" {
			t.Errorf("Tts.DashScope.APIKey = %q, want db-dashscope-key", cfg.Tts.DashScope.APIKey)
		}

		extracted := cfg.ExtractDBSecrets()
		if extracted["tts.gemini.api_key"] != "db-gemini-key" {
			t.Errorf("extracted[tts.gemini.api_key] = %q, want db-gemini-key", extracted["tts.gemini.api_key"])
		}
		if extracted["tts.dashscope.api_key"] != "db-dashscope-key" {
			t.Errorf("extracted[tts.dashscope.api_key] = %q, want db-dashscope-key", extracted["tts.dashscope.api_key"])
		}
	})
}
