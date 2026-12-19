package methods

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/nextlevelbuilder/goclaw/internal/gateway"
	"github.com/nextlevelbuilder/goclaw/internal/permissions"
	"github.com/nextlevelbuilder/goclaw/internal/store"
	"github.com/nextlevelbuilder/goclaw/pkg/protocol"
)

type isolatedTeamStore struct{ store.TeamStore }

func (isolatedTeamStore) GetTeam(context.Context, uuid.UUID) (*store.TeamData, error) {
	return nil, errors.New("not found")
}

func TestHandleWorkspaceRead_TruncatesOnRuneBoundary(t *testing.T) {
	ctx := store.WithTenantID(context.Background(), store.MasterTenantID)
	dataDir := t.TempDir()
	teamID := uuid.New()
	dir := teamWorkspaceDir(ctx, dataDir, teamID, "chat1")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	// 3-byte runes: the 500000-byte cap falls inside one of them.
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), []byte(strings.Repeat("ế", 170000)), 0o644); err != nil {
		t.Fatal(err)
	}

	client, frames := gateway.NewCapturingTestClient(permissions.RoleAdmin, store.MasterTenantID, "user-1", 1)
	params, _ := json.Marshal(map[string]string{"team_id": teamID.String(), "chat_id": "chat1", "file_name": "big.txt"})
	m := &TeamsMethods{teamStore: isolatedTeamStore{}, dataDir: dataDir}
	m.handleWorkspaceRead(ctx, client, &protocol.RequestFrame{ID: "1", Params: params})

	var resp struct {
		Payload struct {
			Content string `json:"content"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(<-frames, &resp); err != nil {
		t.Fatal(err)
	}
	want := strings.Repeat("ế", 500000/3) + "\n\n[...truncated]"
	if got := resp.Payload.Content; got != want {
		t.Fatalf("content split a rune: len=%d want=%d tail=%q", len(got), len(want), got[max(0, len(got)-30):])
	}
}
