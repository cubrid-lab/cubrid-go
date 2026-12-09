package cubrid

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"net"
	"strings"
	"testing"
	"time"
)

// writeRecordingConn records whether anything was written to the socket. It
// supports only Read, Write, Close and the deadline methods; the embedded nil
// net.Conn panics on anything else.
type writeRecordingConn struct {
	net.Conn
	writes int
}

func (w *writeRecordingConn) Write(p []byte) (int, error) {
	w.writes++
	return len(p), nil
}

func (w *writeRecordingConn) Read([]byte) (int, error)         { return 0, net.ErrClosed }
func (w *writeRecordingConn) Close() error                     { return nil }
func (w *writeRecordingConn) SetDeadline(time.Time) error      { return nil }
func (w *writeRecordingConn) SetReadDeadline(time.Time) error  { return nil }
func (w *writeRecordingConn) SetWriteDeadline(time.Time) error { return nil }

func TestBeginTxRejectsUnsupportedOptions(t *testing.T) {
	levels := []sql.IsolationLevel{
		sql.LevelReadUncommitted,
		sql.LevelReadCommitted,
		sql.LevelWriteCommitted,
		sql.LevelRepeatableRead,
		sql.LevelSnapshot,
		sql.LevelSerializable,
		sql.LevelLinearizable,
	}
	cases := []struct {
		name string
		opts driver.TxOptions
		want string
	}{
		{"read only", driver.TxOptions{ReadOnly: true}, "read-only transactions"},
		{"level and read only", driver.TxOptions{Isolation: driver.IsolationLevel(sql.LevelSerializable), ReadOnly: true}, "non-default isolation level"},
		{"out of range level", driver.TxOptions{Isolation: driver.IsolationLevel(99)}, "non-default isolation level"},
		{"negative level", driver.TxOptions{Isolation: driver.IsolationLevel(-1)}, "non-default isolation level"},
	}
	for _, l := range levels {
		cases = append(cases, struct {
			name string
			opts driver.TxOptions
			want string
		}{l.String(), driver.TxOptions{Isolation: driver.IsolationLevel(l)}, "non-default isolation level"})
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sock := &writeRecordingConn{}
			c := &conn{socket: sock, autoCommit: true}
			tx, err := c.BeginTx(context.Background(), tc.opts)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("BeginTx(%+v) = %v, %v; want error containing %q", tc.opts, tx, err, tc.want)
			}
			if tx != nil {
				t.Fatalf("BeginTx returned a transaction with the error")
			}
			if !c.autoCommit {
				t.Fatalf("a rejected BeginTx changed autoCommit")
			}
			if sock.writes != 0 {
				t.Fatalf("a rejected BeginTx wrote %d times to the socket", sock.writes)
			}
		})
	}
}

func TestBeginTxAcceptsDefaultOptions(t *testing.T) {
	for _, opts := range []driver.TxOptions{
		{},
		{Isolation: driver.IsolationLevel(sql.LevelDefault), ReadOnly: false},
	} {
		sock := &writeRecordingConn{}
		c := &conn{socket: sock, autoCommit: true}
		tx, err := c.BeginTx(context.Background(), opts)
		if err != nil || tx == nil {
			t.Fatalf("BeginTx(%+v) = %v, %v; want a transaction", opts, tx, err)
		}
		if c.autoCommit {
			t.Fatalf("expected autoCommit=false after BeginTx")
		}
		if sock.writes != 0 {
			t.Fatalf("BeginTx wrote %d times to the socket", sock.writes)
		}
	}
}

// TestDBBeginTxRejectsUnsupportedOptions checks the database/sql path: the
// error reaches the caller and the connection stays usable for a default
// transaction afterwards.
func TestDBBeginTxRejectsUnsupportedOptions(t *testing.T) {
	db := sql.OpenDB(fixedConnector{c: &conn{socket: &writeRecordingConn{}, autoCommit: true}})
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if _, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true}); err == nil ||
		!strings.Contains(err.Error(), "read-only transactions") {
		t.Fatalf("ReadOnly: got %v", err)
	}
	if _, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelSerializable}); err == nil ||
		!strings.Contains(err.Error(), "non-default isolation level") {
		t.Fatalf("Serializable: got %v", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("default BeginTx after rejections: %v", err)
	}
	// The fake socket has no reply, so END_TRAN fails; only the cleanup matters.
	_ = tx.Rollback()
}

// fixedConnector hands out one prepared driver connection.
type fixedConnector struct{ c *conn }

func (f fixedConnector) Connect(context.Context) (driver.Conn, error) { return f.c, nil }
func (f fixedConnector) Driver() driver.Driver                        { return &Driver{} }
