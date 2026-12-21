package methods

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"

	"github.com/nextlevelbuilder/goclaw/internal/gateway"
	"github.com/nextlevelbuilder/goclaw/internal/permissions"
	"github.com/nextlevelbuilder/goclaw/pkg/protocol"
)

func TestWSCreateAPIKey_ExpiresInValidation(t *testing.T) {
	tests := []struct {
		name          string
		params        map[string]any
		wantCreated   bool
		wantExpiresAt bool
	}{
		{
			name: "zero expires_in creates never-expiring key",
			params: map[string]any{
				"name":       "zero-exp",
				"scopes":     []string{"operator.read"},
				"expires_in": 0,
			},
			wantCreated:   true,
			wantExpiresAt: false,
		},
		{
			name: "negative expires_in rejected",
			params: map[string]any{
				"name":       "neg-exp",
				"scopes":     []string{"operator.read"},
				"expires_in": -60,
			},
			wantCreated: false,
		},
		{
			name: "omitted expires_in creates never-expiring key",
			params: map[string]any{
				"name":   "never-exp",
				"scopes": []string{"operator.read"},
			},
			wantCreated:   true,
			wantExpiresAt: false,
		},
		{
			name: "positive expires_in creates expiring key",
			params: map[string]any{
				"name":       "pos-exp",
				"scopes":     []string{"operator.read"},
				"expires_in": 3600,
			},
			wantCreated:   true,
			wantExpiresAt: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stub := newStubAPIKeyStore()
			m := NewAPIKeysMethods(stub)
			client := gateway.NewTestClient(permissions.RoleAdmin, uuid.New(), "user-1")

			raw, err := json.Marshal(tc.params)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			req := &protocol.RequestFrame{
				Type:   protocol.FrameTypeRequest,
				ID:     "create-req-1",
				Method: protocol.MethodAPIKeysCreate,
				Params: raw,
			}

			m.handleCreate(wsCallCtx(client), client, req)

			stub.mu.Lock()
			createdCount := len(stub.byID)
			var expiresAtSet bool
			for _, k := range stub.byID {
				expiresAtSet = k.ExpiresAt != nil
			}
			stub.mu.Unlock()

			if tc.wantCreated {
				if createdCount != 1 {
					t.Fatalf("expected 1 key created, got %d", createdCount)
				}
				if expiresAtSet != tc.wantExpiresAt {
					t.Fatalf("expected expires_at set=%v, got %v", tc.wantExpiresAt, expiresAtSet)
				}
			} else if createdCount != 0 {
				t.Fatalf("expected 0 keys created for invalid expires_in, got %d", createdCount)
			}
		})
	}
}
