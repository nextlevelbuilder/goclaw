package config

import "testing"

func TestProviderChannelAndCompatSecrets(t *testing.T) {
	fields := map[string]func(*Config) *string{
		"providers.novita.api_key":          func(c *Config) *string { return &c.Providers.Novita.APIKey },
		"providers.byteplus.api_key":        func(c *Config) *string { return &c.Providers.BytePlus.APIKey },
		"providers.byteplus_coding.api_key": func(c *Config) *string { return &c.Providers.BytePlusCoding.APIKey },
		"channels.telegram.stt_api_key":     func(c *Config) *string { return &c.Channels.Telegram.STTAPIKey },
		"channels.discord.stt_api_key":      func(c *Config) *string { return &c.Channels.Discord.STTAPIKey },
		"channels.feishu.stt_api_key":       func(c *Config) *string { return &c.Channels.Feishu.STTAPIKey },
		"channels.slack.user_token":         func(c *Config) *string { return &c.Channels.Slack.UserToken },
		"tts.openai_compat.api_key":         func(c *Config) *string { return &c.Tts.OpenAICompat.APIKey },
	}

	for key, field := range fields {
		t.Run(key, func(t *testing.T) {
			cfg := Default()
			*field(cfg) = "real-secret"

			if got := *field(cfg.MaskedCopy()); got != secretMask {
				t.Errorf("MaskedCopy() = %q, want %q", got, secretMask)
			}
			if got := *field(cfg); got != "real-secret" {
				t.Errorf("original mutated: %q", got)
			}

			// Startup reads these from config.json, so they stay in the file.
			cfg.StripSecrets()
			if got := *field(cfg); got != "real-secret" {
				t.Errorf("StripSecrets() = %q, want real-secret", got)
			}

			*field(cfg) = secretMask
			cfg.StripMaskedSecrets()
			if got := *field(cfg); got != "" {
				t.Errorf("StripMaskedSecrets() left %q", got)
			}
		})
	}
}
