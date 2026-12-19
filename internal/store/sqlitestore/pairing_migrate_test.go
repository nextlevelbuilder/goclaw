//go:build sqlite || sqliteonly

package sqlitestore

import (
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/store"
)

func TestSQLitePairing_MigrateGroupChatID_CustomChannelName(t *testing.T) {
	s, ctx := newTestSQLitePairingStore(t)

	// Insert a session for a custom-named Telegram channel instance containing
	// a LIKE wildcard character ('_') and a sibling channel whose name would
	// match if '_' were not escaped.
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO sessions (id, session_key, user_id, tenant_id) VALUES (?, ?, ?, ?)`,
		"sess-1", "agent:bot1:tg_work:group:-1001", "group:tg_work:-1001", store.MasterTenantID,
	)
	if err != nil {
		t.Fatalf("insert sess-1: %v", err)
	}
	_, err = s.db.ExecContext(ctx,
		`INSERT INTO sessions (id, session_key, user_id, tenant_id) VALUES (?, ?, ?, ?)`,
		"sess-2", "agent:bot1:tgXwork:group:-1001", "group:tgXwork:-1001", store.MasterTenantID,
	)
	if err != nil {
		t.Fatalf("insert sess-2: %v", err)
	}

	if err := s.MigrateGroupChatID(ctx, "tg_work", "-1001", "-1002001"); err != nil {
		t.Fatalf("MigrateGroupChatID: %v", err)
	}

	var gotKey, gotUser string
	if err := s.db.QueryRowContext(ctx, `SELECT session_key, user_id FROM sessions WHERE id = 'sess-1'`).Scan(&gotKey, &gotUser); err != nil {
		t.Fatalf("query sess-1: %v", err)
	}
	if gotKey != "agent:bot1:tg_work:group:-1002001" {
		t.Errorf("sess-1 session_key = %q, want %q", gotKey, "agent:bot1:tg_work:group:-1002001")
	}
	if gotUser != "group:tg_work:-1002001" {
		t.Errorf("sess-1 user_id = %q, want %q", gotUser, "group:tg_work:-1002001")
	}

	if err := s.db.QueryRowContext(ctx, `SELECT session_key, user_id FROM sessions WHERE id = 'sess-2'`).Scan(&gotKey, &gotUser); err != nil {
		t.Fatalf("query sess-2: %v", err)
	}
	if gotKey != "agent:bot1:tgXwork:group:-1001" {
		t.Errorf("sess-2 session_key = %q, want unchanged %q", gotKey, "agent:bot1:tgXwork:group:-1001")
	}
	if gotUser != "group:tgXwork:-1001" {
		t.Errorf("sess-2 user_id = %q, want unchanged %q", gotUser, "group:tgXwork:-1001")
	}
}
