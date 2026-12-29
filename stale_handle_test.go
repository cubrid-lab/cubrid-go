package cubrid

import (
	"bytes"
	"context"
	"crypto/tls"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeCAS is a broker on a TCP listener. Every accepted connection is a new
// CAS session that numbers its prepared handles from 1, as a CUBRID broker
// does after a restart, so a handle number from an earlier session names a
// different statement on a later one. Each session logs the requests that
// name a handle as "s<session> <REQUEST> <sql of the handle>".
type fakeCAS struct {
	t    *testing.T
	l    net.Listener
	mu   sync.Mutex
	open []net.Conn
	log  []string
	// rowsTotal is the total tuple count a SELECT reply (PREPARE_AND_EXECUTE,
	// or EXECUTE of a prepared SELECT) reports alongside its single inline row.
	rowsTotal int32
	// dropAfterInsert makes a session close its socket right after it
	// answers an INSERT, as a CAS restart between two requests does. It
	// applies to every session the fake serves, not only the first.
	dropAfterInsert bool
	// answerFetch makes a session answer FETCH with one more row instead of
	// closing its socket.
	answerFetch bool
	// beforeReply, when set, runs on the session's goroutine after a request
	// has been read and before its reply is written, so it may read from nc
	// to observe what the client sends while that reply is outstanding. If it
	// returns false, the session is closed without replying.
	beforeReply func(fc byte, nc net.Conn) bool
	// distinctHandles makes session s number its handles from s*1000+1
	// instead of 1, so a handle sent to a session that did not issue it is
	// always logged as an unknown handle.
	distinctHandles bool
	// rewrite, when set, replaces the framed reply the session is about to
	// write for a request with function code fc; fc is 0 for the
	// OpenDatabase reply. Tests use it to send malformed replies.
	rewrite func(fc byte, reply []byte) []byte
	// autoCommits records the autocommit flag of each PREPARE_AND_EXECUTE
	// request, in order.
	autoCommits []bool
	// isolation is the level GET_DB_PARAMETER reports (0 means read
	// committed, 4). SET_DB_PARAMETER does not change it.
	isolation int32
	// dropAfterSetSession makes that session (numbered from 1) close its
	// socket right after it answers SET_DB_PARAMETER, as a CAS released by
	// the broker between two requests does.
	dropAfterSetSession int
	// setErrorSession makes that session reject SET_DB_PARAMETER.
	setErrorSession int
	// tracksTransactions makes a session report an open transaction after a
	// statement without the autocommit flag, until END_TRAN, as a CAS does. If
	// the session ends first, it logs that its work is lost.
	tracksTransactions bool
	// executeBodies records the body (after the function code) of every
	// EXECUTE request, in order, so tests can check the bound values.
	executeBodies [][]byte
	// replay, when set, answers with a recorded session instead of the
	// hand-built replies below; see replay_test.go.
	replay *sessionReplay
	// tls, set with setTLS, makes this a broker with SSL=ON: it refuses a
	// plain client hello and serves each session over TLS. Without it, the
	// broker refuses a TLS hello, as one with SSL=OFF does.
	tls *tls.Config
}

func newFakeCAS(t *testing.T) *fakeCAS {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	f := &fakeCAS{t: t, l: l, rowsTotal: 1}
	t.Cleanup(func() {
		_ = l.Close()
		f.restart()
	})
	go func() {
		for session := 1; ; session++ {
			nc, err := l.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.open = append(f.open, nc)
			f.mu.Unlock()
			go f.serve(session, nc)
		}
	}()
	return f
}

func (f *fakeCAS) setTLS(config *tls.Config) {
	f.mu.Lock()
	f.tls = config
	f.mu.Unlock()
}

func (f *fakeCAS) tlsConfig() *tls.Config {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tls
}

func (f *fakeCAS) port() int { return f.l.Addr().(*net.TCPAddr).Port }

// restart closes every open session, as `cubrid broker restart` does.
func (f *fakeCAS) restart() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, nc := range f.open {
		_ = nc.Close()
	}
	f.open = nil
}

func (f *fakeCAS) record(entry string) {
	f.mu.Lock()
	f.log = append(f.log, entry)
	f.mu.Unlock()
}

func (f *fakeCAS) entries() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.log...)
}

