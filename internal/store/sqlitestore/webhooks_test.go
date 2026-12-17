//go:build sqlite || sqliteonly

package sqlitestore

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/nextlevelbuilder/goclaw/internal/store"
)

// openTestDB opens an in-memory SQLite DB with the full schema applied.
func openTestWebhookDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := OpenDB(":memory:")
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	if err := EnsureSchema(db); err != nil {
		t.Fatalf("EnsureSchema: %v", err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func testTenantCtx(tenantID uuid.UUID) context.Context {
	return store.WithTenantID(context.Background(), tenantID)
}

// TestWebhookJSONRoundTrip verifies scopes + ip_allowlist survive a write→read cycle
// through the SQLite JSON TEXT encoding.
func TestWebhookJSONRoundTrip(t *testing.T) {
	db := openTestWebhookDB(t)
	ws := NewSQLiteWebhookStore(db)

	tenantID := uuid.New()
	ctx := testTenantCtx(tenantID)

	w := &store.WebhookData{
		ID:              uuid.New(),
		TenantID:        tenantID,
		Name:            "test-webhook",
		Kind:            "llm",
		SecretHash:      "abc123",
		Scopes:          []string{"agent.run", "agent.read"},
		IPAllowlist:     []string{"10.0.0.1", "192.168.1.0/24"},
		RateLimitPerMin: 60,
		CreatedAt:       time.Now().UTC().Truncate(time.Second),
		UpdatedAt:       time.Now().UTC().Truncate(time.Second),
	}

	if err := ws.Create(ctx, w); err != nil {
		t.Fatalf("Create: %v", err)
	}

	got, err := ws.GetByID(ctx, w.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}

	if len(got.Scopes) != 2 || got.Scopes[0] != "agent.run" || got.Scopes[1] != "agent.read" {
		t.Errorf("scopes round-trip failed: got %v", got.Scopes)
	}
	if len(got.IPAllowlist) != 2 || got.IPAllowlist[0] != "10.0.0.1" {
		t.Errorf("ip_allowlist round-trip failed: got %v", got.IPAllowlist)
	}
}

// TestWebhookGetByIDWrongTenant verifies tenant isolation: Get with wrong tenant returns ErrNoRows.
func TestWebhookGetByIDWrongTenant(t *testing.T) {
	db := openTestWebhookDB(t)
	ws := NewSQLiteWebhookStore(db)

	ownerTenant := uuid.New()
	otherTenant := uuid.New()

	w := &store.WebhookData{
		ID:              uuid.New(),
		TenantID:        ownerTenant,
		Name:            "secret-webhook",
		Kind:            "llm",
		SecretHash:      "hash-xyz",
		Scopes:          []string{},
		IPAllowlist:     []string{},
		RateLimitPerMin: 30,
		CreatedAt:       time.Now().UTC(),
		UpdatedAt:       time.Now().UTC(),
	}
	if err := ws.Create(testTenantCtx(ownerTenant), w); err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Fetch with wrong tenant — must return ErrNoRows, not the row.
	_, err := ws.GetByID(testTenantCtx(otherTenant), w.ID)
	if err != sql.ErrNoRows {
		t.Errorf("expected sql.ErrNoRows for cross-tenant get, got: %v", err)
	}
}

// TestWebhookCallClaimNextSkipsRunningAndDone verifies ClaimNext only returns queued rows.
func TestWebhookCallClaimNextSkipsRunningAndDone(t *testing.T) {
	db := openTestWebhookDB(t)
	ws := NewSQLiteWebhookStore(db)
	cs := NewSQLiteWebhookCallStore(db)

	tenantID := uuid.New()
	ctx := testTenantCtx(tenantID)

	// Create a parent webhook first (FK constraint).
	wh := &store.WebhookData{
		ID:              uuid.New(),
		TenantID:        tenantID,
		Name:            "wh",
		Kind:            "llm",
		SecretHash:      "h1",
		Scopes:          []string{},
		IPAllowlist:     []string{},
		RateLimitPerMin: 60,
		CreatedAt:       time.Now().UTC(),
		UpdatedAt:       time.Now().UTC(),
	}
	if err := ws.Create(ctx, wh); err != nil {
		t.Fatalf("Create webhook: %v", err)
	}

	now := time.Now().UTC()

	// Insert one running call and one done call — ClaimNext must skip both.
	for _, status := range []string{"running", "done"} {
		c := &store.WebhookCallData{
			ID:         uuid.New(),
			TenantID:   tenantID,
			WebhookID:  wh.ID,
			DeliveryID: uuid.New(),
			Mode:       "async",
			Status:     status,
			Attempts:   1,
			CreatedAt:  now,
		}
		if err := cs.Create(ctx, c); err != nil {
			// "done" row has no idempotency conflict; bypass status check — insert directly.
			_, dbErr := db.ExecContext(ctx,
				`INSERT INTO webhook_calls (id,tenant_id,webhook_id,delivery_id,mode,status,attempts,created_at)
				 VALUES (?,?,?,?,?,?,?,?)`,
				c.ID, c.TenantID, c.WebhookID, c.DeliveryID, c.Mode, status, c.Attempts, c.CreatedAt,
			)
			if dbErr != nil {
				t.Fatalf("insert %s call: %v", status, dbErr)
			}
		}
	}

	// Queue is empty of queued rows — must return ErrNoRows.
	_, err := cs.ClaimNext(ctx, tenantID, now)
	if err != sql.ErrNoRows {
		t.Errorf("expected ErrNoRows when no queued rows, got: %v", err)
	}

	// A queued sync audit row is not worker-owned and must not be claimed.
	syncQueued := &store.WebhookCallData{
		ID:         uuid.New(),
		TenantID:   tenantID,
		WebhookID:  wh.ID,
		DeliveryID: uuid.New(),
		Mode:       "sync",
		Status:     "queued",
		Attempts:   0,
		CreatedAt:  now,
	}
	if err := cs.Create(ctx, syncQueued); err != nil {
		t.Fatalf("Create queued sync call: %v", err)
	}
	_, err = cs.ClaimNext(ctx, tenantID, now)
	if err != sql.ErrNoRows {
		t.Errorf("expected ErrNoRows for queued sync row, got: %v", err)
	}

	// Insert a queued call due now.
	queued := &store.WebhookCallData{
		ID:         uuid.New(),
		TenantID:   tenantID,
		WebhookID:  wh.ID,
		DeliveryID: uuid.New(),
		Mode:       "async",
		Status:     "queued",
		Attempts:   0,
		CreatedAt:  now,
	}
	if err := cs.Create(ctx, queued); err != nil {
		t.Fatalf("Create queued call: %v", err)
	}

	claimed, err := cs.ClaimNext(ctx, tenantID, now)
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	if claimed.ID != queued.ID {
		t.Errorf("claimed wrong call: got %v want %v", claimed.ID, queued.ID)
	}
	if claimed.Status != "running" {
		t.Errorf("expected status=running, got %q", claimed.Status)
	}
	// Attempts must NOT be incremented by ClaimNext.
	if claimed.Attempts != 0 {
		t.Errorf("ClaimNext must not increment attempts: got %d", claimed.Attempts)
	}
	if claimed.StartedAt == nil {
		t.Error("ClaimNext must set started_at")
	}
}

func TestWebhookCallReclaimStaleOnlyAsync(t *testing.T) {
	db := openTestWebhookDB(t)
	ws := NewSQLiteWebhookStore(db)
	cs := NewSQLiteWebhookCallStore(db)

	tenantID := uuid.New()
	ctx := testTenantCtx(tenantID)
	wh := &store.WebhookData{
		ID: uuid.New(), TenantID: tenantID, Name: "wh-reclaim", Kind: "llm",
		SecretHash: "h-reclaim", Scopes: []string{}, IPAllowlist: []string{},
		RateLimitPerMin: 60, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := ws.Create(ctx, wh); err != nil {
		t.Fatalf("Create webhook: %v", err)
	}

	stale := time.Now().UTC().Add(-time.Hour)
	rows := []struct {
		mode string
		id   uuid.UUID
	}{
		{mode: "sync", id: uuid.New()},
		{mode: "async", id: uuid.New()},
	}
	for _, row := range rows {
		_, err := db.ExecContext(ctx,
			`INSERT INTO webhook_calls (id,tenant_id,webhook_id,delivery_id,mode,status,attempts,created_at,started_at)
			 VALUES (?,?,?,?,?,?,?,?,?)`,
			row.id, tenantID, wh.ID, uuid.New(), row.mode, "running", 0, stale, stale,
		)
		if err != nil {
			t.Fatalf("insert %s row: %v", row.mode, err)
		}
	}

	n, err := cs.ReclaimStale(ctx, time.Now().UTC())
	if err != nil {
		t.Fatalf("ReclaimStale: %v", err)
	}
	if n != 1 {
		t.Fatalf("reclaimed %d rows, want 1", n)
	}

	var syncStatus string
	if err := db.QueryRowContext(ctx, `SELECT status FROM webhook_calls WHERE id = ?`, rows[0].id).Scan(&syncStatus); err != nil {
		t.Fatalf("select sync row: %v", err)
	}
	if syncStatus != "running" {
		t.Fatalf("sync row status = %q, want running", syncStatus)
	}
	var asyncStatus string
	if err := db.QueryRowContext(ctx, `SELECT status FROM webhook_calls WHERE id = ?`, rows[1].id).Scan(&asyncStatus); err != nil {
		t.Fatalf("select async row: %v", err)
	}
	if asyncStatus != "queued" {
		t.Fatalf("async row status = %q, want queued", asyncStatus)
	}
}

// TestWebhookCallIdempotencyConflict verifies duplicate (webhook_id, idempotency_key)
// returns ErrIdempotencyConflict.
func TestWebhookCallIdempotencyConflict(t *testing.T) {
	db := openTestWebhookDB(t)
	ws := NewSQLiteWebhookStore(db)
	cs := NewSQLiteWebhookCallStore(db)

	tenantID := uuid.New()
	ctx := testTenantCtx(tenantID)

	wh := &store.WebhookData{
		ID: uuid.New(), TenantID: tenantID, Name: "wh2", Kind: "llm",
		SecretHash: "h2", Scopes: []string{}, IPAllowlist: []string{},
		RateLimitPerMin: 60, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := ws.Create(ctx, wh); err != nil {
		t.Fatalf("Create webhook: %v", err)
	}

	key := "idem-key-1"
	c1 := &store.WebhookCallData{
		ID: uuid.New(), TenantID: tenantID, WebhookID: wh.ID,
		DeliveryID: uuid.New(), IdempotencyKey: &key,
		Mode: "async", Status: "queued", CreatedAt: time.Now().UTC(),
	}
	if err := cs.Create(ctx, c1); err != nil {
		t.Fatalf("first Create: %v", err)
	}

	c2 := &store.WebhookCallData{
		ID: uuid.New(), TenantID: tenantID, WebhookID: wh.ID,
		DeliveryID: uuid.New(), IdempotencyKey: &key,
		Mode: "async", Status: "queued", CreatedAt: time.Now().UTC(),
	}
	err := cs.Create(ctx, c2)
	if err == nil {
		t.Fatal("expected ErrIdempotencyConflict, got nil")
	}
	if err != store.ErrIdempotencyConflict {
		t.Errorf("expected ErrIdempotencyConflict, got: %v", err)
	}
}

// TestWebhookCallHeartbeat verifies Heartbeat renews last_heartbeat_at when lease matches,
// and returns ErrLeaseExpired when the lease is wrong.
func TestWebhookCallHeartbeat(t *testing.T) {
	db := openTestWebhookDB(t)
	ws := NewSQLiteWebhookStore(db)
	cs := NewSQLiteWebhookCallStore(db)

	tenantID := uuid.New()
	ctx := testTenantCtx(tenantID)
	wh := &store.WebhookData{
		ID: uuid.New(), TenantID: tenantID, Name: "wh-hb", Kind: "llm",
		SecretHash: "h-hb", Scopes: []string{}, IPAllowlist: []string{},
		RateLimitPerMin: 60, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := ws.Create(ctx, wh); err != nil {
		t.Fatalf("Create webhook: %v", err)
	}

	now := time.Now().UTC()
	queued := &store.WebhookCallData{
		ID: uuid.New(), TenantID: tenantID, WebhookID: wh.ID,
		DeliveryID: uuid.New(), Mode: "async", Status: "queued", CreatedAt: now,
	}
	if err := cs.Create(ctx, queued); err != nil {
		t.Fatalf("Create queued: %v", err)
	}

	claimed, err := cs.ClaimNext(ctx, tenantID, now)
	if err != nil {
		t.Fatalf("ClaimNext: %v", err)
	}
	lease := ""
	if claimed.LeaseToken != nil {
		lease = *claimed.LeaseToken
	}
	if lease == "" {
		t.Fatal("ClaimNext must set lease_token")
	}

	// Correct lease → renews, no error.
	if err := cs.Heartbeat(ctx, claimed.ID, lease, time.Now().UTC()); err != nil {
		t.Fatalf("Heartbeat with valid lease: %v", err)
	}

	// Wrong lease → ErrLeaseExpired.
	err = cs.Heartbeat(ctx, claimed.ID, "wrong-lease", time.Now().UTC())
	if !errors.Is(err, store.ErrLeaseExpired) {
		t.Errorf("Heartbeat wrong lease: got %v, want ErrLeaseExpired", err)
	}
}

// TestWebhookCallReclaimStaleRespectsHeartbeat verifies a row with a fresh heartbeat
// is NOT reclaimed even if started_at is old.
func TestWebhookCallReclaimStaleRespectsHeartbeat(t *testing.T) {
	db := openTestWebhookDB(t)
	ws := NewSQLiteWebhookStore(db)
	cs := NewSQLiteWebhookCallStore(db)

	tenantID := uuid.New()
	ctx := testTenantCtx(tenantID)
	wh := &store.WebhookData{
		ID: uuid.New(), TenantID: tenantID, Name: "wh-hb2", Kind: "llm",
		SecretHash: "h-hb2", Scopes: []string{}, IPAllowlist: []string{},
		RateLimitPerMin: 60, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}
	if err := ws.Create(ctx, wh); err != nil {
		t.Fatalf("Create webhook: %v", err)
	}

	oldStart := time.Now().UTC().Add(-time.Hour)
	freshHB := time.Now().UTC() // recent heartbeat
	id := uuid.New()
	_, err := db.ExecContext(ctx,
		`INSERT INTO webhook_calls (id,tenant_id,webhook_id,delivery_id,mode,status,attempts,created_at,started_at,last_heartbeat_at,lease_token)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?)`,
		id, tenantID, wh.ID, uuid.New(), "async", "running", 0, oldStart, oldStart, freshHB, "lease-x",
	)
	if err != nil {
		t.Fatalf("insert running row: %v", err)
	}

	// Threshold = now - 90s. Fresh heartbeat (now) is NOT older than threshold → not reclaimed.
	n, err := cs.ReclaimStale(ctx, time.Now().UTC().Add(-90*time.Second))
	if err != nil {
		t.Fatalf("ReclaimStale: %v", err)
	}
	if n != 0 {
		t.Fatalf("reclaimed %d rows, want 0 (fresh heartbeat must protect row)", n)
	}

	var status string
	if err := db.QueryRowContext(ctx, `SELECT status FROM webhook_calls WHERE id = ?`, id).Scan(&status); err != nil {
		t.Fatalf("select row: %v", err)
	}
	if status != "running" {
		t.Fatalf("status = %q, want running", status)
	}
}

func TestWebhookListAndCountEscapeLikeWildcards(t *testing.T) {
	db := openTestWebhookDB(t)
	ws := NewSQLiteWebhookStore(db)

	tenantID := uuid.New()
	ctx := testTenantCtx(tenantID)
	now := time.Now().UTC().Truncate(time.Second)

	webhooks := []*store.WebhookData{
		{
			ID: uuid.New(), TenantID: tenantID, Name: "deploy_100%_prod", Kind: "llm",
			SecretHash: "h1", SecretPrefix: "wh_100%", Scopes: []string{}, IPAllowlist: []string{},
			RateLimitPerMin: 60, CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: uuid.New(), TenantID: tenantID, Name: "deployX1000Xprod", Kind: "llm",
			SecretHash: "h2", SecretPrefix: "whX1000", Scopes: []string{}, IPAllowlist: []string{},
			RateLimitPerMin: 60, CreatedAt: now, UpdatedAt: now,
		},
		{
			ID: uuid.New(), TenantID: tenantID, Name: `path\to\hook`, Kind: "llm",
			SecretHash: "h3", SecretPrefix: `wh\abc`, Scopes: []string{}, IPAllowlist: []string{},
			RateLimitPerMin: 60, CreatedAt: now, UpdatedAt: now,
		},
	}
	for _, w := range webhooks {
		if err := ws.Create(ctx, w); err != nil {
			t.Fatalf("Create %q: %v", w.Name, err)
		}
	}

	cases := []struct {
		query     string
		wantNames []string
	}{
		{query: "%", wantNames: []string{"deploy_100%_prod"}},
		{query: "100%", wantNames: []string{"deploy_100%_prod"}},
		{query: "deploy_100%", wantNames: []string{"deploy_100%_prod"}},
		{query: "wh_100%", wantNames: []string{"deploy_100%_prod"}},
		{query: `\to\`, wantNames: []string{`path\to\hook`}},
		{query: `wh\`, wantNames: []string{`path\to\hook`}},
	}

	for _, tc := range cases {
		list, err := ws.List(ctx, store.WebhookListFilter{Query: tc.query})
		if err != nil {
			t.Fatalf("List(query=%q): %v", tc.query, err)
		}
		if len(list) != len(tc.wantNames) {
			t.Errorf("List(query=%q) returned %d rows, want %d", tc.query, len(list), len(tc.wantNames))
		} else if list[0].Name != tc.wantNames[0] {
			t.Errorf("List(query=%q) got name %q, want %q", tc.query, list[0].Name, tc.wantNames[0])
		}

		count, err := ws.Count(ctx, store.WebhookListFilter{Query: tc.query})
		if err != nil {
			t.Fatalf("Count(query=%q): %v", tc.query, err)
		}
		if count != len(tc.wantNames) {
			t.Errorf("Count(query=%q) = %d, want %d", tc.query, count, len(tc.wantNames))
		}
	}
}
