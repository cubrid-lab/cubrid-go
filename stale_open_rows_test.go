package cubrid

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// database/sql closes a pinned connection as soon as a call returns
// driver.ErrBadConn, and that close waits for the connection's open Rows. So a
// stale statement must report an ordinary error while Rows are open, or the
// call and the caller's Close wait for each other.
func TestStaleStatementDoesNotBlockPinnedConnWithOpenRows(t *testing.T) {
	for _, args := range [][]any{nil, {int64(1)}} {
		f := newFakeCAS(t)
		f.distinctHandles = true
		db, err := sql.Open("cubrid", f.dsn())
		if err != nil {
			t.Fatal(err)
		}
		ctx := context.Background()
		c, err := db.Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		query := "UPDATE t SET v = 1"
		if args != nil {
			query = "UPDATE t SET v = ?"
		}
		old, err := c.PrepareContext(ctx, query)
		if err != nil {
			t.Fatalf("Prepare: %v", err)
		}
		f.restart()
		rows, err := c.QueryContext(ctx, "SELECT v FROM t")
		if err != nil {
			t.Fatalf("Query on the new session: %v", err)
		}

		done := make(chan error, 1)
		go func() {
			_, err := old.ExecContext(ctx, args...)
			done <- err
		}()
		select {
		case err = <-done:
		case <-time.After(3 * time.Second):
			t.Fatal("the stale statement blocked while rows were open")
		}
		if err == nil || errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) {
			t.Fatalf("err = %v, want an ordinary error", err)
		}
		for _, e := range sessionLog(f.entries(), "s2") {
			if e == "s2 EXECUTE "+query || e == "s2 EXECUTE unknown handle 1001" {
				t.Fatalf("the old handle reached the new session: %q", e)
			}
		}
		if !rows.Next() {
			t.Fatalf("rows on the new session: %v", rows.Err())
		}
		_ = rows.Close()
		if _, err := c.ExecContext(ctx, "UPDATE t SET v = 2"); err != nil {
			t.Fatalf("pinned connection after the error: %v", err)
		}
		_ = old.Close()
		_ = c.Close()
		_ = db.Close()
	}
}

// The same, when the session is replaced between the temporary PREPARE and the
// EXECUTE of a call made while the statement's earlier rows are still open.
func TestStaleTemporaryHandleDoesNotBlockPinnedConn(t *testing.T) {
	f := newFakeCAS(t)
	f.distinctHandles = true
	f.rowsTotal = 3 // keeps the first rows using the handle
	// Drop the session at the second CHECK_CAS probe after arming: the first
	// precedes the temporary PREPARE, the second its EXECUTE.
	var probes atomic.Int32
	var armed atomic.Bool
	f.beforeReply = func(fc byte, _ net.Conn) bool {
		return fc != FuncCheckCas || !armed.Load() || probes.Add(1) != 2
	}
	db, err := sql.Open("cubrid", f.dsn())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	ctx := context.Background()
	c, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	st, err := c.PrepareContext(ctx, "SELECT v FROM t WHERE k = ?")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	defer func() { _ = st.Close() }()
	first, err := st.QueryContext(ctx, 1)
	if err != nil {
		t.Fatalf("first Query: %v", err)
	}
	defer func() { _ = first.Close() }()
	armed.Store(true)

	done := make(chan error, 1)
	go func() {
		rows, err := st.QueryContext(ctx, 2)
		if err == nil {
			_ = rows.Close()
		}
		done <- err
	}()
	select {
	case err = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the second call blocked while the first rows were open")
	}
	if !errors.Is(err, errStatementFromEarlierSession) {
		t.Fatalf("err = %v, want errStatementFromEarlierSession", err)
	}
	for _, e := range sessionLog(f.entries(), "s2") {
		if strings.HasPrefix(e, "s2 EXECUTE") {
			t.Fatalf("an old handle reached the new session: %q", e)
		}
	}
	var v int
	if err := c.QueryRowContext(ctx, "SELECT v FROM t").Scan(&v); err != nil {
		t.Fatalf("pinned connection with the first rows open: %v", err)
	}
}