// waitFor waits until the log contains entry.
func (f *fakeCAS) waitFor(entry string) {
	f.t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for _, e := range f.entries() {
			if e == entry {
				return
			}
		}
		time.Sleep(5 * time.Millisecond)
	}
	f.t.Fatalf("fake CAS never logged %q; log: %q", entry, f.entries())
}

func (f *fakeCAS) serve(session int, nc net.Conn) {
	defer func() { _ = nc.Close() }()
	hello := make([]byte, 10) // ClientInfoExchange
	if _, err := io.ReadFull(nc, hello); err != nil {
		return
	}
	if wantsTLS := bytes.HasPrefix(hello, []byte("CUBRS")); wantsTLS != (f.tlsConfig() != nil) {
		_, _ = nc.Write(brokerReply(-1103))
		return
	}
	if _, err := nc.Write([]byte{0, 0, 0, 0}); err != nil { // CAS on this socket
		return
	}
	f.serveSession(session, nc)
}

// brokerReply is the broker's 4-byte answer to the client hello.
func brokerReply(code int32) []byte {
	return binary.BigEndian.AppendUint32(nil, uint32(code))
}

// serveSession serves a CAS session on nc, starting with the TLS handshake if
// the broker uses TLS.
func (f *fakeCAS) serveSession(session int, nc net.Conn) {
	if config := f.tlsConfig(); config != nil {
		nc = tls.Server(nc, config)
	}
	if _, err := io.ReadFull(nc, make([]byte, len(WriteOpenDatabase("", "", "")))); err != nil {
		return
	}
	if f.replay != nil {
		f.replay.serve(nc)
		return
	}
	open := newPacketWriter()
	open.writeInt(0)
	broker := make([]byte, SizeBrokerInfo)
	broker[4] = ProtoVersion
	open.writeRawBytes(broker)
	open.writeInt(int32(session))
	openReply := outTranPacket(open.toBytes())
	if f.rewrite != nil {
		openReply = f.rewrite(0, openReply)
	}
	if _, err := nc.Write(openReply); err != nil {
		return
	}

	base := int32(0)
	if f.distinctHandles {
		base = int32(session) * 1000
	}
	var handles []string // handles[h-base-1] is the SQL prepared as handle h
	sqlOf := func(body []byte) string {
		h := int(int32(binary.BigEndian.Uint32(body[4:8]))) // addInt(handle)
		if i := h - int(base); i < 1 || i > len(handles) {
			return fmt.Sprintf("unknown handle %d", h)
		}
		return handles[h-int(base)-1]
	}
	name := fmt.Sprintf("s%d", session)
	inTransaction := false
	defer func() {
		if inTransaction {
			f.record(name + " ROLLED BACK")
		}
	}()
	for {
		fc, body, err := readRequest(nc)
		if err != nil {
			return
		}
		if f.tracksTransactions {
			switch fc {
			case FuncPrepareAndExecute:
				n := int(binary.BigEndian.Uint32(body[8:12]))
				inTransaction = body[12+n+2*(SizeInt+SizeByte)-1] != 1
			case FuncExecute:
				inTransaction = !executeAutoCommits(body)
			case FuncEndTran:
				inTransaction = false
			}
		}
		var reply []byte
		switch fc {
		case FuncCheckCas:
			reply = emptyCheckCasResponse()
		case FuncPrepare:
			n := int(binary.BigEndian.Uint32(body[:4]))
			query := string(body[4 : 4+n-1])
			handles = append(handles, query)
			f.record(fmt.Sprintf("%s PREPARE %s", name, query))
			var prep []byte
			if strings.HasPrefix(query, "SELECT") {
				prep = selectPrepareBody(base + int32(len(handles)))
			} else {
				prep = noColumnPrepareBody(base+int32(len(handles)), StmtUpdate)
			}
			// Report one placeholder per '?', as the CAS does; the bind
			// count follows the handle, cache lifetime and statement type.
			binary.BigEndian.PutUint32(prep[9:13], uint32(strings.Count(query, "?")))
			reply = outTranPacket(prep)
		case FuncExecute:
			query := sqlOf(body)
			f.record(fmt.Sprintf("%s EXECUTE %s", name, query))
			f.mu.Lock()
			f.executeBodies = append(f.executeBodies, append([]byte(nil), body...))
			f.mu.Unlock()
			if strings.HasPrefix(query, "SELECT") {
				reply = outTranPacket(selectExecuteBody(f.rowsTotal))
			} else {
				reply = outTranPacket(oneRowAffectedBody(StmtUpdate))
			}
		case FuncPrepareAndExecute:
			n := int(binary.BigEndian.Uint32(body[8:12])) // after addInt(arg count)
			query := string(body[12 : 12+n-1])
			handles = append(handles, query)
			f.record(fmt.Sprintf("%s PREPARE_AND_EXECUTE %s", name, query))
			// After the SQL: addByte(prepare flag), then addByte(autocommit).
			f.mu.Lock()
			f.autoCommits = append(f.autoCommits, body[12+n+2*(SizeInt+SizeByte)-1] == 1)
			f.mu.Unlock()
			if strings.HasPrefix(query, "INSERT") {
				reply = outTranPacket(append(noColumnPrepareBody(base+int32(len(handles)), StmtInsert),
					oneRowAffectedBody(StmtInsert)...))
				if f.dropAfterInsert {
					_, _ = nc.Write(reply)
					return
				}
			} else {
				reply = outTranPacket(oneRowSelectBody(base+int32(len(handles)), f.rowsTotal))
			}
		case FuncFetch:
			f.record(fmt.Sprintf("%s FETCH %s", name, sqlOf(body)))
			if !f.answerFetch {
				return
			}
			reply = outTranPacket(oneRowFetchBody())
		case FuncCloseReqHandle:
			f.record(fmt.Sprintf("%s CLOSE_REQ %s", name, sqlOf(body)))
			// A later request that names the released handle is logged as
			// such instead of with the statement's SQL.
			h := int(int32(binary.BigEndian.Uint32(body[4:8])))
			if i := h - int(base); i >= 1 && i <= len(handles) {
				handles[i-1] = fmt.Sprintf("released handle %d", h)
			}
			reply = simpleResponsePacket(0)
		case FuncGetDbVersion:
			f.record(name + " GET_DB_VERSION")
			w := newPacketWriter()
			w.writeInt(0)
			w.writeRawBytes([]byte("11.2.0.0000\x00"))
			reply = outTranPacket(w.toBytes())
		case FuncConClose:
			f.record(name + " CON_CLOSE")
			return
		case FuncGetDbParameter:
			f.record(name + " GET_DB_PARAMETER")
			level := f.isolation
			if level == 0 {
				level = cubridIsolationReadCommitted
			}
			w := newPacketWriter()
			w.writeInt(0)
			w.writeInt(level)
			reply = outTranPacket(w.toBytes())
		case FuncSetDbParameter:
			f.record(fmt.Sprintf("%s SET_DB_PARAMETER %d", name, int32(binary.BigEndian.Uint32(body[12:16]))))
			reply = outTranPacket([]byte{0, 0, 0, 0})
			if session == f.setErrorSession {
				w := newPacketWriter()
				w.writeInt(-1)
				w.writeInt(-1157)
				w.writeRawBytes([]byte("rejected\x00"))
				reply = outTranPacket(w.toBytes())
			}
			if session == f.dropAfterSetSession {
				_, _ = nc.Write(reply)
				return
			}
		default:
			f.record(fmt.Sprintf("%s FC%d", name, fc))
			reply = simpleResponsePacket(0)
		}
		if f.tracksTransactions {
			reply[SizeDataLength] = casInfoStatusOutTran
			if inTransaction {
				reply[SizeDataLength] = 1 // IN_TRAN
			}
		}
		if f.beforeReply != nil && !f.beforeReply(fc, nc) {
			return
		}
		if f.rewrite != nil {
			reply = f.rewrite(fc, reply)
		}
		if _, err := nc.Write(reply); err != nil {
			return
		}
	}
}

