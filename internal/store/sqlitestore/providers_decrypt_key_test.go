//go:build sqlite || sqliteonly

package sqlitestore

import (
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/crypto"
)

func TestSQLiteProviderStoreDecryptKey(t *testing.T) {
	const key = "01234567890123456789012345678901"
	const otherKey = "abcdefghijklmnopqrstuvwxyz012345"
	enc, err := crypto.Encrypt("sk-secret", key)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}

	tests := []struct {
		name   string
		encKey string
		apiKey string
		want   string
	}{
		{name: "encrypted with key", encKey: key, apiKey: enc, want: "sk-secret"},
		{name: "encrypted without key", encKey: "", apiKey: enc, want: ""},
		{name: "encrypted with wrong key", encKey: otherKey, apiKey: enc, want: ""},
		{name: "plain without key", encKey: "", apiKey: "sk-plain", want: "sk-plain"},
		{name: "plain with key", encKey: key, apiKey: "sk-plain", want: "sk-plain"},
		{name: "empty", encKey: key, apiKey: "", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &SQLiteProviderStore{encKey: tt.encKey}
			if got := s.decryptKey(tt.apiKey, "test"); got != tt.want {
				t.Fatalf("decryptKey() = %q, want %q", got, tt.want)
			}
		})
	}
}
