package mcp

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	mcpgo "github.com/mark3labs/mcp-go/mcp"
	mcpserver "github.com/mark3labs/mcp-go/server"
	"github.com/stretchr/testify/require"

	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

func callStorageTool(t *testing.T, ctx context.Context, srv *mcpserver.MCPServer, name string, args map[string]any) *mcpgo.CallToolResult {
	t.Helper()
	tool := srv.GetTool(name)
	require.NotNil(t, tool, "tool %q not registered", name)
	req := mcpgo.CallToolRequest{}
	req.Params.Name = name
	req.Params.Arguments = args
	result, err := tool.Handler(ctx, req)
	require.NoError(t, err)
	return result
}

func TestStorageTrailingSlashBaseDir(t *testing.T) {
	baseDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(baseDir, "hello.txt"), []byte("hi"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(baseDir, "move.txt"), []byte("move me"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(baseDir, "delete.txt"), []byte("delete me"), 0644))

	cfg := &config.Config{
		DataDir: baseDir + string(filepath.Separator),
	}
	srv := newTestMCPServer()
	registerStorageCRUDTools(srv, cfg)
	masterCtx := store.WithTenantID(context.Background(), store.MasterTenantID)

	t.Run("list", func(t *testing.T) {
		result := callStorageTool(t, masterCtx, srv, "goclaw_storage_list", map[string]any{"path": "."})
		require.False(t, toolIsError(result), "goclaw_storage_list(path=.) returned error: %s", toolResultText(result))
	})

	t.Run("size", func(t *testing.T) {
		result := callStorageTool(t, masterCtx, srv, "goclaw_storage_size", map[string]any{"path": "."})
		require.False(t, toolIsError(result), "goclaw_storage_size(path=.) returned error: %s", toolResultText(result))
	})

	t.Run("move", func(t *testing.T) {
		result := callStorageTool(t, masterCtx, srv, "goclaw_storage_move", map[string]any{"from": "move.txt", "to": "moved.txt"})
		require.False(t, toolIsError(result), "goclaw_storage_move returned error: %s", toolResultText(result))
	})

	t.Run("delete", func(t *testing.T) {
		result := callStorageTool(t, masterCtx, srv, "goclaw_storage_delete", map[string]any{"path": "delete.txt"})
		require.False(t, toolIsError(result), "goclaw_storage_delete returned error: %s", toolResultText(result))
	})
}
