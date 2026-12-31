package cubrid

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Tests for issue #87: fetching more rows (FETCH) honors the context the
// query was run with, and FETCH, Commit and Rollback (END_TRAN), which
// database/sql calls without a context, are bounded by the DSN readTimeout. A
// stalled or half-sent reply then returns an error instead of blocking
// forever, the connection is retired because its reply may still arrive,
// and an END_TRAN whose outcome is unknown is never reported as a success or
// as driver.ErrBadConn.

// stallOn makes f stop answering at the first request with function code fc:
// it writes partial (a reply cut short, or nothing) and then waits, without
// replying, until the client closes the socket. arrived is closed when that
// request has been read. Later requests, on any session, are answered.
func stallOn(f *fakeCAS, fc byte, partial []byte) (arrived <-chan struct{}) {
	ch := make(chan struct{})
	var stalled atomic.Bool
	f.beforeReply = func(got byte, nc net.Conn) bool {
		if got != fc || !stalled.CompareAndSwap(false, true) {
			return true
		}
		close(ch)
		if len(partial) > 0 {
			_, _ = nc.Write(partial)
		}
		_, _ = nc.Read(make([]byte, 1))
		return false
	}
	return ch
}

// partialReplies are the ways a reply can stop: nothing sent, the 4-byte
// length and part of CAS_INFO, and the frame header with part of the body.
var partialReplies = map[string][]byte{
	"no reply":                nil,
	"part of the header":      simpleResponsePacket(0)[:6],
	"header and part of body": simpleResponsePacket(0)[:SizeDataLength+SizeCASInfo+2],
}

// within runs fn and fails the test if it has not returned after limit.
func within(t *testing.T, limit time.Duration, what string, fn func() error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- fn() }()
	select {
	case err := <-done:
		return err
	case <-time.After(limit):
		t.Fatalf("%s still blocked after %v", what, limit)
		return nil
	}
}

// openFakeConn opens a driver connection to f with the DSN readTimeout set to
// timeout.
func openFakeConn(t *testing.T, f *fakeCAS, timeout time.Duration) *conn {
	t.Helper()
	dc, err := (&Driver{}).Open(f.dsn())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	c := dc.(*conn)
	t.Cleanup(func() {
		// Close the fake's sockets first: a call still blocked on a reply
		// then returns and releases the connection mutex Close needs.
		f.restart()
		_ = c.Close()
	})
	c.readTimeout = timeout
	return c
}

func TestEndTranIsBoundedByTimeout(t *testing.T) {
	for _, kind := range []string{"Commit", "Rollback"} {
		for name, partial := range partialReplies {
			t.Run(kind+"/"+name, func(t *testing.T) {
				f := newFakeCAS(t)
				arrived := stallOn(f, FuncEndTran, partial)
				c := openFakeConn(t, f, 200*time.Millisecond)
				dt, err := c.BeginTx(context.Background(), driver.TxOptions{})
				if err != nil {
					t.Fatalf("BeginTx: %v", err)
				}
				// A write in the transaction: END_TRAN may commit it.
				if _, err := c.ExecContext(context.Background(), "INSERT INTO t VALUES (1)", nil); err != nil {
					t.Fatalf("INSERT: %v", err)
				}
				end := dt.Commit
				if kind == "Rollback" {
					end = dt.Rollback
				}
				err = within(t, 5*time.Second, kind, end)
				<-arrived
				if err == nil {
					t.Fatalf("%s = nil after END_TRAN got no complete reply; the outcome is unknown", kind)
				}
				if errors.Is(err, driver.ErrBadConn) {
					t.Fatalf("%s = %v; ErrBadConn after END_TRAN was sent", kind, err)
				}
				if !strings.Contains(err.Error(), "outcome unknown") {
					t.Fatalf("%s = %v; want an error that says the outcome is unknown", kind, err)
				}
				if c.IsValid() {
					t.Fatalf("connection still valid after an END_TRAN with no reply")
				}
			})
		}
	}
}

// When the transaction's context is canceled, database/sql rolls back on its
// own goroutine, without a context, holding the connection. A CAS that does
// not answer the ROLLBACK must not keep that connection forever: here the
// pool has a single connection, and the next request needs it.
func TestTxCancelRollbackIsBounded(t *testing.T) {
	f := newFakeCAS(t)
	arrived := stallOn(f, FuncEndTran, nil)
	db, err := sql.Open("cubrid", f.dsn()+"&readTimeout=200ms")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithCancel(context.Background())
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	if _, err := tx.Exec("INSERT INTO t VALUES (1)"); err != nil {
		t.Fatalf("INSERT: %v", err)
	}
	cancel()
	<-arrived
	err = within(t, 5*time.Second, "the next request after the canceled transaction", func() error {
		return db.PingContext(context.Background())
	})
	if err != nil {
		t.Fatalf("Ping after the rollback timed out: %v", err)
	}
	if err := tx.Commit(); err == nil {
		t.Fatalf("Commit after cancellation = nil")
	}
}

