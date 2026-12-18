package pg

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/nextlevelbuilder/goclaw/internal/store"
)

type webhookCapturedQuery struct {
	query string
	args  []driver.NamedValue
}

type webhookCaptureConnector struct {
	captured *[]webhookCapturedQuery
	countVal int64
}

func (c *webhookCaptureConnector) Connect(context.Context) (driver.Conn, error) {
	return &webhookCaptureConn{captured: c.captured, countVal: c.countVal}, nil
}

func (c *webhookCaptureConnector) Driver() driver.Driver { return nil }

type webhookCaptureConn struct {
	captured *[]webhookCapturedQuery
	countVal int64
}

func (c *webhookCaptureConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c *webhookCaptureConn) Close() error                        { return nil }
func (c *webhookCaptureConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }

func (c *webhookCaptureConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	*c.captured = append(*c.captured, webhookCapturedQuery{query: query, args: args})
	if strings.HasPrefix(query, "SELECT COUNT(*)") {
		return &webhookSingleIntRows{val: c.countVal}, nil
	}
	return &webhookEmptyRows{}, nil
}

type webhookEmptyRows struct{}

func (r *webhookEmptyRows) Columns() []string         { return nil }
func (r *webhookEmptyRows) Close() error              { return nil }
func (r *webhookEmptyRows) Next([]driver.Value) error { return io.EOF }

type webhookSingleIntRows struct {
	val  int64
	done bool
}

func (r *webhookSingleIntRows) Columns() []string { return []string{"count"} }
func (r *webhookSingleIntRows) Close() error      { return nil }
func (r *webhookSingleIntRows) Next(dest []driver.Value) error {
	if r.done {
		return io.EOF
	}
	r.done = true
	dest[0] = r.val
	return nil
}

func TestPGWebhookStoreListAndCountEscapeLikeWildcards(t *testing.T) {
	var captured []webhookCapturedQuery
	db := sql.OpenDB(&webhookCaptureConnector{captured: &captured})
	t.Cleanup(func() { db.Close() })

	ws := NewPGWebhookStore(db)
	ctx := store.WithTenantID(context.Background(), uuid.New())
	rawQuery := `100%_foo\bar`
	wantContains := `%100\%\_foo\\bar%`
	wantPrefix := `100\%\_foo\\bar%`

	if _, err := ws.List(ctx, store.WebhookListFilter{Query: rawQuery}); err != nil {
		t.Fatalf("List: %v", err)
	}
	if _, err := ws.Count(ctx, store.WebhookListFilter{Query: rawQuery}); err != nil {
		t.Fatalf("Count: %v", err)
	}

	if len(captured) != 2 {
		t.Fatalf("captured %d queries, want 2", len(captured))
	}

	for i, name := range []string{"List", "Count"} {
		q := captured[i]
		if !strings.Contains(q.query, `name ILIKE $2 ESCAPE '\'`) {
			t.Errorf("%s SQL missing ESCAPE clause on name ILIKE: %s", name, q.query)
		}
		if !strings.Contains(q.query, `secret_prefix LIKE $3 ESCAPE '\'`) {
			t.Errorf("%s SQL missing ESCAPE clause on secret_prefix LIKE: %s", name, q.query)
		}
		if len(q.args) < 3 {
			t.Fatalf("%s args len = %d, want >= 3", name, len(q.args))
		}
		if got, _ := q.args[1].Value.(string); got != wantContains {
			t.Errorf("%s name pattern arg = %q, want %q", name, got, wantContains)
		}
		if got, _ := q.args[2].Value.(string); got != wantPrefix {
			t.Errorf("%s secret_prefix pattern arg = %q, want %q", name, got, wantPrefix)
		}
	}
}
