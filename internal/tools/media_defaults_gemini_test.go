package tools

import (
	"context"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/providers"
)

// gemini-2.5-flash is deprecated on the Gemini API (requests are routed to
// gemini-3.5-flash-lite); media tool defaults must follow the provider's
// maintained default model.
func TestMediaDefaultsGeminiModel(t *testing.T) {
	maps := map[string]map[string]string{
		"read_image":    visionModelDefaults,
		"read_audio":    audioModelDefaults,
		"read_document": documentModelDefaults,
		"read_video":    videoModelDefaults,
	}
	for name, m := range maps {
		if got := m["gemini"]; got != providers.GeminiDefaultModel {
			t.Errorf("%s gemini default = %q, want %q", name, got, providers.GeminiDefaultModel)
		}
	}
}

func TestMediaDefaultsGeminiChain(t *testing.T) {
	chain := ResolveMediaProviderChain(context.Background(), "read_image", "gemini", "",
		visionProviderPriority, visionModelDefaults, nil)
	if len(chain) == 0 || chain[0].Model != providers.GeminiDefaultModel {
		t.Fatalf("chain = %+v, want first model %q", chain, providers.GeminiDefaultModel)
	}
}