// readRequest reads one framed request and returns its function code and the
// bytes after it.
func readRequest(nc net.Conn) (byte, []byte, error) {
	lenBuf := make([]byte, SizeDataLength)
	if _, err := io.ReadFull(nc, lenBuf); err != nil {
		return 0, nil, err
	}
	payload := make([]byte, int(binary.BigEndian.Uint32(lenBuf))+SizeCASInfo)
	if _, err := io.ReadFull(nc, payload); err != nil {
		return 0, nil, err
	}
	if len(payload) <= SizeCASInfo {
		return 0, nil, errors.New("request has no function code")
	}
	return payload[SizeCASInfo], payload[SizeCASInfo+1:], nil
}

// outTranPacket frames body with an OUT_TRAN CAS_INFO, as the CAS replies
// after an autocommitted request, so the next request probes with CHECK_CAS.
func outTranPacket(body []byte) []byte {
	var casInfo [SizeCASInfo]byte
	return append(buildProtocolHeader(len(body), casInfo), body...)
}

// oneRowSelectBody is a PREPARE_AND_EXECUTE reply body for a one-INTEGER-column
// SELECT that reports total rows and carries only the first one inline.
func oneRowSelectBody(handle, total int32) []byte {
	return append(selectPrepareBody(handle), selectExecuteBody(total)...)
}

