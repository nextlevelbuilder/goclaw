package telegram

import (
	"reflect"
	"testing"
)

func TestPairingSenderMetadata(t *testing.T) {
	tests := []struct {
		name, username, displayName string
		want                        map[string]string
	}{
		{"both", "nva", "Nguyen Van A", map[string]string{"username": "nva", "display_name": "Nguyen Van A"}},
		{"no username", "", "Nguyen Van A", map[string]string{"display_name": "Nguyen Van A"}},
		{"no name", "nva", "", map[string]string{"username": "nva"}},
		{"empty", "", "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := pairingSenderMetadata(tt.username, tt.displayName); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("pairingSenderMetadata(%q, %q) = %v, want %v", tt.username, tt.displayName, got, tt.want)
			}
		})
	}
}
