package openaicompat

import "testing"

func TestExtFromMimeNormalizesMimeTypes(t *testing.T) {
	cases := []struct {
		mime string
		want string
	}{
		{"audio/ogg", ".ogg"},
		{"audio/ogg; codecs=opus", ".ogg"},
		{"audio/ogg;codecs=opus", ".ogg"},
		{"Audio/OGG", ".ogg"},
		{" audio/mpeg ", ".mp3"},
		{"AUDIO/X-WAV", ".wav"},
		{"audio/webm;codecs=opus", ".webm"},
		{"audio/L16; rate=16000", ".pcm"},
		{"audio/x-m4a", ".m4a"},
		{"application/octet-stream", ".bin"},
	}
	for _, tc := range cases {
		if got := extFromMime(tc.mime); got != tc.want {
			t.Errorf("extFromMime(%q) = %q, want %q", tc.mime, got, tc.want)
		}
	}
}
