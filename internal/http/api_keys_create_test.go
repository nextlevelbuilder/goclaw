package http

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/nextlevelbuilder/goclaw/internal/store"
)

type stubHTTPAPIKeyStore struct {
	mu   sync.Mutex
	byID map[uuid.UUID]*store.APIKeyData
}

func (s *stubHTTPAPIKeyStore) Create(_ context.Context, k *store.APIKeyData) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.byID[k.ID] = k
	return nil
}

func (s *stubHTTPAPIKeyStore) Get(_ context.Context, _ uuid.UUID) (*store.APIKeyData, error) {
	return nil, nil
}

func (s *stubHTTPAPIKeyStore) GetByHash(_ context.Context, _ string) (*store.APIKeyData, error) {
	return nil, nil
}

func (s *stubHTTPAPIKeyStore) List(_ context.Context, _ string) ([]store.APIKeyData, error) {
	return nil, nil
}

func (s *stubHTTPAPIKeyStore) Revoke(_ context.Context, _ uuid.UUID, _ string) error {
	return nil
}

func (s *stubHTTPAPIKeyStore) TouchLastUsed(_ context.Context, _ uuid.UUID) error {
	return nil
}

func TestHTTPCreateAPIKey_ExpiresInValidation(t *testing.T) {
	tests := []struct {
		name          string
		body          map[string]any
		wantStatus    int
		wantCreated   bool
		wantExpiresAt bool
	}{
		{
			name: "zero expires_in creates never-expiring key",
			body: map[string]any{
				"name":       "zero-exp",
				"scopes":     []string{"operator.read"},
				"expires_in": 0,
			},
			wantStatus:    http.StatusCreated,
			wantCreated:   true,
			wantExpiresAt: false,
		},
		{
			name: "negative expires_in rejected",
			body: map[string]any{
				"name":       "neg-exp",
				"scopes":     []string{"operator.read"},
				"expires_in": -60,
			},
			wantStatus:  http.StatusBadRequest,
			wantCreated: false,
		},
		{
			name: "omitted expires_in creates never-expiring key",
			body: map[string]any{
				"name":   "never-exp",
				"scopes": []string{"operator.read"},
			},
			wantStatus:    http.StatusCreated,
			wantCreated:   true,
			wantExpiresAt: false,
		},
		{
			name: "positive expires_in creates expiring key",
			body: map[string]any{
				"name":       "pos-exp",
				"scopes":     []string{"operator.read"},
				"expires_in": 3600,
			},
			wantStatus:    http.StatusCreated,
			wantCreated:   true,
			wantExpiresAt: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			stub := &stubHTTPAPIKeyStore{byID: make(map[uuid.UUID]*store.APIKeyData)}
			h := NewAPIKeysHandler(stub, nil)

			raw, err := json.Marshal(tc.body)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/api-keys", bytes.NewReader(raw))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()

			h.handleCreate(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("expected status %d, got %d (body: %s)", tc.wantStatus, rec.Code, rec.Body.String())
			}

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
