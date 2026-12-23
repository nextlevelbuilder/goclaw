package gemini

import "slices"

// geminiModels is the static catalog of supported Gemini TTS model IDs.
// Source: https://ai.google.dev/gemini-api/docs/speech-generation (December 2026)
var geminiModels = []string{
	"gemini-3.8-flash-tts",
	"gemini-3.8-flash-lite-tts",
	// Legacy generateContent models: Google lists their shutdown as 2027-01-30.
	// Remove them after that date.
	// https://ai.google.dev/gemini-api/docs/deprecations
	"gemini-3.1-flash-tts-preview",
	"gemini-2.5-flash-preview-tts",
	"gemini-2.5-pro-preview-tts",
}

// defaultModel is the model used when none is specified.
const defaultModel = "gemini-3.8-flash-tts"

// isValidModel reports whether id is in the static model catalog.
func isValidModel(id string) bool {
	return slices.Contains(geminiModels, id)
}

// usesInteractionsAPI reports whether id is served by the Interactions API
// instead of generateContent.
func usesInteractionsAPI(id string) bool {
	return id == "gemini-3.8-flash-tts" || id == "gemini-3.8-flash-lite-tts"
}
