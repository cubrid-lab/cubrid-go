package cubrid

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// callServer answers one session like CUBRID 11.4 does for a CALL: the reply
// to EXECUTE announces one row without carrying it, the transaction stays open
// until that row is fetched, and only then does the CAS commit.
type callServer struct {
	stmtType  byte
	bindCount int32
	// staysOpen keeps the transaction open after the FETCH as well.
	staysOpen bool
	// drop closes the socket instead of answering this function code.
	drop byte
	// stall leaves this function code unanswered.
	stall byte
	// refuseFetch answers FETCH with an error, inside the open transaction.
	refuseFetch bool
	emptyFetch  bool // FETCH answers with no row, and the transaction stays open
	// batchCommitted answers like a text whose later statement made the CAS
	// commit: the reply to EXECUTE reports no open transaction, and a FETCH is
	// refused and opens a new one.
	batchCommitted bool
	// batchRolledBack answers like "CALL ...; ROLLBACK": the reply to EXECUTE
	// lists both statements and still reports an open transaction.
	batchRolledBack bool
	// endTranCode is the result code of END_TRAN.
	endTranCode int32

	requests []byte
	done     chan struct{}
}

func (s *callServer) serve(nc net.Conn) {
	defer close(s.done)
	defer func() { _ = nc.Close() }()
	prepare := newPacketWriter()
	prepare.writeInt(1) // handle
	prepare.writeInt(0)
	prepare.writeByte(s.stmtType)
	prepare.writeInt(s.bindCount)
	prepare.writeByte(0)
	prepare.writeInt(1) // column count
	prepare.writeByte(TypeNull)
	prepare.writeShort(0)
	prepare.writeInt(0)
	for i := 0; i < 3; i++ {
		prepare.writeNullTermString("")
	}
	prepare.writeByte(1)
	prepare.writeNullTermString("")
	prepare.writeRawBytes(make([]byte, 7))

	execute := newPacketWriter()
	execute.writeInt(1) // total tuple count
	execute.writeByte(0)
	var infos []byte
	if s.batchRolledBack {
		infos = []byte{s.stmtType, StmtRollbackWork}
	}
	execute.writeInt(int32(len(infos))) // result-info count
	for _, stmtType := range infos {
		execute.writeByte(stmtType)
		execute.writeRawBytes(make([]byte, minResultInfoSize-SizeByte))
	}
	execute.writeByte(0)
	execute.writeInt(0) // shard_id

	fetch := newPacketWriter()
	fetch.writeInt(0)
	fetch.writeInt(1) // tuple count
	fetch.writeInt(1)
	fetch.writeRawBytes(make([]byte, SizeOID))
	fetch.writeInt(SizeByte + SizeInt)
	fetch.writeByte(TypeInt)
	fetch.writeInt(42)

	simple := func(code int32) []byte {
		w := newPacketWriter()
		w.writeInt(code)
		if code < 0 {
			w.writeInt(-1)
			w.writeNullTermString("refused")
		}
		return w.toBytes()
	}
	for {
		fc, _, err := readRequest(nc)
		if err != nil {
			return
		}
		s.requests = append(s.requests, fc)
		if fc == s.drop {
			return
		}
		if fc == s.stall {
			continue
		}
		var reply []byte
		switch fc {
		case FuncPrepare:
			reply = outTranPacket(prepare.toBytes())
		case FuncPrepareAndExecute:
			reply = activePacket(append(append([]byte{}, prepare.toBytes()...), execute.toBytes()...))
			if s.batchCommitted {
				reply = outTranPacket(append(append([]byte{}, prepare.toBytes()...), execute.toBytes()...))
			}
		case FuncExecute:
			reply = activePacket(execute.toBytes())
			if s.batchCommitted {
				reply = outTranPacket(execute.toBytes())
			}
		case FuncFetch:
			reply = outTranPacket(fetch.toBytes())
			if s.staysOpen {
				reply = activePacket(fetch.toBytes())
			}
			if s.refuseFetch || s.batchCommitted {
				reply = activePacket(simple(-1))
			}
			if s.emptyFetch {
				reply = activePacket(make([]byte, 2*SizeInt)) // code 0, no rows
			}
		case FuncEndTran:
			reply = outTranPacket(simple(s.endTranCode))
		case FuncCheckCas:
			reply = emptyCheckCasResponse()
		default: // CLOSE_REQ, CON_CLOSE
			reply = outTranPacket(simple(0))
		}
		if _, err := nc.Write(reply); err != nil {
			return
		}
	}
}

