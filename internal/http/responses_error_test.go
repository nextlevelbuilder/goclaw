package http

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/agent"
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
