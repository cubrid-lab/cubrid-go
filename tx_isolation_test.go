package cubrid

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"
)

// Tests for issue #106: BeginTx honors sql.LevelReadCommitted and
// sql.LevelRepeatableRead by setting the session isolation level for the
// transaction and putting the previous level back when it ends.

// isolationReq is one request seen by isolationServer: its function code and,
// for SET_DB_PARAMETER, the level it sets.
type isolationReq struct {
	fc    byte
	level int32
}

func (r isolationReq) String() string {
	names := map[byte]string{FuncCheckCas: "CHECK_CAS", FuncGetDbParameter: "GET", FuncSetDbParameter: "SET", FuncEndTran: "END_TRAN"}
	if r.fc == FuncSetDbParameter {
		return fmt.Sprintf("SET %d", r.level)
	}
	if n, ok := names[r.fc]; ok {
		return n
	}
	return fmt.Sprintf("FC%d", r.fc)
}

// casErrorReply is a framed CAS error reply.
func casErrorReply(code int32, msg string) []byte {
	w := newPacketWriter()
	w.writeInt(-1)
	w.writeInt(code)
	w.writeRawBytes(append([]byte(msg), 0))
	return outTranPacket(w.toBytes())
}

// isolationConn returns a conn on a pipe whose other end answers like a CAS
// whose session isolation level is level: CHECK_CAS reports the CAS alive,
// GET_DB_PARAMETER returns level, SET_DB_PARAMETER and END_TRAN succeed
// unless setReply or endReply return a reply. Every reply reports the
// session out of a transaction, as CUBRID 11.4 does with autocommit, so the
// driver probes with CHECK_CAS before each request. The returned function
// closes the pipe and returns the requests seen.
//
// If hangOn is not 0, the server reads a request with that function code and
// then neither replies nor reads again, as a stalled CAS does. If dropAfter
// is not 0, it closes the pipe after answering that function code, as a CAS
// that goes away does.
func isolationConn(t *testing.T, level int32, setReply func(level int32) []byte, endReply []byte, hangOn, dropAfter byte) (*conn, func() []isolationReq) {
	t.Helper()
	client, server := net.Pipe()
	c := &conn{socket: client, autoCommit: true, defaultAutoCommit: true, protoVer: ProtoVersion}
	done := make(chan []isolationReq, 1)
	go func() {
		var seen []isolationReq
		defer func() { done <- seen }()
		for {
			fc, body, err := readRequest(server)
			if err != nil {
				return
			}
			r := isolationReq{fc: fc}
			reply := outTranPacket([]byte{0, 0, 0, 0})
			switch fc {
			case FuncCheckCas:
				reply = emptyCheckCasResponse()
			case FuncGetDbParameter:
				w := newPacketWriter()
				w.writeInt(0)
				w.writeInt(level)
				reply = outTranPacket(w.toBytes())
			case FuncSetDbParameter:
				r.level = int32(binary.BigEndian.Uint32(body[12:16])) // #nosec G115 -- test decode of a CAS INT
				if setReply != nil {
					if rep := setReply(r.level); rep != nil {
						reply = rep
					}
				}
				if reply != nil && len(reply) == 0 {
					// setReply asked for no reply: wait, without
					// replying, until the client closes the pipe.
					seen = append(seen, r)
					_, _ = server.Read(make([]byte, 1))
					return
				}
			case FuncEndTran:
				if endReply != nil {
					reply = endReply
				}
			}
			seen = append(seen, r)
			if fc == hangOn {
				// Wait, without replying, until the client closes the pipe.
				_, _ = server.Read(make([]byte, 1))
				return
			}
			if _, err := server.Write(reply); err != nil {
				return
			}
			if fc == dropAfter {
				_ = server.Close()
				return
			}
		}
	}()
	return c, func() []isolationReq {
		_ = client.Close()
		_ = server.Close()
		return <-done
	}
}