// noColumnPrepareBody is the PREPARE part of a reply for a statement of type
// stmtType that has no result columns.
func noColumnPrepareBody(handle int32, stmtType byte) []byte {
	w := newPacketWriter()
	w.writeInt(handle)
	w.writeInt(0) // result cache lifetime
	w.writeByte(stmtType)
	w.writeInt(0) // bind count
	w.writeByte(0)
	w.writeInt(0) // column count
	return w.toBytes()
}

// oneRowAffectedBody is the EXECUTE part of a reply for a statement of type
// stmtType that affected one row.
func oneRowAffectedBody(stmtType byte) []byte {
	w := newPacketWriter()
	w.writeInt(1) // total tuple count
	w.writeByte(0)
	w.writeInt(1) // result-info count
	w.writeByte(stmtType)
	w.writeInt(1) // affected rows
	w.writeRawBytes(make([]byte, SizeOID))
	w.writeInt(0)
	w.writeInt(0)
	w.writeByte(0) // includes_column_info
	w.writeInt(0)  // shard_id
	return w.toBytes()
}

// selectPrepareBody is the PREPARE part of a reply for a one-INTEGER-column
// SELECT.
func selectPrepareBody(handle int32) []byte {
	w := newPacketWriter()
	w.writeInt(handle)
	w.writeInt(0) // result cache lifetime
	w.writeByte(StmtSelect)
	w.writeInt(0) // bind count
	w.writeByte(0)
	w.writeInt(1) // column count
	w.writeByte(TypeInt)
	w.writeShort(0)
	w.writeInt(0)
	w.writeNullTermString("v")
	w.writeNullTermString("")
	w.writeNullTermString("")
	w.writeByte(1)
	w.writeNullTermString("")
	for i := 0; i < 7; i++ {
		w.writeByte(0)
	}
	return w.toBytes()
}

// selectExecuteBody is the EXECUTE part of a reply for the SELECT of
// selectPrepareBody: it reports total rows and carries only the first inline.
func selectExecuteBody(total int32) []byte {
	w := newPacketWriter()
	w.writeInt(total) // total tuple count
	w.writeByte(0)
	w.writeInt(0) // result-info count
	w.writeByte(0)
	w.writeInt(0) // shard_id
	w.writeInt(0) // fetch_code
	w.writeInt(1) // tuple count in this packet
	w.writeInt(0) // row index
	w.writeRawBytes(make([]byte, SizeOID))
	w.writeInt(4)
	w.writeInt(7)
	return w.toBytes()
}

func (f *fakeCAS) dsn() string {
	return fmt.Sprintf("cubrid://dba:@127.0.0.1:%d/testdb?timeout=2s", f.port())
}

// sessionLog returns the log entries of one session.
func sessionLog(entries []string, session string) []string {
	var out []string
	for _, e := range entries {
		if strings.HasPrefix(e, session+" ") {
			out = append(out, e)
		}
	}
	return out
}

