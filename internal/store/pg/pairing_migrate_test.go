package pg

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"strings"
	"testing"

	"github.com/nextlevelbuilder/goclaw/internal/store"
)

type pairingCapturedExec struct {
	query string
	args  []driver.NamedValue
}

type pairingCaptureConnector struct {
	captured *[]pairingCapturedExec
}

func (c *pairingCaptureConnector) Connect(context.Context) (driver.Conn, error) {
	return &pairingCaptureConn{captured: c.captured}, nil
}

func (c *pairingCaptureConnector) Driver() driver.Driver { return nil }

type pairingCaptureConn struct {
	captured *[]pairingCapturedExec
}

func (c *pairingCaptureConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (c *pairingCaptureConn) Close() error                        { return nil }
func (c *pairingCaptureConn) Begin() (driver.Tx, error)           { return &pairingNoopTx{}, nil }

func (c *pairingCaptureConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	*c.captured = append(*c.captured, pairingCapturedExec{query: query, args: args})
	return driver.RowsAffected(1), nil
}

type pairingNoopTx struct{}

func (t *pairingNoopTx) Commit() error   { return nil }
func (t *pairingNoopTx) Rollback() error { return nil }

func TestPGPairingStore_MigrateGroupChatID_UsesEscapedChannel(t *testing.T) {
	var captured []pairingCapturedExec
	db := sql.OpenDB(&pairingCaptureConnector{captured: &captured})
	t.Cleanup(func() { _ = db.Close() })

	s := NewPGPairingStore(db)
	ctx := store.WithTenantID(context.Background(), store.MasterTenantID)

	if err := s.MigrateGroupChatID(ctx, "tg_work", "-1001", "-1002001"); err != nil {
		t.Fatalf("MigrateGroupChatID: %v", err)
	}

	var sessExec *pairingCapturedExec
	for i := range captured {
		if strings.Contains(captured[i].query, "UPDATE sessions") {
			sessExec = &captured[i]
			break
		}
	}
	if sessExec == nil {
		t.Fatalf("expected UPDATE sessions query, got %d queries", len(captured))
	}
	if strings.Contains(sessExec.query, ":telegram:") {
		t.Errorf("UPDATE sessions query hardcodes :telegram:: %s", sessExec.query)
	}
	if !strings.Contains(sessExec.query, `ESCAPE '\'`) {
		t.Errorf("UPDATE sessions query missing ESCAPE clause: %s", sessExec.query)
	}

	wantPattern := `%:tg\_work:%:-1001%`
	foundPattern := false
	for _, a := range sessExec.args {
		if v, ok := a.Value.(string); ok && v == wantPattern {
			foundPattern = true
			break
		}
	}
	if !foundPattern {
		t.Errorf("UPDATE sessions args missing escaped pattern %q; got %+v", wantPattern, sessExec.args)
	}
}
