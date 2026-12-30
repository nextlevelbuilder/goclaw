package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	mcpgo "github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"
)

type rotatingToken struct{ current atomic.Value }

func (r *rotatingToken) GetValidToken(context.Context, uuid.UUID, uuid.UUID, string) (string, error) {
	return r.current.Load().(string), nil
}

// An open connection must keep working after the access token it was created
// with has expired and been replaced.
func TestOAuthConnectionSendsRefreshedToken(t *testing.T) {
	tokens := &rotatingToken{}
	tokens.current.Store("first")

	srv := mcpserver.NewMCPServer("test", "1.0.0")
	srv.AddTool(mcpgo.NewTool("ping_tool"), func(context.Context, mcpgo.CallToolRequest) (*mcpgo.CallToolResult, error) {
		return mcpgo.NewToolResultText("ok"), nil
	})
	handler := mcpserver.NewStreamableHTTPServer(srv)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+tokens.current.Load().(string) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer ts.Close()

	ctx := WithOAuthToken(context.Background(), tokens, uuid.New(), uuid.New(), "alice")
	ss, _, err := connectAndDiscover(ctx, "test", "streamable-http", "", nil, nil, ts.URL,
		map[string]string{"Authorization": "Bearer first"}, 5)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.client.Close()

	tokens.current.Store("second")

	req := mcpgo.CallToolRequest{}
	req.Params.Name = "ping_tool"
	if _, err := ss.client.CallTool(context.Background(), req); err != nil {
		t.Fatalf("call after token rotation: %v", err)
	}

	// A full reconnect must keep using the current token too.
	tokens.current.Store("third")
	if !fullReconnect(context.Background(), ss) {
		t.Fatal("reconnect after token rotation failed")
	}
}
