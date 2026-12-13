package audio

import "testing"

func TestLegacyExtFromMimeNormalizesMimeTypes(t *testing.T) {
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
		{"application/octet-stream", ""},
	}
	for _, tc := range cases {
		if got := legacyExtFromMime(tc.mime); got != tc.want {
			t.Errorf("legacyExtFromMime(%q) = %q, want %q", tc.mime, got, tc.want)
		}
	}
}
