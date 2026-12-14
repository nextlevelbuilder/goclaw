package gateway

import (
	"reflect"
	"testing"
)

func TestBrowserPairingMetadata(t *testing.T) {
	tests := []struct {
		in   string
		want map[string]string
	}{
		{"dragon", map[string]string{"user_id": "dragon"}},
		{"  dragon ", map[string]string{"user_id": "dragon"}},
		{"", nil},
		{"   ", nil},
	}
	for _, tt := range tests {
		if got := browserPairingMetadata(tt.in); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("browserPairingMetadata(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}