// queryOpeners open rows whose next row needs a FETCH: through
// conn.QueryContext (PREPARE_AND_EXECUTE) and through a prepared statement
// (EXECUTE), the two places rows are made.
var queryOpeners = map[string]func(ctx context.Context, c *conn) (driver.Rows, error){
	"conn.QueryContext": func(ctx context.Context, c *conn) (driver.Rows, error) {
		return c.QueryContext(ctx, "SELECT v FROM t", nil)
	},
	// A direct query with arguments binds them through a temporary prepared
	// statement; its rows must also stop a waiting FETCH when the query's
	// context ends.
	"conn.QueryContext with arguments": func(ctx context.Context, c *conn) (driver.Rows, error) {
		return c.QueryContext(ctx, "SELECT v FROM t WHERE v = ?", []driver.NamedValue{{Ordinal: 1, Value: int64(1)}})
	},
	"stmt.QueryContext": func(ctx context.Context, c *conn) (driver.Rows, error) {
		s, err := c.PrepareContext(context.Background(), "SELECT v FROM t")
		if err != nil {
			return nil, err
		}
		return s.(*stmt).QueryContext(ctx, nil)
	},
}

// openTwoRowResult opens rows with one row inline and a second that needs a
// FETCH, which f will not answer, and reads the first row.
func openTwoRowResult(t *testing.T, ctx context.Context, open func(context.Context, *conn) (driver.Rows, error), partial []byte, timeout time.Duration) (*fakeCAS, *conn, driver.Rows, <-chan struct{}) {
	t.Helper()
	f := newFakeCAS(t)
	f.rowsTotal = 2
	f.answerFetch = true
	arrived := stallOn(f, FuncFetch, partial)
	c := openFakeConn(t, f, timeout)
	r, err := open(ctx, c)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if err := r.Next(make([]driver.Value, 1)); err != nil {
		t.Fatalf("first Next: %v", err)
	}
	return f, c, r, arrived
}

func TestRowsNextFetchHonorsQueryContext(t *testing.T) {
	for opener, open := range queryOpeners {
		for name, partial := range partialReplies {
			t.Run(opener+"/canceled/"+name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				// The DSN readTimeout is long, so only the context can end the FETCH.
				_, c, r, arrived := openTwoRowResult(t, ctx, open, partial, time.Minute)
				go func() { <-arrived; cancel() }()
				err := within(t, 5*time.Second, "Next", func() error { return r.Next(make([]driver.Value, 1)) })
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("Next = %v, want context.Canceled", err)
				}
				if c.IsValid() {
					t.Fatalf("connection still valid after an interrupted FETCH")
				}
			})
		}
		t.Run(opener+"/deadline", func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
			defer cancel()
			_, c, r, _ := openTwoRowResult(t, ctx, open, nil, time.Minute)
			err := within(t, 5*time.Second, "Next", func() error { return r.Next(make([]driver.Value, 1)) })
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Next = %v, want context.DeadlineExceeded", err)
			}
			if c.IsValid() {
				t.Fatalf("connection still valid after an interrupted FETCH")
			}
		})
	}
}

// Without a context to end it (database/sql passes context.Background for
// Query), a FETCH that gets no reply ends after the DSN readTimeout.
func TestRowsNextFetchBoundedByTimeout(t *testing.T) {
	for opener, open := range queryOpeners {
		t.Run(opener, func(t *testing.T) {
			_, c, r, _ := openTwoRowResult(t, context.Background(), open, nil, 200*time.Millisecond)
			err := within(t, 5*time.Second, "Next", func() error { return r.Next(make([]driver.Value, 1)) })
			if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("Next = %v, want the FETCH timeout error", err)
			}
			// The error must stay an *OperationalError, not a wrapper around one.
			if _, ok := err.(*OperationalError); !ok || !strings.Contains(err.Error(), "readTimeout") {
				t.Fatalf("Next = %T %v, want an *OperationalError that names the readTimeout", err, err)
			}
			if c.IsValid() {
				t.Fatalf("connection still valid after a FETCH with no reply")
			}
		})
	}
}

// A context that has already ended stops the FETCH before it is sent; the
// connection has nothing in flight and stays usable.
func TestRowsNextAfterCancelSendsNoFetch(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	f, c, r, _ := openTwoRowResult(t, ctx, queryOpeners["conn.QueryContext"], nil, time.Minute)
	cancel()
	if err := r.Next(make([]driver.Value, 1)); !errors.Is(err, context.Canceled) {
		t.Fatalf("Next = %v, want context.Canceled", err)
	}
	for _, e := range f.entries() {
		if strings.Contains(e, "FETCH") {
			t.Fatalf("FETCH sent after the context ended; log: %q", f.entries())
		}
	}
	if !c.IsValid() {
		t.Fatalf("connection retired although nothing was sent")
	}
}