func startCall(t *testing.T, s *callServer, autoCommit bool) *conn {
	t.Helper()
	if s.stmtType == 0 {
		s.stmtType = StmtCall
	}
	client, server := net.Pipe()
	s.done = make(chan struct{})
	go s.serve(server)
	c := &conn{socket: client, autoCommit: autoCommit, defaultAutoCommit: autoCommit, protoVer: ProtoVersion}
	c.casInfo[0] = 1 // no probe before the first request
	t.Cleanup(func() { _ = client.Close(); <-s.done })
	return c
}

// sent closes the client and returns the requests that matter here.
func (s *callServer) sent(c *conn) []byte {
	_ = c.socket.Close()
	<-s.done
	var out []byte
	for _, fc := range s.requests {
		if fc != FuncCheckCas {
			out = append(out, fc)
		}
	}
	return out
}

func TestExecCallFetchesItsValueSoTheServerCommits(t *testing.T) {
	for _, stmtType := range []byte{StmtCall, StmtCallSP, StmtEvaluate} {
		s := &callServer{stmtType: stmtType}
		c := startCall(t, s, true)
		if _, err := c.ExecContext(context.Background(), "CALL p()", nil); err != nil {
			t.Fatalf("type %d: Exec: %v", stmtType, err)
		}
		if got, want := s.sent(c), []byte{FuncPrepareAndExecute, FuncFetch, FuncCloseReqHandle}; !reflect.DeepEqual(got, want) {
			t.Errorf("type %d: requests %v, want %v", stmtType, got, want)
		}
	}
}

func TestQueryCallReturnsItsValue(t *testing.T) {
	read := func(t *testing.T, r driver.Rows, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("Query: %v", err)
		}
		dest := make([]driver.Value, 1)
		if err := r.Next(dest); err != nil || dest[0] != int64(42) {
			t.Fatalf("Next = %v, %v; want 42", dest[0], err)
		}
		if err := r.Next(dest); err == nil {
			t.Fatal("a CALL returned more than one row")
		}
		_ = r.Close()
	}
	t.Run("direct", func(t *testing.T) {
		c := startCall(t, &callServer{}, true)
		r, err := c.QueryContext(context.Background(), "CALL f()", nil)
		read(t, r, err)
	})
	t.Run("prepared twice", func(t *testing.T) {
		c := startCall(t, &callServer{}, true)
		st, err := c.Prepare("CALL f()")
		if err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 2; i++ {
			r, err := st.(*stmt).Query(nil)
			read(t, r, err)
		}
	})
}

func TestCallCommitsOnlyWithAutocommit(t *testing.T) {
	for _, autoCommit := range []bool{true, false} {
		s := &callServer{staysOpen: true}
		c := startCall(t, s, autoCommit)
		if _, err := c.ExecContext(context.Background(), "CALL p()", nil); err != nil {
			t.Fatalf("Exec: %v", err)
		}
		committed := strings.Contains(string(s.sent(c)), string([]byte{FuncEndTran}))
		if committed != autoCommit {
			t.Errorf("autocommit %v: END_TRAN sent = %v", autoCommit, committed)
		}
	}
}

// A failure after the CALL ran must reach the caller, must not look like a
// request that was never sent, and must not be repeated.
func TestCallFailureAfterItRanIsReportedOnce(t *testing.T) {
	for name, s := range map[string]*callServer{
		"lost FETCH reply":  {drop: FuncFetch},
		"lost COMMIT reply": {staysOpen: true, drop: FuncEndTran},
		"refused COMMIT":    {staysOpen: true, endTranCode: -1},
		"refused FETCH":     {refuseFetch: true},
	} {
		t.Run(name, func(t *testing.T) {
			c := startCall(t, s, true)
			_, err := c.ExecContext(context.Background(), "CALL p()", nil)
			if err == nil || errors.Is(err, driver.ErrBadConn) || !strings.Contains(err.Error(), "CALL ran") {
				t.Fatalf("Exec error = %v; want an error that says the CALL ran, not ErrBadConn", err)
			}
			if c.IsValid() {
				t.Error("the connection may still hold an open transaction and must be retired")
			}
			if n := strings.Count(string(s.sent(c)), string([]byte{FuncPrepareAndExecute})); n != 1 {
				t.Errorf("CALL sent %d times", n)
			}
		})
	}
}