func requestsString(reqs []isolationReq) string {
	var s []string
	for _, r := range reqs {
		s = append(s, r.String())
	}
	return strings.Join(s, ", ")
}

func TestBeginTxAppliesAndRestoresIsolation(t *testing.T) {
	for _, tc := range []struct {
		name     string
		level    sql.IsolationLevel
		rollback bool
		want     string
	}{
		{"repeatable read, commit", sql.LevelRepeatableRead, false,
			"CHECK_CAS, GET, CHECK_CAS, SET 5, CHECK_CAS, END_TRAN, CHECK_CAS, SET 4"},
		{"repeatable read, rollback", sql.LevelRepeatableRead, true,
			"CHECK_CAS, GET, CHECK_CAS, SET 5, CHECK_CAS, END_TRAN, CHECK_CAS, SET 4"},
		// The session already has the level: only GET is sent, and nothing
		// is restored.
		{"read committed on a read committed session", sql.LevelReadCommitted, false,
			"CHECK_CAS, GET, CHECK_CAS, END_TRAN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, stop := isolationConn(t, cubridIsolationReadCommitted, nil, nil, 0, 0)
			dt, err := c.BeginTx(context.Background(), driver.TxOptions{Isolation: driver.IsolationLevel(tc.level)})
			if err != nil {
				t.Fatalf("BeginTx: %v", err)
			}
			if c.autoCommit {
				t.Fatalf("autoCommit still true inside the transaction")
			}
			if tc.rollback {
				err = dt.Rollback()
			} else {
				err = dt.Commit()
			}
			if err != nil {
				t.Fatalf("end: %v", err)
			}
			if !c.IsValid() || !c.autoCommit || c.txIsolation != 0 {
				t.Fatalf("after the transaction: valid=%v autoCommit=%v txIsolation=%d", c.IsValid(), c.autoCommit, c.txIsolation)
			}
			if got := requestsString(stop()); got != tc.want {
				t.Fatalf("requests = %s\nwant       %s", got, tc.want)
			}
		})
	}
}

// TestBeginTxRejectedSetLeavesConnUnchanged: when the CAS rejects
// SET_DB_PARAMETER, BeginTx returns its error, no transaction starts and
// the connection stays usable in autocommit mode.
func TestBeginTxRejectedSetLeavesConnUnchanged(t *testing.T) {
	c, stop := isolationConn(t, cubridIsolationReadCommitted, func(int32) []byte {
		return casErrorReply(-1157, "Isolation level value in MVCC must be 'read committed', 'repeatable read' or 'serializable'.")
	}, nil, 0, 0)
	dt, err := c.BeginTx(context.Background(), driver.TxOptions{Isolation: driver.IsolationLevel(sql.LevelRepeatableRead)})
	if err == nil || dt != nil || !strings.Contains(err.Error(), "-1157") {
		t.Fatalf("BeginTx = %v, %v; want the CAS error", dt, err)
	}
	if !c.autoCommit || !c.IsValid() || c.txIsolation != 0 {
		t.Fatalf("after a rejected SET: autoCommit=%v valid=%v txIsolation=%d", c.autoCommit, c.IsValid(), c.txIsolation)
	}
	if got, want := requestsString(stop()), "CHECK_CAS, GET, CHECK_CAS, SET 5"; got != want {
		t.Fatalf("requests = %s, want %s", got, want)
	}
}

