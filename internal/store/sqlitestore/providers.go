//go:build sqlite || sqliteonly

package sqlitestore

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/nextlevelbuilder/goclaw/internal/crypto"
	"github.com/nextlevelbuilder/goclaw/internal/store"
)

const providerSelectCols = `id, name, display_name, provider_type, api_base, api_key, enabled, settings, created_at, updated_at, tenant_id`

// SQLiteProviderStore implements store.ProviderStore backed by SQLite.
type SQLiteProviderStore struct {
	db     *sql.DB
	encKey string // AES-256 encryption key for API keys (empty = plain text)
}

func NewSQLiteProviderStore(db *sql.DB, encryptionKey string) *SQLiteProviderStore {
	if encryptionKey != "" {
		slog.Info("provider store: API key encryption enabled")
	} else {
		slog.Warn("provider store: API key encryption disabled (plain text storage)")
	}
	return &SQLiteProviderStore{db: db, encKey: encryptionKey}
}

func (s *SQLiteProviderStore) CreateProvider(ctx context.Context, p *store.LLMProviderData) error {
	if p.ID == uuid.Nil {
		p.ID = store.GenNewID()
	}

	apiKey := p.APIKey
	if s.encKey != "" && apiKey != "" {
		encrypted, err := crypto.Encrypt(apiKey, s.encKey)
		if err != nil {
			return fmt.Errorf("encrypt api key: %w", err)
		}
		apiKey = encrypted
	}

	settings := p.Settings
	if len(settings) == 0 {
		settings = []byte("{}")
	}

	now := time.Now()
	p.CreatedAt = now
	p.UpdatedAt = now
	tid := tenantIDForInsert(ctx)
	p.TenantID = tid
	// UPSERT: if provider with same (tenant_id, name) exists, update it and return its ID.
	// This handles orphaned providers left after agent deletion (#295).
	var actualID string
	err := s.db.QueryRowContext(ctx,
		`INSERT INTO llm_providers (id, name, display_name, provider_type, api_base, api_key, enabled, settings, created_at, updated_at, tenant_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT(tenant_id, name) DO UPDATE SET
			display_name = excluded.display_name, provider_type = excluded.provider_type,
			api_base = excluded.api_base, api_key = excluded.api_key,
			enabled = excluded.enabled, settings = excluded.settings, updated_at = excluded.updated_at
		 RETURNING id`,
		p.ID, p.Name, p.DisplayName, p.ProviderType, p.APIBase, apiKey, p.Enabled, settings, now, now, tid,
	).Scan(&actualID)
	if err == nil {
		if parsed, parseErr := uuid.Parse(actualID); parseErr == nil {
			p.ID = parsed // sync in-memory ID with actual DB row
		}
	}
	return err
}

func (s *SQLiteProviderStore) GetProvider(ctx context.Context, id uuid.UUID) (*store.LLMProviderData, error) {
	tClause, tArgs, err := scopeClause(ctx)
	if err != nil {
		return nil, err
	}
	var row providerRow
	args := append([]any{id}, tArgs...)
	err = pkgSqlxDB.GetContext(ctx, &row,
		`SELECT `+providerSelectCols+` FROM llm_providers WHERE id = ?`+tClause,
		args...,
	)
	if err != nil {
		return nil, fmt.Errorf("provider not found: %s", id)
	}
	p := row.toLLMProviderData()
	p.APIKey = s.decryptKey(p.APIKey, p.Name)
	return &p, nil
}

func (s *SQLiteProviderStore) GetProviderByName(ctx context.Context, name string) (*store.LLMProviderData, error) {
	tClause, tArgs, err := scopeClause(ctx)
	if err != nil {
		return nil, err
	}
	var row providerRow
	args := append([]any{name}, tArgs...)
	err = pkgSqlxDB.GetContext(ctx, &row,
		`SELECT `+providerSelectCols+` FROM llm_providers WHERE name = ?`+tClause,
		args...,
	)
	if err != nil {
		return nil, fmt.Errorf("provider not found: %s", name)
	}
	p := row.toLLMProviderData()
	p.APIKey = s.decryptKey(p.APIKey, p.Name)
	return &p, nil
}

