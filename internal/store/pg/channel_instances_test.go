package pg

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

var errChannelRowsLost = errors.New("connection lost")

// channelBrokenRowsConnector serves one valid row, then fails.
type channelBrokenRowsConnector struct{}

func (c channelBrokenRowsConnector) Connect(context.Context) (driver.Conn, error) {
	return channelBrokenRowsConn{}, nil
}
func (c channelBrokenRowsConnector) Driver() driver.Driver { return nil }

type channelBrokenRowsConn struct{}

func (channelBrokenRowsConn) Prepare(string) (driver.Stmt, error) { return nil, driver.ErrSkip }
func (channelBrokenRowsConn) Close() error                        { return nil }
func (channelBrokenRowsConn) Begin() (driver.Tx, error)           { return nil, driver.ErrSkip }
func (channelBrokenRowsConn) QueryContext(context.Context, string, []driver.NamedValue) (driver.Rows, error) {
	return &channelBrokenRows{}, nil
}

type channelBrokenRows struct{ served bool }

func (r *channelBrokenRows) Columns() []string { return strings.Split(channelInstanceSelectCols, ",") }
func (r *channelBrokenRows) Close() error      { return nil }
func (r *channelBrokenRows) Next(dest []driver.Value) error {
	if r.served {
		return errChannelRowsLost
	}
	r.served = true
	now := time.Now()
	copy(dest, []driver.Value{
		uuid.NewString(), "a", nil, "telegram", uuid.NewString(),
		nil, nil,
		true, "user", now, now, uuid.NewString(),
	})
	return nil
}

// Callers stop the channels missing from the list, so a list cut short by a
// lost connection must be an error.
func TestPGChannelInstanceStore_ListAllEnabledReportsRowError(t *testing.T) {
	db := sql.OpenDB(channelBrokenRowsConnector{})
	defer db.Close()

	got, err := NewPGChannelInstanceStore(db, "").ListAllEnabled(context.Background())
	if !errors.Is(err, errChannelRowsLost) {
		t.Fatalf("got %d instances and error %v, want error %v", len(got), err, errChannelRowsLost)
	}
}