// In "EVALUATE 1; INSERT ..." the CAS commits everything while it executes the
// text. The driver must not send a FETCH then: the CAS would refuse it, and an
// error from Exec could make the caller run committed work a second time.
func TestCallInCommittedBatch(t *testing.T) {
	const batch = "CALL p(); INSERT INTO t VALUES (1)"
	t.Run("Exec succeeds", func(t *testing.T) {
		s := &callServer{batchCommitted: true}
		c := startCall(t, s, true)
		if _, err := c.ExecContext(context.Background(), batch, nil); err != nil {
			t.Fatalf("Exec: %v; the batch is committed", err)
		}
		if !c.IsValid() {
			t.Error("the connection has no open transaction and must stay usable")
		}
		if got, want := s.sent(c), []byte{FuncPrepareAndExecute, FuncCloseReqHandle}; !reflect.DeepEqual(got, want) {
			t.Errorf("requests %v, want %v", got, want)
		}
	})
	query := func(c *conn) (driver.Rows, error) { return c.QueryContext(context.Background(), batch, nil) }
	prepared := func(c *conn) (driver.Rows, error) {
		// Prepare refuses batch. It lets this text through, because the session
		// may read the backslash as an escape and the text as one statement.
		st, err := c.Prepare(`CALL p('a\'); INSERT INTO t VALUES (1) -- ')`)
		if err != nil {
			return nil, err
		}
		return st.(*stmt).Query(nil)
	}
	for name, run := range map[string]func(*conn) (driver.Rows, error){"Query": query, "prepared Query": prepared} {
		t.Run(name+" reports the missing value", func(t *testing.T) {
			s := &callServer{batchCommitted: true}
			c := startCall(t, s, true)
			r, err := run(c)
			if err != nil {
				t.Fatalf("Query: %v; the batch is committed", err)
			}
			err = r.Next(make([]driver.Value, 1))
			if err == nil || errors.Is(err, io.EOF) || errors.Is(err, driver.ErrBadConn) ||
				!strings.Contains(err.Error(), "is committed") {
				t.Errorf("Next error = %v; want one that says the work is committed", err)
			}
			if err := r.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
			if !c.IsValid() {
				t.Error("the connection must stay usable")
			}
			if strings.Contains(string(s.sent(c)), string([]byte{FuncFetch})) {
				t.Error("a FETCH was sent after the batch was committed")
			}
		})
	}
}

// In "CALL ...; ROLLBACK" the CAS closes the result of the CALL and still
// reports an open transaction. A FETCH could then read the result of a later
// statement of the text, as the fetch reply of callServer stands for here.
func TestCallInRolledBackBatch(t *testing.T) {
	const batch = "CALL p(); ROLLBACK"
	for _, autoCommit := range []bool{true, false} {
		t.Run("autocommit "+strconv.FormatBool(autoCommit), func(t *testing.T) {
			s := &callServer{batchRolledBack: true}
			c := startCall(t, s, autoCommit)
			if _, err := c.ExecContext(context.Background(), batch, nil); err != nil {
				t.Fatalf("Exec: %v; the server ran the text", err)
			}
			if !c.IsValid() {
				t.Error("the connection must stay usable")
			}
			want := []byte{FuncPrepareAndExecute, FuncEndTran, FuncCloseReqHandle}
			if !autoCommit {
				want = []byte{FuncPrepareAndExecute, FuncCloseReqHandle}
			}
			if got := s.sent(c); !reflect.DeepEqual(got, want) {
				t.Errorf("requests %v, want %v", got, want)
			}

			c = startCall(t, &callServer{batchRolledBack: true}, autoCommit)
			r, err := c.QueryContext(context.Background(), batch, nil)
			if err != nil {
				t.Fatalf("Query: %v; the server ran the text", err)
			}
			if err := r.Next(make([]driver.Value, 1)); !errors.Is(err, errCallValueClosed) {
				t.Errorf("Next error = %v; want errCallValueClosed", err)
			}
		})
	}
}

// An announced value that never comes must not pass for a CALL without a value.
// The work of the CALL is committed all the same.
func TestCallWithoutItsAnnouncedValueIsAnError(t *testing.T) {
	s := &callServer{emptyFetch: true}
	c := startCall(t, s, true)
	_, err := c.QueryContext(context.Background(), "CALL f()", nil)
	if err == nil || errors.Is(err, driver.ErrBadConn) || !strings.Contains(err.Error(), "CALL ran") {
		t.Fatalf("Query error = %v; want an error that says the CALL ran", err)
	}
	if !c.IsValid() {
		t.Error("nothing is open on the connection, so it can be reused")
	}
	want := []byte{FuncPrepareAndExecute, FuncFetch, FuncEndTran, FuncCloseReqHandle}
	if got := s.sent(c); !reflect.DeepEqual(got, want) {
		t.Errorf("requests %v, want %v", got, want)
	}
}

