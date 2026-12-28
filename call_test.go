package cubrid

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"
)

// callServer answers one session like CUBRID 11.4 does for a CALL: the reply
// to EXECUTE announces one row without carrying it, the transaction stays open
// until that row is fetched, and only then does the CAS commit.
type callServer struct {
	stmtType byte
	// staysOpen keeps the transaction open after the FETCH as well.
	staysOpen bool
	// drop closes the socket instead of answering this function code.
	drop byte
	// stall leaves this function code unanswered.
	stall byte
	// refuseFetch answers FETCH with an error, inside the open transaction.
	refuseFetch bool
	emptyFetch  bool // FETCH answers with no row, and the transaction stays open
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
	prepare.writeInt(0) // bind count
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
	execute.writeInt(0) // result-info count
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
		case FuncExecute:
			reply = activePacket(execute.toBytes())
		case FuncFetch:
			reply = outTranPacket(fetch.toBytes())
			if s.staysOpen {
				reply = activePacket(fetch.toBytes())
			}
			if s.refuseFetch {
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