// TestCommitSucceedsWhenRestoringIsolationFails: once END_TRAN succeeded, a
// failure to put the session level back (a rejected SET, or a CAS that goes
// away after END_TRAN) must not be reported as a failed commit or rollback (a
// caller could retry a committed write); the connection is retired instead.
func TestCommitSucceedsWhenRestoringIsolationFails(t *testing.T) {
	rejectRestore := func(level int32) []byte {
		if level == cubridIsolationReadCommitted {
			return casErrorReply(-1000, "restore rejected")
		}
		return nil
	}
	for _, tc := range []struct {
		name      string
		setReply  func(int32) []byte
		dropAfter byte
	}{
		{"restore rejected", rejectRestore, 0},
		{"CAS gone after END_TRAN", nil, FuncEndTran},
	} {
		for _, rollback := range []bool{false, true} {
			c, stop := isolationConn(t, cubridIsolationReadCommitted, tc.setReply, nil, 0, tc.dropAfter)
			t.Cleanup(func() { stop() })
			dt, err := c.BeginTx(context.Background(), driver.TxOptions{Isolation: driver.IsolationLevel(sql.LevelRepeatableRead)})
			if err != nil {
				t.Fatalf("%s: BeginTx: %v", tc.name, err)
			}
			if rollback {
				err = dt.Rollback()
			} else {
				err = dt.Commit()
			}
			if err != nil {
				t.Fatalf("%s rollback=%v: end = %v, want nil: END_TRAN succeeded", tc.name, rollback, err)
			}
			if c.IsValid() {
				t.Fatalf("%s rollback=%v: a session left at the transaction's level is still valid", tc.name, rollback)
			}
			if !c.autoCommit || c.txIsolation != 0 {
				t.Fatalf("%s rollback=%v: autoCommit=%v txIsolation=%d", tc.name, rollback, c.autoCommit, c.txIsolation)
			}
		}
	}
}

// TestRestoreIsolationIsBounded: Commit has no context, so a CAS that never
// answers the restore SET must not block it forever. The DSN timeout bounds
// the exchange; Commit still returns END_TRAN's result and the connection is
// retired.
func TestRestoreIsolationIsBounded(t *testing.T) {
	c, stop := isolationConn(t, cubridIsolationReadCommitted, func(level int32) []byte {
		if level == cubridIsolationReadCommitted {
			return []byte{} // never answer the restore
		}
		return nil
	}, nil, 0, 0)
	t.Cleanup(func() { stop() })
	c.timeout = 100 * time.Millisecond
	dt, err := c.BeginTx(context.Background(), driver.TxOptions{Isolation: driver.IsolationLevel(sql.LevelRepeatableRead)})
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- dt.Commit() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Commit = %v, want nil: END_TRAN succeeded", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("Commit still blocked on the restore after 5s")
	}
	if c.IsValid() {
		t.Fatalf("connection still valid after the restore timed out")
	}
}

// TestBeginTxCanceledDuringIsolationRequest: canceling BeginTx's context
// while it waits for the GET or SET reply returns the context's error, starts
// no transaction and retires the connection (a reply may still be in flight).
func TestBeginTxCanceledDuringIsolationRequest(t *testing.T) {
	for _, hang := range []byte{FuncGetDbParameter, FuncSetDbParameter} {
		c, stop := isolationConn(t, cubridIsolationReadCommitted, nil, nil, hang, 0)
		t.Cleanup(func() { stop() })
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		dt, err := c.BeginTx(ctx, driver.TxOptions{Isolation: driver.IsolationLevel(sql.LevelRepeatableRead)})
		cancel()
		if dt != nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("hang on FC%d: BeginTx = %v, %v; want context.DeadlineExceeded", hang, dt, err)
		}
		if c.IsValid() || !c.autoCommit || c.txIsolation != 0 {
			t.Fatalf("hang on FC%d: valid=%v autoCommit=%v txIsolation=%d", hang, c.IsValid(), c.autoCommit, c.txIsolation)
		}
	}
}