// TestStalePreparedStmtIsNotSentOnNewSession reproduces issue #40 at the
// driver level: after the broker restarts, the connection reconnects, the new
// session prepares DELETE as handle 1, and the statement prepared earlier as
// handle 1 is executed again. The driver must return driver.ErrBadConn without
// sending EXECUTE, and must not CLOSE_REQ the old handle on the new session.
func TestStalePreparedStmtIsNotSentOnNewSession(t *testing.T) {
	f := newFakeCAS(t)
	dc, err := (&Driver{}).Open(f.dsn())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	c := dc.(*conn)

	prepared, err := c.Prepare("UPDATE t SET v = 'OLD'")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	old := prepared.(*stmt)
	if _, err := old.Exec(nil); err != nil {
		t.Fatalf("first Exec: %v", err)
	}

	f.restart()
	del, err := c.Prepare("DELETE FROM t")
	if err != nil {
		t.Fatalf("Prepare after broker restart: %v", err)
	}

	if _, err := old.Exec(nil); !errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("Exec of a statement from the earlier session: got %v, want driver.ErrBadConn", err)
	}
	if err := old.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := del.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("conn Close: %v", err)
	}
	f.waitFor("s2 CON_CLOSE")

	got := sessionLog(f.entries(), "s2")
	want := []string{"s2 PREPARE DELETE FROM t", "s2 CLOSE_REQ DELETE FROM t", "s2 CON_CLOSE"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("new session received %q, want %q", got, want)
	}
}

// TestStaleResultSetIsNotFetchedOnNewSession verifies that a result set whose
// server cursor belongs to an earlier physical session neither FETCHes nor
// CLOSE_REQs that handle on the new session.
func TestStaleResultSetIsNotFetchedOnNewSession(t *testing.T) {
	f := newFakeCAS(t)
	f.rowsTotal = 2
	dc, err := (&Driver{}).Open(f.dsn())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	c := dc.(*conn)

	r, err := c.QueryContext(context.Background(), "SELECT v FROM t", nil)
	if err != nil {
		t.Fatalf("QueryContext: %v", err)
	}
	dest := make([]driver.Value, 1)
	if err := r.Next(dest); err != nil {
		t.Fatalf("first Next: %v", err)
	}

	f.restart()
	err = r.Next(dest)
	var opErr *OperationalError
	if !errors.As(err, &opErr) {
		t.Fatalf("Next after reconnect: got %v, want an OperationalError", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("rows Close: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("conn Close: %v", err)
	}
	f.waitFor("s2 CON_CLOSE")

	if got := sessionLog(f.entries(), "s2"); len(got) != 1 {
		t.Fatalf("new session received %q, want only CON_CLOSE", got)
	}
}

// TestDBStmtReprepareAfterBrokerRestart verifies the database/sql behavior:
// a *sql.Stmt whose handle is from an earlier session is transparently
// prepared again on a fresh connection and runs its own statement, never the
// statement the new session prepared under the same handle number.
func TestDBStmtReprepareAfterBrokerRestart(t *testing.T) {
	f := newFakeCAS(t)
	db, err := sql.Open("cubrid", f.dsn())
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)

	old, err := db.Prepare("UPDATE t SET v = 'OLD'")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	defer func() { _ = old.Close() }()
	if _, err := old.Exec(); err != nil {
		t.Fatalf("first Exec: %v", err)
	}

	f.restart()
	del, err := db.Prepare("DELETE FROM t")
	if err != nil {
		t.Fatalf("Prepare after broker restart: %v", err)
	}
	defer func() { _ = del.Close() }()

	res, err := old.Exec()
	if err != nil {
		t.Fatalf("Exec after broker restart: %v", err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("RowsAffected = %d, want 1", n)
	}

	var executed []string
	for _, e := range f.entries() {
		if strings.Contains(e, " EXECUTE ") {
			executed = append(executed, e)
		}
	}
	want := []string{"s1 EXECUTE UPDATE t SET v = 'OLD'", "s3 EXECUTE UPDATE t SET v = 'OLD'"}
	if strings.Join(executed, "\n") != strings.Join(want, "\n") {
		t.Fatalf("executed %q, want %q", executed, want)
	}
}

// TestStalePreparedQueryIsNotSentOnNewSession covers the no-argument
// stmt.Query path: a prepared statement's handle names a statement on the
// session that prepared it, and after a reconnect the new session may use the
// same number for another statement. Query must return driver.ErrBadConn, so
// database/sql prepares the statement again, and must not send EXECUTE on the
// new session (#43).
func TestStalePreparedQueryIsNotSentOnNewSession(t *testing.T) {
	f := newFakeCAS(t)
	dc, err := (&Driver{}).Open(f.dsn())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	c := dc.(*conn)

	prepared, err := c.Prepare("UPDATE t SET v = 'OLD'")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	old := prepared.(*stmt)

	f.restart()
	del, err := c.Prepare("DELETE FROM t")
	if err != nil {
		t.Fatalf("Prepare after broker restart: %v", err)
	}

	if _, err := old.Query(nil); !errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("Query of a statement from the earlier session: got %v, want driver.ErrBadConn", err)
	}
	if err := old.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := del.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("conn Close: %v", err)
	}
	f.waitFor("s2 CON_CLOSE")

	got := sessionLog(f.entries(), "s2")
	want := []string{"s2 PREPARE DELETE FROM t", "s2 CLOSE_REQ DELETE FROM t", "s2 CON_CLOSE"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("new session received %q, want %q", got, want)
	}
}

