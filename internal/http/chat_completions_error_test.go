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
	"github.com/nextlevelbuilder/goclaw/internal/providers"
)

type failingChatAgent struct{ err error }

func (a failingChatAgent) ID() string                   { return "default" }
func (a failingChatAgent) UUID() uuid.UUID              { return uuid.Nil }
func (a failingChatAgent) OtherConfig() json.RawMessage { return nil }
func (a failingChatAgent) Run(context.Context, agent.RunRequest) (*agent.RunResult, error) {
	return nil, a.err
}
func (a failingChatAgent) IsRunning() bool              { return false }
func (a failingChatAgent) Model() string                { return "test" }
func (a failingChatAgent) ProviderName() string         { return "test" }
func (a failingChatAgent) Provider() providers.Provider { return nil }

func TestChatCompletionsErrorBodyIsValidJSON(t *testing.T) {
	setupTestToken(t, "") // dev mode: no auth required

	runErr := errors.New("status 400: {\"error\":\"bad \\ request\"}\nretry later")
	router := agent.NewRouter()
	router.SetResolver(func(_ context.Context, id string) (agent.Agent, error) {
		if id != "default" {
			return nil, errors.New("not found")
		}
		return failingChatAgent{err: runErr}, nil
	})
	h := NewChatCompletionsHandler(router, nil, false)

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
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(string(body)))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)

			if w.Code != tt.status {
				t.Fatalf("status = %d, want %d (body %q)", w.Code, tt.status, w.Body.String())
			}
			var got struct {
				Error struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatalf("body is not valid JSON: %v (body %q)", err, w.Body.String())
			}
			if !strings.Contains(got.Error.Message, tt.want) {
				t.Errorf("message = %q, want it to contain %q", got.Error.Message, tt.want)
			}
			if ct := w.Header().Get("Content-Type"); ct != "application/json" {
				t.Errorf("Content-Type = %q, want application/json", ct)
			}
		})
	}
}
