package cubrid

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"math"
	"net"
	"strings"
	"testing"
	"time"
)

// countEntries returns how many log entries contain substr.
func countEntries(f *fakeCAS, substr string) int {
	n := 0
	for _, e := range f.entries() {
		if strings.Contains(e, substr) {
			n++
		}
	}
	return n
}

// TestDirectExecBindsValues is the #142 regression: db.Exec with arguments
// prepares the SQL as written, executes it with the values bound, and
// releases the handle. Nothing is interpolated, and the escaping-mode probe
// is never sent.
func TestDirectExecBindsValues(t *testing.T) {
	f := newFakeCAS(t)
	db, err := sql.Open("cubrid", f.dsn())
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)

	res, err := db.Exec("UPDATE t SET v = ? WHERE k = ?", `it's \ a'); DROP TABLE t; --`, int64(7))
	if err != nil {
		t.Fatalf("Exec: %v", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("RowsAffected = %d, want 1", n)
	}
	want := []string{
		"s1 PREPARE UPDATE t SET v = ? WHERE k = ?",
		"s1 EXECUTE UPDATE t SET v = ? WHERE k = ?",
		"s1 CLOSE_REQ UPDATE t SET v = ? WHERE k = ?",
	}
	if got := f.entries(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests %q, want %q", got, want)
	}
	f.mu.Lock()
	body := f.executeBodies[0]
	f.mu.Unlock()
	binds := executeBinds(t, body)
	if len(binds) != 2 || binds[0].typ != TypeString || string(binds[0].value) != `it's \ a'); DROP TABLE t; --`+"\x00" ||
		binds[1].typ != TypeBigInt || !bytes.Equal(binds[1].value, be64(7)) {
		t.Fatalf("bound %+v", binds)
	}
}

// TestDirectQueryBindsValuesAndRowsReleaseHandle covers db.Query with
// arguments: the rows own the handle prepared for them, fetch with it, and
// release it on Close.
func TestDirectQueryBindsValuesAndRowsReleaseHandle(t *testing.T) {
	f := newFakeCAS(t)
	f.rowsTotal = 2
	f.answerFetch = true
	db, err := sql.Open("cubrid", f.dsn())
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)

	for i := 0; i < 2; i++ {
		r, err := db.Query("SELECT v FROM t WHERE k = ?", int64(1))
		if err != nil {
			t.Fatalf("Query: %v", err)
		}
		n := 0
		for r.Next() {
			n++
		}
		if err := r.Err(); err != nil || n != 2 {
			t.Fatalf("rows: %d err %v, want 2", n, err)
		}
		_ = r.Close()
	}
	one := []string{
		"s1 PREPARE SELECT v FROM t WHERE k = ?",
		"s1 EXECUTE SELECT v FROM t WHERE k = ?",
		"s1 FETCH SELECT v FROM t WHERE k = ?",
		"s1 CLOSE_REQ SELECT v FROM t WHERE k = ?",
	}
	want := append(append([]string(nil), one...), one...)
	if got := f.entries(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests %q, want %q", got, want)
	}
}

// TestDirectBindRejectsBeforeExecute verifies that a value without a
// verified encoding fails before anything is sent, and that an argument
// count that differs from the placeholders the server reports fails after
// PREPARE but before EXECUTE, releasing the handle. Neither falls back to
// interpolated SQL, and the connection stays usable.
func TestDirectBindRejectsBeforeExecute(t *testing.T) {
	f := newFakeCAS(t)
	dc, err := (&Driver{}).Open(f.dsn())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	c := dc.(*conn)
	defer func() { _ = c.Close() }()
	ctx := context.Background()
	named := func(vs ...driver.Value) []driver.NamedValue {
		out := make([]driver.NamedValue, len(vs))
		for i, v := range vs {
			out[i] = driver.NamedValue{Ordinal: i + 1, Value: v}
		}
		return out
	}

	for name, args := range map[string][]driver.NamedValue{
		"NaN":         named(math.NaN()),
		"+Inf":        named(math.Inf(1)),
		"year 10000":  named(time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)),
		"unsupported": named(struct{}{}),
	} {
		if _, err := c.ExecContext(ctx, "UPDATE t SET v = ?", args); err == nil {
			t.Fatalf("ExecContext with %s: want an error", name)
		}
		if _, err := c.QueryContext(ctx, "SELECT v FROM t WHERE k = ?", args); err == nil {
			t.Fatalf("QueryContext with %s: want an error", name)
		}
	}
	if got := f.entries(); len(got) != 0 {
		t.Fatalf("unencodable values sent %q, want nothing", got)
	}

	_, err = c.ExecContext(ctx, "UPDATE t SET v = ?", named(int64(1), int64(2)))
	if err == nil || errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("ExecContext with 2 arguments for 1 placeholder: err %v, want a non-retryable error", err)
	}
	want := []string{"s1 PREPARE UPDATE t SET v = ?", "s1 CLOSE_REQ UPDATE t SET v = ?"}
	if got := f.entries(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests %q, want %q", got, want)
	}
	if _, err := c.ExecContext(ctx, "UPDATE t SET v = ?", named("ok")); err != nil {
		t.Fatalf("ExecContext after rejected calls: %v", err)
	}
	if n := countEntries(f, "PREPARE_AND_EXECUTE"); n != 0 {
		t.Fatalf("%d PREPARE_AND_EXECUTE requests, want none (no interpolation)", n)
	}
}

