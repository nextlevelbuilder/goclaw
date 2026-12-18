//go:build sqlite || sqliteonly

package sqlitestore

import (
	"context"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/store"
)

// TestSessionListEscapesLikeWildcards verifies that "_" and "%" in agent IDs and
// channel names are matched literally, not as LIKE wildcards.
func TestSessionListEscapesLikeWildcards(t *testing.T) {
	db := openTestDB(t)
	if err := EnsureSchema(db); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	sessionStore := NewSQLiteSessionStore(db)
	ctx := store.WithTenantID(context.Background(), store.MasterTenantID)

	// The look-alike key is saved last so it is also the most recently updated.
	for _, key := range []string{
		"agent:my_bot:tg_main:direct:1",
		"agent:myxbot:tgxmain:direct:2",
	} {
		sessionStore.GetOrCreate(ctx, key)
		if err := sessionStore.Save(ctx, key); err != nil {
			t.Fatalf("Save: %v", err)
		}
	}

	if got := sessionStore.List(ctx, "my_bot"); len(got) != 1 {
		t.Errorf("List: got %d sessions, want 1", len(got))
	}
	for name, opts := range map[string]store.SessionListOpts{
		"agent":   {AgentID: "my_bot", Limit: 10},
		"channel": {Channel: "tg_main", Limit: 10},
		"percent": {Channel: "%", Limit: 10},
	} {
		want := 1
		if name == "percent" {
			want = 0
		}
		if got := sessionStore.ListPagedRich(ctx, opts).Total; got != want {
			t.Errorf("ListPagedRich %s: Total = %d, want %d", name, got, want)
		}
	}
	if channel, chatID := sessionStore.LastUsedChannel(ctx, "my_bot"); channel != "tg_main" || chatID != "1" {
		t.Errorf("LastUsedChannel = (%q, %q), want (tg_main, 1)", channel, chatID)
	}
}