// Through database/sql: canceling the query's context while Rows.Next waits
// for a FETCH reply ends Next with the context's error, and the pool's only
// connection is replaced rather than left blocked.
func TestDBRowsNextCanceledDuringFetch(t *testing.T) {
	f := newFakeCAS(t)
	f.rowsTotal = 2
	f.answerFetch = true
	arrived := stallOn(f, FuncFetch, nil)
	db, err := sql.Open("cubrid", f.dsn()+"&readTimeout=1m")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rows, err := db.QueryContext(ctx, "SELECT v FROM t")
	if err != nil {
		t.Fatalf("QueryContext: %v", err)
	}
	if !rows.Next() {
		t.Fatalf("first Next: %v", rows.Err())
	}
	go func() { <-arrived; cancel() }()
	if err := within(t, 5*time.Second, "Rows.Next", func() error {
		if rows.Next() {
			return errors.New("second row returned")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := rows.Err(); !errors.Is(err, context.Canceled) {
		t.Fatalf("rows.Err() = %v, want context.Canceled", err)
	}
	if err := within(t, 5*time.Second, "Ping", func() error { return db.PingContext(context.Background()) }); err != nil {
		t.Fatalf("Ping: %v", err)
	}
}

// TestIntegrationRowsNextHonorsQueryContext runs a query whose result needs
// several FETCH requests on a live server, cancels its context part way
// through, and checks that iteration stops with the context's error and the
// pool keeps working. A transaction committed and one rolled back with the
// DSN readTimeout armed show END_TRAN's normal path is unchanged.
func TestIntegrationRowsNextHonorsQueryContext(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db := openIntegrationDB(t)
	tbl := newOwnedTable(t, db, "fetchctx", "id INT PRIMARY KEY")
	const total = 2000
	if _, err := db.Exec(fmt.Sprintf("INSERT INTO %s SELECT ROWNUM FROM db_class a, db_class b, db_class c LIMIT %d", tbl, total)); err != nil {
		t.Fatalf("fill: %v", err)
	}

	// Uncanceled, every row arrives across several FETCH requests.
	var n int
	rows, err := db.QueryContext(context.Background(), "SELECT id FROM "+tbl+" ORDER BY id")
	if err != nil {
		t.Fatalf("QueryContext: %v", err)
	}
	for rows.Next() {
		n++
	}
	if err := rows.Err(); err != nil || n != total {
		t.Fatalf("read %d rows, err %v; want %d", n, err, total)
	}
	rows.Close()

	// Canceled after the first row: database/sql closes the rows, and a
	// FETCH that Next would send instead returns the context's error, so
	// iteration ends before the last row with context.Canceled.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rows, err = db.QueryContext(ctx, "SELECT id FROM "+tbl+" ORDER BY id")
	if err != nil {
		t.Fatalf("QueryContext: %v", err)
	}
	n = 0
	for rows.Next() {
		n++
		if n == 1 {
			cancel()
		}
	}
	if err := rows.Err(); !errors.Is(err, context.Canceled) || n >= total {
		t.Fatalf("after cancel: read %d of %d rows, rows.Err() = %v; want context.Canceled before the last row", n, total, err)
	}
	rows.Close()
	if err := db.PingContext(context.Background()); err != nil {
		t.Fatalf("Ping after the canceled cursor: %v", err)
	}

	for _, commit := range []bool{true, false} {
		tx, err := db.Begin()
		if err != nil {
			t.Fatalf("Begin: %v", err)
		}
		if _, err := tx.Exec("INSERT INTO "+tbl+" VALUES (?)", total+1); err != nil {
			t.Fatalf("INSERT: %v", err)
		}
		end := tx.Rollback
		if commit {
			end = tx.Commit
		}
		if err := end(); err != nil {
			t.Fatalf("end (commit=%v): %v", commit, err)
		}
		var c int
		if err := db.QueryRow("SELECT COUNT(*) FROM "+tbl+" WHERE id = ?", total+1).Scan(&c); err != nil {
			t.Fatalf("count: %v", err)
		}
		if want := map[bool]int{true: 1, false: 0}[commit]; c != want {
			t.Fatalf("commit=%v: %d rows with id total+1, want %d", commit, c, want)
		}
		if commit {
			if _, err := db.Exec("DELETE FROM "+tbl+" WHERE id = ?", total+1); err != nil {
				t.Fatalf("DELETE: %v", err)
			}
		}
	}
}

// A readTimeout so short that it has expired before the FETCH is sent is still
// reported as a readTimeout expiry (an *OperationalError), not as the bare
// context.DeadlineExceeded that only the query's own context may produce.
func TestRowsNextEarlyReadTimeoutIsOperationalError(t *testing.T) {
	f := newFakeCAS(t)
	f.rowsTotal = 2
	f.answerFetch = true
	db, err := sql.Open("cubrid", f.dsn()+"&readTimeout=1ns")
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	rows, err := db.QueryContext(context.Background(), "SELECT v FROM t")
	if err != nil {
		t.Fatalf("QueryContext: %v", err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatalf("first Next: %v", rows.Err())
	}
	if rows.Next() {
		t.Fatal("second Next returned a row, want the readTimeout error")
	}
	err = rows.Err()
	if _, ok := err.(*OperationalError); !ok || !strings.Contains(err.Error(), "readTimeout") {
		t.Fatalf("rows.Err() = %T %v, want an *OperationalError naming the readTimeout", err, err)
	}
}
