package mcp

import (
	"context"
	"math"
	"sync"
	"testing"

	"github.com/google/uuid"
	mcpgo "github.com/mark3labs/mcp-go/mcp"

	"github.com/nextlevelbuilder/goclaw/internal/store"
)

type stubMCPAPIKeyStore struct {
	mu   sync.Mutex
	byID map[uuid.UUID]*store.APIKeyData
}

func (s *stubMCPAPIKeyStore) Create(_ context.Context, k *store.APIKeyData) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byID[k.ID] = k
	return nil
}

func (s *stubMCPAPIKeyStore) Get(_ context.Context, _ uuid.UUID) (*store.APIKeyData, error) {
	return nil, nil
}

func (s *stubMCPAPIKeyStore) GetByHash(_ context.Context, _ string) (*store.APIKeyData, error) {
	return nil, nil
}

func (s *stubMCPAPIKeyStore) List(_ context.Context, _ string) ([]store.APIKeyData, error) {
	return nil, nil
}

func (s *stubMCPAPIKeyStore) Revoke(_ context.Context, _ uuid.UUID, _ string) error {
	return nil
}

func (s *stubMCPAPIKeyStore) TouchLastUsed(_ context.Context, _ uuid.UUID) error {
	return nil
}

func TestMCPCreateAPIKey_ExpiresInValidation(t *testing.T) {
	tests := []struct {
		name          string
		args          map[string]any
		wantErr       bool
		wantExpiresAt bool
	}{
		{
			name: "zero expires_in creates never-expiring key",
			args: map[string]any{
				"name":       "zero-exp",
				"scopes":     []any{"operator.read"},
				"expires_in": float64(0),
			},
			wantErr:       false,
			wantExpiresAt: false,
		},
		{
			name: "negative expires_in rejected",
			args: map[string]any{
				"name":       "neg-exp",
				"scopes":     []any{"operator.read"},
				"expires_in": float64(-60),
			},
			wantErr: true,
		},
		{
			name: "NaN expires_in rejected",
			args: map[string]any{
				"name":       "nan-exp",
				"scopes":     []any{"operator.read"},
				"expires_in": math.NaN(),
			},
			wantErr: true,
		},
		{
			name: "Inf expires_in rejected",
			args: map[string]any{
				"name":       "inf-exp",
				"scopes":     []any{"operator.read"},
				"expires_in": math.Inf(1),
			},
			wantErr: true,
		},
		{
			name: "omitted expires_in creates never-expiring key",
			args: map[string]any{
				"name":   "never-exp",
				"scopes": []any{"operator.read"},
			},
			wantErr:       false,
			wantExpiresAt: false,
		},
		{
			name: "positive expires_in creates expiring key",
			args: map[string]any{
				"name":       "pos-exp",
				"scopes":     []any{"operator.read"},
				"expires_in": float64(3600),
			},
			wantErr:       false,
			wantExpiresAt: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubMCPAPIKeyStore{byID: make(map[uuid.UUID]*store.APIKeyData)}
			handler := handleAPIKeysCreate(stub)

			req := mcpgo.CallToolRequest{}
			req.Params.Name = "goclaw_api_keys_create"
			req.Params.Arguments = tc.args

			res, err := handler(context.Background(), req)
			if err != nil {
				t.Fatalf("unexpected handler error: %v", err)
			}
			if res.IsError != tc.wantErr {
				t.Fatalf("expected IsError=%v, got %v (content: %+v)", tc.wantErr, res.IsError, res.Content)
			}

			stub.mu.Lock()
			createdCount := len(stub.byID)
			var expiresAtSet bool
			for _, k := range stub.byID {
				expiresAtSet = k.ExpiresAt != nil
			}
			stub.mu.Unlock()

			if tc.wantErr {
				if createdCount != 0 {
					t.Fatalf("expected 0 keys created for invalid expires_in, got %d", createdCount)
				}
			} else {
				if createdCount != 1 {
					t.Fatalf("expected 1 key created, got %d", createdCount)
				}
				if expiresAtSet != tc.wantExpiresAt {
					t.Fatalf("expected expires_at set=%v, got %v", tc.wantExpiresAt, expiresAtSet)
				}
			}
		})
	}
}
