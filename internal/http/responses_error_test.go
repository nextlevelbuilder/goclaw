package http

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/nextlevelbuilder/goclaw/internal/agent"
	"github.com/nextlevelbuilder/goclaw/internal/crypto"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

func TestResponsesErrorBodyIsValidJSON(t *testing.T) {
	setupTestToken(t, "") // dev mode: no auth required

	runErr := errors.New("status 400: {\"error\":\"bad \\ request\"}\nretry later")
	router := agent.NewRouter()
	router.SetResolver(func(_ context.Context, id string) (agent.Agent, error) {
		if id != "default" {
			return nil, errors.New("not found")
		}
		return failingChatAgent{err: runErr}, nil
	})
	h := NewResponsesHandler(router, nil)

	tests := []struct {
		name   string
		model  string
		status int
		want   string
	}{
		{"run error", "agent:default", http.StatusInternalServerError, runErr.Error()},
		{"unknown agent", `agent:no"such`, http.StatusNotFound, `no"such`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, err := json.Marshal(map[string]any{
				"model":    tt.model,
				"messages": []map[string]string{{"role": "user", "content": "hi"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(string(body)))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)

			if w.Code != tt.status {
				t.Fatalf("status = %d, want %d (body %q)", w.Code, tt.status, w.Body.String())
			}
			var got struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatalf("body is not valid JSON: %v (body %q)", err, w.Body.String())
			}
			if !strings.Contains(got.Error, tt.want) {
				t.Errorf("error = %q, want it to contain %q", got.Error, tt.want)
			}
			if ct := w.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", ct)
			}
		})
	}
}

func TestResponsesRequestRejectionsAreJSON(t *testing.T) {
	const gatewayToken, viewerKey = "gateway-token", "viewer-key"
	setupTestToken(t, gatewayToken)
	setupTestCache(t, map[string]*store.APIKeyData{
		crypto.HashAPIKey(viewerKey): {ID: uuid.New(), Scopes: []string{"operator.read"}},
	})
	h := NewResponsesHandler(agent.NewRouter(), nil)

	tests := []struct {
		name   string
		token  string
		body   string
		status int
		want   string
	}{
		{"unauthorized", "", `{}`, http.StatusUnauthorized, "unauthorized"},
		{"insufficient role", viewerKey, `{}`, http.StatusForbidden, "permission denied: insufficient role"},
		{"no messages", gatewayToken, `{}`, http.StatusBadRequest, "messages is required"},
		{"no user message", gatewayToken, `{"messages":[{"role":"system","content":"hi"}]}`, http.StatusBadRequest, "no user message found"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", strings.NewReader(tt.body))
			if tt.token != "" {
				req.Header.Set("Authorization", "Bearer "+tt.token)
			}
			w := httptest.NewRecorder()
			// The no-user-message check runs after the agent lookup.
			h.agents.SetResolver(func(context.Context, string) (agent.Agent, error) {
				return failingChatAgent{}, nil
			})
			h.ServeHTTP(w, req)

			if w.Code != tt.status {
				t.Fatalf("status = %d, want %d (body %q)", w.Code, tt.status, w.Body.String())
			}
			var got struct {
				Error string `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatalf("body is not valid JSON: %v (body %q)", err, w.Body.String())
			}
			if got.Error != tt.want {
				t.Errorf("error = %q, want %q", got.Error, tt.want)
			}
			if ct := w.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", ct)
			}
		})
	}
}