// TestBeginTxIsolationWithOpenTransaction: with autocommit=false, a
// statement outside a transaction leaves one open (CAS_INFO reports it).
// Setting a level then would apply to the rest of that transaction, so
// BeginTx refuses before sending anything.
func TestBeginTxIsolationWithOpenTransaction(t *testing.T) {
	sock := &writeRecordingConn{}
	c := &conn{socket: sock, autoCommit: false, defaultAutoCommit: false}
	c.casInfo[0] = 1 // IN_TRAN
	dt, err := c.BeginTx(context.Background(), driver.TxOptions{Isolation: driver.IsolationLevel(sql.LevelRepeatableRead)})
	if err == nil || dt != nil || !strings.Contains(err.Error(), "open transaction") {
		t.Fatalf("BeginTx = %v, %v; want the open-transaction error", dt, err)
	}
	if sock.writes != 0 {
		t.Fatalf("BeginTx wrote %d requests", sock.writes)
	}
	// A default-level transaction is still allowed.
	if dt, err := c.BeginTx(context.Background(), driver.TxOptions{}); err != nil || dt == nil {
		t.Fatalf("default BeginTx = %v, %v", dt, err)
	}
}

// TestIsolationReappliedAfterReconnect: if the CAS is released between
// BeginTx and the transaction's first statement, the driver reconnects; the
// new session starts at the server's default level, so the requested level
// is set again on it before the statement is sent.
func TestIsolationReappliedAfterReconnect(t *testing.T) {
	f := newFakeCAS(t)
	f.dropAfterSetSession = 1
	dc, err := (&Driver{}).Open(f.dsn())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	c := dc.(*conn)
	defer func() { _ = c.Close() }()

	dt, err := c.BeginTx(context.Background(), driver.TxOptions{Isolation: driver.IsolationLevel(sql.LevelRepeatableRead)})
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	if _, err := c.ExecContext(context.Background(), "INSERT INTO t VALUES (1)", nil); err != nil {
		t.Fatalf("INSERT: %v", err)
	}
	if err := dt.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	var s1, s2 []string
	for _, e := range f.entries() {
		switch {
		case strings.HasPrefix(e, "s1 "):
			s1 = append(s1, e)
		case strings.HasPrefix(e, "s2 "):
			s2 = append(s2, e)
		}
	}
	for _, e := range s1 {
		if strings.Contains(e, "INSERT") {
			t.Fatalf("the first session received %q", e)
		}
	}
	// The level is set again before the INSERT, and the previous level is
	// restored on the same new session after END_TRAN (FC1).
	want := []string{
		"s2 SET_DB_PARAMETER 5",
		"s2 PREPARE_AND_EXECUTE SAVEPOINT cubrid_go_insert",
		"s2 CLOSE_REQ SAVEPOINT cubrid_go_insert",
		"s2 PREPARE_AND_EXECUTE INSERT INTO t VALUES (1)",
		"s2 GET_GENERATED_KEYS INSERT INTO t VALUES (1)",
		"s2 CLOSE_REQ INSERT INTO t VALUES (1)",
		"s2 FC1",
		"s2 SET_DB_PARAMETER 4",
	}
	if !reflect.DeepEqual(s2, want) {
		t.Fatalf("second session log = %q\nwant %q", s2, want)
	}
}

// TestIsolationReapplyFailureStopsStatement: if setting the level again on
// the new session fails, the statement is not sent, it returns an error and
// the connection is retired, rather than running at the server default.
func TestIsolationReapplyFailureStopsStatement(t *testing.T) {
	f := newFakeCAS(t)
	f.dropAfterSetSession = 1
	f.setErrorSession = 2
	dc, err := (&Driver{}).Open(f.dsn())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	c := dc.(*conn)
	defer func() { _ = c.Close() }()

	if _, err := c.BeginTx(context.Background(), driver.TxOptions{Isolation: driver.IsolationLevel(sql.LevelRepeatableRead)}); err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	_, err = c.ExecContext(context.Background(), "INSERT INTO t VALUES (1)", nil)
	if err == nil || !strings.Contains(err.Error(), "isolation level again after a reconnect") || errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("INSERT = %v; want the re-apply error, not driver.ErrBadConn", err)
	}
	if c.IsValid() {
		t.Fatalf("connection still valid after a failed re-apply")
	}
	for _, e := range f.entries() {
		if strings.Contains(e, "INSERT") {
			t.Fatalf("the INSERT was sent: %q", e)
		}
	}

}

