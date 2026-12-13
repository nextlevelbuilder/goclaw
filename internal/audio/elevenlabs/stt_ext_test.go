package elevenlabs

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
		{"audio/webm;codecs=opus", ".webm"},
		{"audio/x-wav", ".wav"},
		{"audio/x-m4a", ".m4a"},
		{"audio/opus", ".ogg"},
		{"audio/x-flac", ".flac"},
		{"application/octet-stream", ".bin"},
	}
	for _, tc := range cases {
		if got := extFromMime(tc.mime); got != tc.want {
			t.Errorf("extFromMime(%q) = %q, want %q", tc.mime, got, tc.want)
		}
	}
}
