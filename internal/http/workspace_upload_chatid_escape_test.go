package http

import (
	"bytes"
	"context"
	"mime/multipart"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

type uploadTeamStore struct {
	store.TeamStore
	team *store.TeamData
}

func (f uploadTeamStore) HasTeamAccess(context.Context, uuid.UUID, string) (bool, error) {
	return true, nil
}

func (f uploadTeamStore) GetTeam(context.Context, uuid.UUID) (*store.TeamData, error) {
	return f.team, nil
}

func TestWorkspaceUploadChatIDCannotEscapeTeamDirectory(t *testing.T) {
	dataDir := t.TempDir()
	teamID := uuid.New()
	teamDir := filepath.Join(dataDir, "teams", teamID.String())
	want := filepath.Join(filepath.Dir(dataDir), "escape", "payload.txt")

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	part, err := mw.CreateFormFile("file", "payload.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte("uploaded")); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}

	h := NewWorkspaceUploadHandler(uploadTeamStore{team: &store.TeamData{BaseModel: store.BaseModel{ID: teamID}}}, dataDir, nil)
	req := httptest.NewRequest("POST", "/v1/teams/"+teamID.String()+"/workspace/upload?chat_id=../../../escape", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.SetPathValue("teamId", teamID.String())
	ctx := store.WithUserID(store.WithTenantID(req.Context(), store.MasterTenantID), "member")
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	h.handleUpload(rr, req)
	if rr.Code != 400 {
		t.Fatalf("expected traversal to be rejected, got status %d: %s", rr.Code, rr.Body.String())
	}
	if _, err := os.Stat(want); !os.IsNotExist(err) {
		t.Fatalf("chat_id traversal wrote outside team directory: file=%q team=%q", want, teamDir)
	}
}

func TestWorkspaceMoveChatIDCannotEscapeTeamDirectory(t *testing.T) {
	dataDir := t.TempDir()
	teamID := uuid.New()
	escapedDir := filepath.Join(filepath.Dir(dataDir), "escape")
	if err := os.MkdirAll(escapedDir, 0750); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(escapedDir, "source.txt")
	if err := os.WriteFile(source, []byte("source"), 0600); err != nil {
		t.Fatal(err)
	}

	h := NewWorkspaceUploadHandler(uploadTeamStore{team: &store.TeamData{BaseModel: store.BaseModel{ID: teamID}}}, dataDir, nil)
	req := httptest.NewRequest("PUT", "/v1/teams/"+teamID.String()+"/workspace/move?chat_id=../../../escape&from=source.txt&to=dest.txt", nil)
	req.SetPathValue("teamId", teamID.String())
	ctx := store.WithUserID(store.WithTenantID(req.Context(), store.MasterTenantID), "member")
	req = req.WithContext(ctx)
	rr := httptest.NewRecorder()
	h.handleMove(rr, req)
	if rr.Code != 400 {
		t.Fatalf("move accepted chat_id traversal with status=%d body=%s", rr.Code, rr.Body.String())
	}
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("source file changed after rejected move: %v", err)
	}
	if _, err := os.Stat(filepath.Join(escapedDir, "dest.txt")); !os.IsNotExist(err) {
		t.Fatalf("move created escaped destination: %v", err)
	}
}