// TestStalePreparedRowsAreNotFetchedOnNewSession covers rows returned by a
// no-argument prepared stmt.Query. Their server cursor exists only on the
// session that executed the statement. After a reconnect, Next must not FETCH
// that handle on the new session, where the same number names another
// statement (#43). Close sends nothing for these rows whatever the
// generation, because the handle belongs to the prepared statement
// (closeHandle is false), so FETCH is the only request here that depends on
// the generation check; the CLOSE_REQ assertion pins that ownership rule.
func TestStalePreparedRowsAreNotFetchedOnNewSession(t *testing.T) {
	f := newFakeCAS(t)
	f.rowsTotal = 2
	dc, err := (&Driver{}).Open(f.dsn())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	c := dc.(*conn)

	prepared, err := c.Prepare("SELECT v FROM t")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	r, err := prepared.(*stmt).Query(nil)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	dest := make([]driver.Value, 1)
	if err := r.Next(dest); err != nil {
		t.Fatalf("first Next: %v", err)
	}

	f.restart()
	del, err := c.Prepare("DELETE FROM t")
	if err != nil {
		t.Fatalf("Prepare after broker restart: %v", err)
	}

	err = r.Next(dest)
	var opErr *OperationalError
	if !errors.As(err, &opErr) {
		t.Fatalf("Next after reconnect: got %v, want an OperationalError", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("rows Close: %v", err)
	}
	if err := del.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("conn Close: %v", err)
	}
	f.waitFor("s2 CON_CLOSE")

	got := sessionLog(f.entries(), "s2")
	want := []string{"s2 PREPARE DELETE FROM t", "s2 CLOSE_REQ DELETE FROM t", "s2 CON_CLOSE"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("new session received %q, want %q", got, want)
	}
}

// TestExecDropsInsertHandleWhenLastInsertIDReconnects covers ExecContext when
// the CAS goes away between the INSERT and the lookup of its key, so the driver
// reconnects. The INSERT's handle belongs to the earlier session and must be
// dropped: sending CLOSE_REQ for it on the new session could close a live
// statement that has the same number there (#43). The new session does not know
// the key either, so LastInsertId is an error.
func TestExecDropsInsertHandleWhenLastInsertIDReconnects(t *testing.T) {
	f := newFakeCAS(t)
	f.dropAfterInsert = true
	dc, err := (&Driver{}).Open(f.dsn())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	c := dc.(*conn)

	res, err := c.ExecContext(context.Background(), "INSERT INTO t (v) VALUES (1)", nil)
	if err != nil {
		t.Fatalf("ExecContext: %v", err)
	}
	if id, err := res.LastInsertId(); !errors.Is(err, errKeySessionLost) {
		t.Errorf("LastInsertId = %d, %v; want an error", id, err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("conn Close: %v", err)
	}
	f.waitFor("s2 CON_CLOSE")

	if got := sessionLog(f.entries(), "s1"); len(got) != 1 || got[0] != "s1 PREPARE_AND_EXECUTE INSERT INTO t (v) VALUES (1)" {
		t.Fatalf("first session received %q, want only the INSERT", got)
	}
	got := sessionLog(f.entries(), "s2")
	want := []string{"s2 CON_CLOSE"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("new session received %q, want %q", got, want)
	}
}
