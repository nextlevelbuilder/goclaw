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

type vaultCapturedQuery struct {
	query string
	args  []driver.NamedValue
}

type vaultCaptureConnector struct {
	captured *[]vaultCapturedQuery
}

func (c *vaultCaptureConnector) Connect(context.Context) (driver.Conn, error) {
	return &vaultCaptureConn{captured: c.captured}, nil
}

func (c *vaultCaptureConnector) Driver() driver.Driver { return nil }

type vaultCaptureConn struct {
	captured *[]vaultCapturedQuery
}

func (c *vaultCaptureConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c *vaultCaptureConn) Close() error                        { return nil }
func (c *vaultCaptureConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }

func (c *vaultCaptureConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	*c.captured = append(*c.captured, vaultCapturedQuery{query: query, args: args})
	return &vaultEmptyRows{}, nil
}

type vaultEmptyRows struct{}

func (r *vaultEmptyRows) Columns() []string         { return nil }
func (r *vaultEmptyRows) Close() error              { return nil }
func (r *vaultEmptyRows) Next([]driver.Value) error { return io.EOF }

func TestPGVaultStoreListTreeEntriesEscapesLikeWildcards(t *testing.T) {
	var captured []vaultCapturedQuery
	db := sql.OpenDB(&vaultCaptureConnector{captured: &captured})
	t.Cleanup(func() { db.Close() })

	vs := NewPGVaultStore(db)
	tenantID := uuid.New().String()
	rawPath := `100%_foo\bar`
	wantFilePrefix := `100\%\_foo\\bar/%`
	wantDeepPrefix := `100\%\_foo\\bar/%/%`

	if _, err := vs.ListTreeEntries(context.Background(), tenantID, store.VaultTreeOptions{Path: rawPath}); err != nil {
		t.Fatalf("ListTreeEntries: %v", err)
	}

	if len(captured) != 2 {
		t.Fatalf("captured %d queries, want 2", len(captured))
	}

	fileQ := captured[0]
	if !strings.Contains(fileQ.query, `path LIKE $2 ESCAPE '\' AND path NOT LIKE $3 ESCAPE '\'`) {
		t.Errorf("file query missing ESCAPE clauses: %s", fileQ.query)
	}
	if len(fileQ.args) < 3 {
		t.Fatalf("file query args len = %d, want >= 3", len(fileQ.args))
	}
	if got, _ := fileQ.args[1].Value.(string); got != wantFilePrefix {
		t.Errorf("file query LIKE arg = %q, want %q", got, wantFilePrefix)
	}
	if got, _ := fileQ.args[2].Value.(string); got != wantDeepPrefix {
		t.Errorf("file query NOT LIKE arg = %q, want %q", got, wantDeepPrefix)
	}

	deepQ := captured[1]
	if !strings.Contains(deepQ.query, `path LIKE $2 ESCAPE '\'`) {
		t.Errorf("deep query missing ESCAPE clause: %s", deepQ.query)
	}
	if len(deepQ.args) < 2 {
		t.Fatalf("deep query args len = %d, want >= 2", len(deepQ.args))
	}
	if got, _ := deepQ.args[1].Value.(string); got != wantDeepPrefix {
		t.Errorf("deep query LIKE arg = %q, want %q", got, wantDeepPrefix)
	}
}