// TestDirectExecServerErrorIsNotRetried verifies that an EXECUTE the server
// refuses is returned as is: the handle is released, and the statement is
// neither repeated nor sent again as interpolated SQL.
func TestDirectExecServerErrorIsNotRetried(t *testing.T) {
	f := newFakeCAS(t)
	f.rewrite = func(fc byte, reply []byte) []byte {
		if fc != FuncExecute {
			return reply
		}
		w := newPacketWriter()
		w.writeInt(-2)   // database server error
		w.writeInt(-494) // semantic error, as for a value the column cannot take
		w.writeRawBytes([]byte("Cannot coerce host var to type integer.\x00"))
		return outTranPacket(w.toBytes())
	}
	db, err := sql.Open("cubrid", f.dsn())
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("UPDATE t SET v = ?", int64(math.MaxInt64)); err == nil {
		t.Fatal("Exec: want the server error")
	}
	want := []string{
		"s1 PREPARE UPDATE t SET v = ?",
		"s1 EXECUTE UPDATE t SET v = ?",
		"s1 CLOSE_REQ UPDATE t SET v = ?",
	}
	if got := f.entries(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests %q, want %q", got, want)
	}
}

// TestDirectExecMalformedReplyRetiresBeforeCleanup verifies that a malformed
// EXECUTE reply retires the connection and returns its error at once. The
// driver must not first send CLOSE_REQ for the temporary handle: with a CAS
// that has stopped answering, that extra wait would hold the connection lock
// and keep the error from ever being returned.
func TestDirectExecMalformedReplyRetiresBeforeCleanup(t *testing.T) {
	f := newFakeCAS(t)
	f.rewrite = func(fc byte, reply []byte) []byte {
		if fc == FuncExecute {
			return truncatedBody(reply, 1)
		}
		return reply
	}
	dc, err := (&Driver{}).Open(f.dsn())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	c := dc.(*conn)
	defer func() { _ = c.Close() }()
	_, err = c.ExecContext(context.Background(), "UPDATE t SET v = ?", []driver.NamedValue{{Ordinal: 1, Value: int64(1)}})
	assertMalformed(t, err)
	if c.IsValid() {
		t.Fatal("connection still valid after a malformed EXECUTE reply")
	}
	if n := countEntries(f, "CLOSE_REQ"); n != 0 {
		t.Fatalf("%d CLOSE_REQ requests after a malformed EXECUTE reply, want none: %q", n, f.entries())
	}
}

// TestDirectExecLostReplyIsNotReplayed verifies the safety rule for a
// request that may have run: when the session dies after EXECUTE was sent
// and before its reply, the error is not driver.ErrBadConn, so database/sql
// does not run the statement again on another connection.
func TestDirectExecLostReplyIsNotReplayed(t *testing.T) {
	f := newFakeCAS(t)
	f.beforeReply = func(fc byte, _ net.Conn) bool { return fc != FuncExecute }
	db, err := sql.Open("cubrid", f.dsn())
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	_, err = db.Exec("UPDATE t SET v = ?", "x")
	if err == nil || errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("Exec with a lost EXECUTE reply: err %v, want an ambiguous-outcome error", err)
	}
	if n := countEntries(f, " EXECUTE "); n != 1 {
		t.Fatalf("EXECUTE sent %d times, want once; log %q", n, f.entries())
	}
}

// TestDirectPathsRetireConnOnCancel verifies that canceling a direct query
// or execution with arguments while its EXECUTE reply is outstanding
// returns context.Canceled and retires the connection.
func TestDirectPathsRetireConnOnCancel(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(ctx context.Context, c *conn) error
	}{
		{"ExecContext", func(ctx context.Context, c *conn) error {
			_, err := c.ExecContext(ctx, "UPDATE t SET v = ?", []driver.NamedValue{{Ordinal: 1, Value: "x"}})
			return err
		}},
		{"QueryContext", func(ctx context.Context, c *conn) error {
			_, err := c.QueryContext(ctx, "SELECT v FROM t WHERE k = ?", []driver.NamedValue{{Ordinal: 1, Value: int64(1)}})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeCAS(t)
			dc, err := (&Driver{}).Open(f.dsn())
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			c := dc.(*conn)
			defer func() { _ = c.Close() }()
			// Runs before Close: ending the server's sockets releases the held
			// EXECUTE, so a regression fails with its message instead of Close
			// waiting on the connection lock until the package times out.
			defer f.restart()
			arrived := holdFirst(t, f, FuncExecute)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- tc.run(ctx, c) }()
			select {
			case <-arrived:
			case <-time.After(3 * time.Second):
				t.Fatal("EXECUTE never reached the CAS")
			}
			cancel()
			select {
			case err := <-done:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("%s = %v, want context.Canceled", tc.name, err)
				}
			case <-time.After(time.Second):
				t.Fatalf("%s did not return within 1s of cancellation", tc.name)
			}
			if c.IsValid() {
				t.Fatal("connection still valid after a canceled request")
			}
		})
	}
}
