//go:build sqlite || sqliteonly

package sqlitestore

import (
	"context"
	"strings"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/store"
)

func TestSQLiteLikeSearch_LongUTF8QueryDoesNotSplitRune(t *testing.T) {
	// 200 3-byte UTF-8 runes = 600 bytes (> 500 bytes, <= 500 runes).
	// Slicing at byte 500 splits rune #167 mid-sequence and breaks LIKE matching.
	query200 := strings.Repeat("あ", 200)
	// 510 3-byte UTF-8 runes = 1530 bytes (> 500 runes); should truncate cleanly to 500 runes.
	query510 := strings.Repeat("あ", 510)

	t.Run("episodic_search", func(t *testing.T) {
		db := newHookTestDB(t)
		tenantID, agentID := seedHookTenantAgent(t, db)
		ctx := store.WithTenantID(context.Background(), tenantID)
		s := NewSQLiteEpisodicStore(db)

		ep := &store.EpisodicSummary{
			TenantID:   tenantID,
			AgentID:    agentID,
			UserID:     "u1",
			SessionKey: "sess-utf8",
			Summary:    query510,
			KeyTopics:  []string{"utf8"},
			SourceType: "session",
			SourceID:   "utf8-1",
		}
		if err := s.Create(ctx, ep); err != nil {
			t.Fatalf("Create: %v", err)
		}

		for _, q := range []string{query200, query510} {
			got, err := s.Search(ctx, q, agentID.String(), "u1", store.EpisodicSearchOptions{MaxResults: 10})
			if err != nil {
				t.Fatalf("Search(len=%d): %v", len(q), err)
			}
			if len(got) != 1 {
				t.Fatalf("Search(len=%d) returned %d results, want 1", len(q), len(got))
			}
		}
	})

	t.Run("agent_links", func(t *testing.T) {
		linkStore, db, ctx, agentA, agentB, _ := newSQLiteLinkFixture(t)
		if _, err := db.Exec(`UPDATE agents SET display_name = ? WHERE id = ?`, query510, agentB.String()); err != nil {
			t.Fatalf("update display_name: %v", err)
		}
		if err := linkStore.CreateLink(ctx, sqliteLink(agentA, agentB, store.LinkDirectionOutbound)); err != nil {
			t.Fatalf("CreateLink: %v", err)
		}

		for _, q := range []string{query200, query510} {
			got, err := linkStore.SearchDelegateTargets(ctx, agentA, q, 5)
			if err != nil {
				t.Fatalf("SearchDelegateTargets(len=%d): %v", len(q), err)
			}
			if len(got) != 1 {
				t.Fatalf("SearchDelegateTargets(len=%d) returned %d results, want 1", len(q), len(got))
			}
		}
	})

	t.Run("vault_documents", func(t *testing.T) {
		db := newHookTestDB(t)
		tenantID, _ := seedHookTenantAgent(t, db)
		ctx := context.Background()
		vs := NewSQLiteVaultStore(db)

		doc := &store.VaultDocument{
			TenantID: tenantID.String(),
			Scope:    "shared",
			Path:     "notes/utf8.md",
			Title:    query510,
			DocType:  "note",
		}
		if err := vs.UpsertDocument(ctx, doc); err != nil {
			t.Fatalf("UpsertDocument: %v", err)
		}

		for _, q := range []string{query200, query510} {
			got, err := vs.Search(ctx, store.VaultSearchOptions{
				TenantID:   tenantID.String(),
				Query:      q,
				MaxResults: 10,
			})
			if err != nil {
				t.Fatalf("Search(len=%d): %v", len(q), err)
			}
			if len(got) != 1 {
				t.Fatalf("Search(len=%d) returned %d results, want 1", len(q), len(got))
			}
		}
	})

	t.Run("kg_entities", func(t *testing.T) {
		db := newHookTestDB(t)
		tenantID, agentID := seedHookTenantAgent(t, db)
		ctx := store.WithSharedKG(sqliteTenantCtx(tenantID))
		kg := NewSQLiteKnowledgeGraphStore(db)

		entity := &store.Entity{
			AgentID:     agentID.String(),
			UserID:      "u1",
			ExternalID:  "utf8-entity",
			Name:        query510,
			EntityType:  "concept",
			Description: "multibyte test",
			Confidence:  0.9,
		}
		if err := kg.UpsertEntity(ctx, entity); err != nil {
			t.Fatalf("UpsertEntity: %v", err)
		}

		for _, q := range []string{query200, query510} {
			got, err := kg.SearchEntities(ctx, agentID.String(), "u1", q, 10)
			if err != nil {
				t.Fatalf("SearchEntities(len=%d): %v", len(q), err)
			}
			if len(got) != 1 {
				t.Fatalf("SearchEntities(len=%d) returned %d results, want 1", len(q), len(got))
			}
		}
	})
}