func (s *SQLiteProviderStore) ListProviders(ctx context.Context) ([]store.LLMProviderData, error) {
	tClause, tArgs, err := scopeClause(ctx)
	if err != nil {
		return nil, err
	}
	var rows []providerRow
	err = pkgSqlxDB.SelectContext(ctx, &rows,
		`SELECT `+providerSelectCols+` FROM llm_providers WHERE true`+tClause+` ORDER BY name`,
		tArgs...,
	)
	if err != nil {
		return nil, err
	}
	return s.convertAndDecryptProviders(rows), nil
}

// ListAllProviders returns all providers across all tenants. Server-internal only.
func (s *SQLiteProviderStore) ListAllProviders(ctx context.Context) ([]store.LLMProviderData, error) {
	var rows []providerRow
	err := pkgSqlxDB.SelectContext(ctx, &rows,
		`SELECT `+providerSelectCols+` FROM llm_providers ORDER BY name`,
	)
	if err != nil {
		return nil, err
	}
	return s.convertAndDecryptProviders(rows), nil
}

func (s *SQLiteProviderStore) UpdateProvider(ctx context.Context, id uuid.UUID, updates map[string]any) error {
	if apiKey, ok := updates["api_key"]; ok && s.encKey != "" {
		if keyStr, ok := apiKey.(string); ok && keyStr != "" {
			encrypted, err := crypto.Encrypt(keyStr, s.encKey)
			if err != nil {
				return fmt.Errorf("encrypt api key: %w", err)
			}
			updates["api_key"] = encrypted
		}
	}
	if store.IsCrossTenant(ctx) {
		return execMapUpdate(ctx, s.db, "llm_providers", id, updates)
	}
	tid := store.TenantIDFromContext(ctx)
	if tid == uuid.Nil {
		return fmt.Errorf("tenant_id required")
	}
	return execMapUpdateWhereTenant(ctx, s.db, "llm_providers", updates, id, tid)
}

func (s *SQLiteProviderStore) DeleteProvider(ctx context.Context, id uuid.UUID) error {
	tClause, tArgs, err := scopeClause(ctx)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	// Safe no-op after Commit.
	defer tx.Rollback()

	// Defensive: disable heartbeats so the next scheduler tick after delete
	// cannot fire stale config. FK ON DELETE SET NULL clears provider_id auto.
	// Tenant-scope the UPDATE through agents to prevent cross-tenant side effects.
	// IsCrossTenant (master scope) bypasses scoping for legitimate cross-tenant admin.
	var updateQuery string
	var updateArgs []any
	if store.IsCrossTenant(ctx) {
		updateQuery = "UPDATE agent_heartbeats SET enabled = 0 WHERE provider_id = ?"
		updateArgs = []any{id}
	} else {
		tid := store.TenantIDFromContext(ctx)
		updateQuery = `UPDATE agent_heartbeats SET enabled = 0
		               WHERE provider_id = ?
		                 AND agent_id IN (SELECT id FROM agents WHERE tenant_id = ?)`
		updateArgs = []any{id, tid}
	}
	res, err := tx.ExecContext(ctx, updateQuery, updateArgs...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		slog.Warn("heartbeat.provider_cleared",
			"provider_id", id, "heartbeats_disabled", n)
	}

	args := append([]any{id}, tArgs...)
	if _, err := tx.ExecContext(ctx,
		"DELETE FROM llm_providers WHERE id = ?"+tClause,
		args...,
	); err != nil {
		return err
	}
	return tx.Commit()
}

// decryptKey returns the plain API key. If the stored key cannot be decrypted
// (missing or wrong encryption key), it logs a warning and returns an empty key
// so the ciphertext is never sent to the provider as a credential.
func (s *SQLiteProviderStore) decryptKey(apiKey, providerName string) string {
	if apiKey == "" {
		return apiKey
	}
	decrypted, err := crypto.Decrypt(apiKey, s.encKey)
	if err != nil {
		slog.Warn("failed to decrypt provider API key; check the encryption key", "provider", providerName, "error", err)
		return ""
	}
	return decrypted
}

func (s *SQLiteProviderStore) convertAndDecryptProviders(rows []providerRow) []store.LLMProviderData {
	result := make([]store.LLMProviderData, 0, len(rows))
	for _, r := range rows {
		p := r.toLLMProviderData()
		p.APIKey = s.decryptKey(p.APIKey, p.Name)
		result = append(result, p)
	}
	return result
}

