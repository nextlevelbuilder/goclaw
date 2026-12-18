//go:build sqlite || sqliteonly

package sqlitestore

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/nextlevelbuilder/goclaw/internal/store"
)

func TestSQLiteVaultStoreListTreeEntriesEscapesLikeWildcards(t *testing.T) {
	db, err := OpenDB(":memory:")
	if err != nil {
		t.Fatalf("OpenDB: %v", err)
	}
	if err := EnsureSchema(db); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	vs := NewSQLiteVaultStore(db)
	ctx := context.Background()
	tenantID := uuid.New().String()
	if _, err := db.Exec(`INSERT INTO tenants (id, name, slug, status, settings, created_at, updated_at)
		VALUES (?, 'test-tenant', 'test-tenant', 'active', '{}', datetime('now'), datetime('now'))`, tenantID); err != nil {
		t.Fatalf("insert tenant: %v", err)
	}

	paths := []string{
		`100%_foo\bar/note.md`,
		`100%_foo\bar/sub/deep.md`,
		`100X_foo\bar/other.md`,
		`100%Xfoo\bar/other2.md`,
		`100%Xfoo\bar/leak/deep2.md`,
	}
	for _, p := range paths {
		doc := &store.VaultDocument{
			TenantID: tenantID,
			Scope:    "shared",
			Path:     p,
			Title:    p,
			DocType:  "note",
		}
		if err := vs.UpsertDocument(ctx, doc); err != nil {
			t.Fatalf("UpsertDocument(%q): %v", p, err)
		}
	}

	entries, err := vs.ListTreeEntries(ctx, tenantID, store.VaultTreeOptions{
		Path: `100%_foo\bar`,
	})
	if err != nil {
		t.Fatalf("ListTreeEntries: %v", err)
	}

	if len(entries) != 2 {
		t.Fatalf("got %d entries (%+v), want 2 (sub folder + note.md)", len(entries), entries)
	}

	var gotFolder, gotFile bool
	for _, e := range entries {
		switch {
		case e.IsDir && e.Name == "sub" && e.Path == `100%_foo\bar/sub`:
			gotFolder = true
		case !e.IsDir && e.Name == "note.md" && e.Path == `100%_foo\bar/note.md`:
			gotFile = true
		default:
			t.Errorf("unexpected tree entry: %+v", e)
		}
	}
	if !gotFolder {
		t.Errorf("missing expected folder entry 'sub'")
	}
	if !gotFile {
		t.Errorf("missing expected file entry 'note.md'")
	}
}