// The error of a CALL whose context ends during the added request says that the
// CALL ran and still matches the context's error, on every execution path.
func TestCallInterruptedAfterItRan(t *testing.T) {
	arg := []driver.NamedValue{}
	paths := map[string]func(*conn, context.Context) error{
		"direct": func(c *conn, ctx context.Context) error {
			_, err := c.ExecContext(ctx, "CALL p()", arg)
			return err
		},
		"direct query": func(c *conn, ctx context.Context) error {
			_, err := c.QueryContext(ctx, "CALL p()", arg)
			return err
		},
		"prepared": func(c *conn, ctx context.Context) error {
			st, err := c.Prepare("CALL p()")
			if err != nil {
				return err
			}
			_, err = st.(*stmt).ExecContext(ctx, arg)
			return err
		},
	}
	for name, run := range paths {
		t.Run(name, func(t *testing.T) {
			c := startCall(t, &callServer{stall: FuncFetch}, true)
			ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
			defer cancel()
			err := run(c, ctx)
			if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "CALL ran") {
				t.Fatalf("error = %v; want one that says the CALL ran and wraps the context's error", err)
			}
			if c.IsValid() {
				t.Error("a connection with a reply outstanding must be retired")
			}
		})
	}
}

// Without a context deadline the DSN readTimeout bounds the added requests.
func TestCallObeysReadTimeout(t *testing.T) {
	for name, s := range map[string]*callServer{
		"FETCH":  {stall: FuncFetch},
		"COMMIT": {staysOpen: true, stall: FuncEndTran},
	} {
		t.Run(name, func(t *testing.T) {
			c := startCall(t, s, true)
			c.readTimeout = 50 * time.Millisecond
			start := time.Now()
			_, err := c.ExecContext(context.Background(), "CALL p()", nil)
			if err == nil || errors.Is(err, driver.ErrBadConn) || !strings.Contains(err.Error(), "CALL ran") {
				t.Fatalf("Exec error = %v; want an error that says the CALL ran", err)
			}
			if waited := time.Since(start); waited > 5*time.Second {
				t.Errorf("Exec waited %v", waited)
			}
		})
	}
}

// The handle of a CALL that failed is released before its error is returned. If
// the CAS does not answer that, the error must still arrive.
func TestCallErrorDoesNotWaitForItsCleanup(t *testing.T) {
	for name, args := range map[string][]driver.NamedValue{
		"direct": nil,
		"bound":  {{Ordinal: 1, Value: int64(1)}},
	} {
		t.Run(name, func(t *testing.T) {
			c := startCall(t, &callServer{emptyFetch: true, bindCount: int32(len(args)), stall: FuncCloseReqHandle}, true)
			c.readTimeout = 50 * time.Millisecond
			watchdog := time.AfterFunc(5*time.Second, func() { _ = c.socket.Close() })
			_, err := c.QueryContext(context.Background(), "CALL f()", args)
			if !watchdog.Stop() {
				t.Error("Query waited for the reply to CLOSE_REQ")
			}
			if err == nil || !strings.Contains(err.Error(), "0 of 1 announced rows") {
				t.Fatalf("Query error = %v; want the one about the missing value", err)
			}
			if c.IsValid() {
				t.Error("a connection with a reply outstanding must be retired")
			}
		})
	}
}