// TestBeginTxIsolationIntegration checks against a live server that the
// honored levels behave as named and that the session level is restored:
// inside the transaction a row is read, another session updates and commits
// it, and the row is read again.
func TestBeginTxIsolationIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db := openIntegrationDB(t)
	tbl := newOwnedTable(t, db, "iso", "id INT PRIMARY KEY, v INT")
	if _, err := db.Exec("INSERT INTO " + tbl + " VALUES (1, 0)"); err != nil {
		t.Fatalf("INSERT: %v", err)
	}
	ctx := context.Background()
	pinned, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("Conn: %v", err)
	}
	defer pinned.Close()
	other, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("Conn: %v", err)
	}
	defer other.Close()

	sessionLevel := func() int32 {
		var level int32
		if err := pinned.Raw(func(dc any) error {
			c := dc.(*conn)
			c.mu.Lock()
			defer c.mu.Unlock()
			resp, err := c.sendAndRecv(writeGetDbParameter(dbParamIsolationLevel, c.casInfo))
			if err != nil {
				return err
			}
			level, err = parseGetDbParameter(resp)
			return err
		}); err != nil {
			t.Fatalf("GET_DB_PARAMETER: %v", err)
		}
		return level
	}
	// rereadChanged reports whether a second read in one transaction at
	// level sees a concurrent committed update.
	n := 0
	rereadChanged := func(level sql.IsolationLevel) bool {
		tx, err := pinned.BeginTx(ctx, &sql.TxOptions{Isolation: level})
		if err != nil {
			t.Fatalf("BeginTx(%v): %v", level, err)
		}
		// Ends the transaction if an assertion fails before Commit, so
		// closing the pinned connection does not wait for it.
		defer func() { _ = tx.Rollback() }()
		var before, after int
		if err := tx.QueryRow("SELECT v FROM " + tbl + " WHERE id = 1").Scan(&before); err != nil {
			t.Fatalf("first read: %v", err)
		}
		n++
		if _, err := other.ExecContext(ctx, "UPDATE "+tbl+" SET v = ? WHERE id = 1", n); err != nil {
			t.Fatalf("concurrent UPDATE: %v", err)
		}
		if err := tx.QueryRow("SELECT v FROM " + tbl + " WHERE id = 1").Scan(&after); err != nil {
			t.Fatalf("second read: %v", err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatalf("Commit: %v", err)
		}
		return before != after
	}

	if got := sessionLevel(); got != cubridIsolationReadCommitted {
		t.Fatalf("server default level = %d, want %d (read committed)", got, cubridIsolationReadCommitted)
	}
	if !rereadChanged(sql.LevelDefault) {
		t.Fatalf("default level: second read did not see the committed update")
	}
	if !rereadChanged(sql.LevelReadCommitted) {
		t.Fatalf("read committed: second read did not see the committed update")
	}
	if rereadChanged(sql.LevelRepeatableRead) {
		t.Fatalf("repeatable read: second read saw the concurrent update")
	}
	if got := sessionLevel(); got != cubridIsolationReadCommitted {
		t.Fatalf("level after the repeatable read transaction = %d, want it restored to %d", got, cubridIsolationReadCommitted)
	}
	if !rereadChanged(sql.LevelDefault) {
		t.Fatalf("default level after repeatable read: second read did not see the committed update")
	}
	for _, opts := range []*sql.TxOptions{{Isolation: sql.LevelSerializable}, {ReadOnly: true}} {
		if tx, err := pinned.BeginTx(ctx, opts); err == nil {
			_ = tx.Rollback()
			t.Fatalf("BeginTx(%+v) succeeded, want an error", opts)
		}
	}
}
