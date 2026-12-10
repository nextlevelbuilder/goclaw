package dashscope

import "github.com/nextlevelbuilder/goclaw/internal/audio"

var dashScopeModels = []string{
	"qwen3-tts-flash",
	"qwen-audio-3.0-tts-plus",
	"qwen-tts",
	"cosyvoice-v2",
}

var dashScopeVoices = []audio.VoiceOption{
	{VoiceID: "Cherry", Name: "Cherry"},
	{VoiceID: "Serena", Name: "Serena"},
	{VoiceID: "Ethan", Name: "Ethan"},
	{VoiceID: "Chelsie", Name: "Chelsie"},
	{VoiceID: "longanhuan_v3.1", Name: "Longanhuan v3.1"},
}

var dashScopeParams = []audio.ParamSchema{
	{
		Key:     "format",
		Type:    audio.ParamTypeEnum,
		Label:   "Output Format",
		Default: defaultFormat,
		Enum: []audio.EnumOption{
			{Value: "mp3", Label: "MP3"},
			{Value: "wav", Label: "WAV"},
			{Value: "opus", Label: "Opus"},
			{Value: "pcm", Label: "PCM"},
		},
	},
	{
		Key:     "sample_rate",
		Type:    audio.ParamTypeEnum,
		Label:   "Sample Rate",
		Default: "24000",
		Enum: []audio.EnumOption{
			{Value: "16000", Label: "16 kHz"},
			{Value: "24000", Label: "24 kHz"},
			{Value: "48000", Label: "48 kHz"},
		},
	},
}

// Capabilities returns the static capability catalog for DashScope / Token Plan TTS.
func (p *Provider) Capabilities() audio.ProviderCapabilities {
	return audio.ProviderCapabilities{
		Provider:       "dashscope",
		DisplayName:    "Alibaba DashScope / Token Plan TTS",
		RequiresAPIKey: true,
		Models:         dashScopeModels,
		Voices:         dashScopeVoices,
		Params:         dashScopeParams,
	}
}