// TestCallIntegration checks on a live server that CALL and EVALUATE return
// their value, and that the work of a CALL is committed with autocommit on and
// rolled back with its transaction. add_user is a built-in method, so the test
// needs no stored procedure support on the server.
func TestCallIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	var n int64
	if err := db.QueryRow("EVALUATE 1 + 2").Scan(&n); err != nil || n != 3 {
		t.Fatalf("EVALUATE 1 + 2 = %d, %v", n, err)
	}
	if err := db.QueryRow("EVALUATE ? + 2", int64(5)).Scan(&n); err != nil || n != 7 {
		t.Fatalf("EVALUATE ? + 2 = %d, %v", n, err)
	}

	user := strings.ToUpper(newLiveTableName(t, "call")) // 29 characters; user names have at most 31
	exists := func() bool {
		var count int
		if err := db.QueryRow("SELECT COUNT(*) FROM db_user WHERE name = ?", user).Scan(&count); err != nil {
			t.Fatalf("db_user: %v", err)
		}
		return count == 1
	}
	const add = "CALL add_user(?, '') ON CLASS db_user"
	for name, call := range map[string]func(one *sql.DB) error{
		"direct": func(one *sql.DB) error {
			_, err := one.Exec("CALL add_user('" + user + "', '') ON CLASS db_user")
			return err
		},
		"bound": func(one *sql.DB) error {
			_, err := one.Exec(add, user)
			return err
		},
		"prepared": func(one *sql.DB) error {
			st, err := one.Prepare(add)
			if err != nil {
				return err
			}
			defer func() { _ = st.Close() }()
			_, err = st.Exec(user)
			return err
		},
		"query": func(one *sql.DB) error {
			r, err := one.Query(add, user)
			if err != nil {
				return err
			}
			return r.Close()
		},
	} {
		t.Run(name, func(t *testing.T) {
			one := openIntegrationDB(t)
			if err := call(one); err != nil {
				t.Fatalf("CALL: %v", err)
			}
			if err := one.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
			if !exists() {
				t.Fatal("the work of the CALL was lost when the connection closed")
			}
			if _, err := db.Exec("DROP USER " + user); err != nil {
				t.Fatalf("DROP USER: %v", err)
			}
		})
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(add, user); err != nil {
		t.Fatalf("CALL in a transaction: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if exists() {
		t.Error("a rolled back CALL was committed")
	}
}

// TestCallBatchIntegration runs texts that start with a CALL or EVALUATE and
// hold more statements. With autocommit on, a later write makes the server
// commit the whole text before it replies. Exec must then succeed, because an
// error would invite the caller to run the committed work again.
func TestCallBatchIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	table := newOwnedTable(t, db, "callbatch", "id INT PRIMARY KEY")
	committed := func(t *testing.T, id int) bool {
		t.Helper()
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE id = ?", id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 1
	}
	insert := func(id int) string { return "INSERT INTO " + table + " VALUES (" + strconv.Itoa(id) + ")" }
	user := strings.ToUpper(newLiveTableName(t, "call"))

	for i, batch := range []string{
		"EVALUATE 1; " + insert(1),
		"EVALUATE 1; " + insert(2) + "; SELECT 5",
		"CALL add_user('" + user + "', '') ON CLASS db_user; " + insert(3),
	} {
		one := openIntegrationDB(t)
		if _, err := one.Exec(batch); err != nil {
			t.Errorf("Exec(%q): %v", batch, err)
		}
		if err := one.Close(); err != nil {
			t.Fatal(err)
		}
		if !committed(t, i+1) {
			t.Errorf("the work of %q was not committed", batch)
		}
	}
	if _, err := db.Exec("DROP USER " + user); err != nil {
		t.Errorf("the user added by the CALL: %v", err)
	}

	// The value is gone, but the text ran once and the error says so.
	var v int64
	err := db.QueryRow("EVALUATE 7; " + insert(4)).Scan(&v)
	if err == nil || !strings.Contains(err.Error(), "is committed") {
		t.Errorf("QueryRow error = %v; want one that says the work is committed", err)
	}
	if !committed(t, 4) {
		t.Error("the work of the query was not committed")
	}
	// The CAS keeps the result open when the text ends with a SELECT.
	if err := db.QueryRow("EVALUATE 7; " + insert(5) + "; SELECT 5").Scan(&v); err != nil || v != 7 {
		t.Errorf("value = %d, %v; want 7", v, err)
	}
	if !committed(t, 5) {
		t.Error("the work of the query was not committed")
	}

	// A ROLLBACK in the text undoes what comes before it, and only that.
	undone := "EVALUATE 7; " + insert(8) + "; ROLLBACK"
	for _, text := range []string{undone, undone + "; " + insert(9), undone + "; " + insert(10) + "; SELECT 5"} {
		if _, err := db.Exec(text); err != nil {
			t.Errorf("Exec(%q): %v", text, err)
		}
	}
	if committed(t, 8) || !committed(t, 9) || !committed(t, 10) {
		t.Error("want the INSERT before the ROLLBACK undone and the ones after it committed")
	}
	err = db.QueryRow("EVALUATE 7; ROLLBACK; SELECT 5").Scan(&v)
	if !errors.Is(err, errCallValueClosed) {
		t.Errorf("value = %d, %v; want errCallValueClosed", v, err)
	}

	// A failing statement fails the text; nothing claims that it is committed.
	_, err = db.Exec("EVALUATE 1; " + insert(6) + "; " + insert(1))
	var integrity *IntegrityError
	if !errors.As(err, &integrity) {
		t.Errorf("duplicate key error = %v; want an IntegrityError", err)
	}
	if committed(t, 6) {
		t.Error("the text failed, but its first INSERT is committed")
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRow("EVALUATE 7; " + insert(7)).Scan(&v); err != nil || v != 7 {
		t.Errorf("value in a transaction = %d, %v; want 7", v, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if committed(t, 7) {
		t.Error("the rolled back INSERT was committed")
	}
}
