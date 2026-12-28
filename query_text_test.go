package cubrid

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"
)

// textServer answers like CUBRID does for a query with several statements and
// autocommit on: the transaction stays open until an END_TRAN. The first
// statement is a SELECT of two rows.
type textServer struct {
	// inline is how many of the two rows the reply to the query carries. FETCH
	// sends one more.
	inline int
	// committed answers the query like a text that the CAS has committed.
	committed bool
	// single answers like a text with one statement.
	single bool
	// set makes the column a SET, whose values the driver cannot return.
	set bool
	// fail says what happens to END_TRAN: "refuse", "drop" or "stall".
	fail string

	requests []byte
	done     chan struct{}
}

func (s *textServer) serve(nc net.Conn) {
	defer close(s.done)
	defer func() { _ = nc.Close() }()
	row := func(w *PacketWriter, n int) {
		w.writeInt(int32(n))
		w.writeRawBytes(make([]byte, SizeOID))
		w.writeInt(4)
		w.writeInt(int32(n))
	}
	simple := func(code int32) []byte {
		w := newPacketWriter()
		w.writeInt(code)
		if code < 0 {
			w.writeInt(-1)
			w.writeNullTermString("refused")
		}
		return w.toBytes()
	}
	open := false
	for {
		fc, _, err := readRequest(nc)
		if err != nil {
			return
		}
		s.requests = append(s.requests, fc)
		var body []byte
		switch fc {
		case FuncPrepareAndExecute:
			open = !s.committed
			w := newPacketWriter()
			w.writeInt(1) // handle
			columns := columnInfoBlock("v")[1:]
			if s.set {
				columns[bytes.IndexByte(columns, TypeInt)] = TypeSet
			}
			w.writeRawBytes(columns)
			w.writeInt(2) // total tuple count
			w.writeByte(0)
			infos := []byte{StmtSelect, StmtInsert}
			if s.single {
				infos = infos[:1]
			}
			w.writeInt(int32(len(infos)))
			for _, stmtType := range infos {
				w.writeByte(stmtType)
				w.writeRawBytes(make([]byte, minResultInfoSize-SizeByte))
			}
			w.writeByte(0) // no column info
			w.writeInt(0)  // shard_id
			w.writeInt(0)  // fetch code
			w.writeInt(int32(s.inline))
			for i := 1; i <= s.inline; i++ {
				row(w, i)
			}
			body = w.toBytes()
		case FuncFetch:
			w := newPacketWriter()
			w.writeInt(0)
			w.writeInt(1)
			row(w, 2)
			body = w.toBytes()
		case FuncEndTran:
			switch s.fail {
			case "drop":
				return
			case "stall":
				continue
			case "refuse":
				body = simple(-1)
			default:
				open = false
				body = simple(0)
			}
		case FuncCheckCas:
			body = simple(0)
		default:
			body = simple(0)
		}
		reply := outTranPacket(body)
		if open {
			reply = activePacket(body)
		}
		if _, err := nc.Write(reply); err != nil {
			return
		}
	}
}

func startText(t *testing.T, s *textServer, autoCommit bool) *conn {
	t.Helper()
	client, server := net.Pipe()
	s.done = make(chan struct{})
	go s.serve(server)
	c := &conn{socket: client, autoCommit: autoCommit, defaultAutoCommit: autoCommit, protoVer: ProtoVersion}
	c.casInfo[0] = 1 // no probe before the first request
	t.Cleanup(func() { _ = client.Close(); <-s.done })
	return c
}

// sent closes the client and returns the requests that matter here.
func (s *textServer) sent(c *conn) []byte {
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

// readText runs the query, reads at most limit rows and closes the rows. It
// returns the first error of Query, Next and Close, and where it came from.
func readText(c *conn, limit int) (n int, where string, err error) {
	r, err := c.QueryContext(context.Background(), "SELECT v FROM t; INSERT INTO t VALUES (1)", nil)
	if err != nil {
		return 0, "Query", err
	}
	dest := make([]driver.Value, 1)
	for ; n < limit; n++ {
		if err := r.Next(dest); err == io.EOF {
			break
		} else if err != nil {
			_ = r.Close()
			return n, "Next", err
		}
	}
	return n, "Close", r.Close()
}

func TestQueryTextIsCommittedWhenItsRowsAreDone(t *testing.T) {
	const (
		query    = FuncPrepareAndExecute
		fetch    = FuncFetch
		commit   = FuncEndTran
		closeReq = FuncCloseReqHandle
	)
	for _, tc := range []struct {
		name       string
		server     textServer
		autoCommit bool
		limit      int
		rows       int
		want       []byte
	}{
		{"all rows in the reply", textServer{inline: 2}, true, 9, 2, []byte{query, commit, closeReq}},
		{"last row fetched", textServer{inline: 1}, true, 9, 2, []byte{query, fetch, commit, closeReq}},
		{"closed early", textServer{inline: 1}, true, 1, 1, []byte{query, closeReq, commit}},
		{"committed by the server", textServer{inline: 2, committed: true}, true, 9, 2, []byte{query, closeReq}},
		{"one statement", textServer{inline: 1, single: true}, true, 1, 1, []byte{query, closeReq}},
		{"autocommit off", textServer{inline: 1}, false, 9, 2, []byte{query, fetch, closeReq}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := tc.server
			c := startText(t, &s, tc.autoCommit)
			n, where, err := readText(c, tc.limit)
			if err != nil || n != tc.rows {
				t.Fatalf("read %d rows, %s: %v; want %d", n, where, err, tc.rows)
			}
			if got := s.sent(c); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("requests %v, want %v", got, tc.want)
			}
		})
	}
}

// A failed COMMIT must reach the caller, must say that the statements ran, and
// must not make database/sql run them again.
func TestQueryTextReportsAFailedCommit(t *testing.T) {
	for _, tc := range []struct {
		where         string
		inline, limit int
	}{
		{"Query", 2, 9},
		{"Next", 1, 9},
		{"Close", 1, 1},
	} {
		for _, fail := range []string{"refuse", "drop", "stall"} {
			t.Run(tc.where+" "+fail, func(t *testing.T) {
				s := &textServer{inline: tc.inline, fail: fail}
				c := startText(t, s, true)
				c.readTimeout = 50 * time.Millisecond
				_, where, err := readText(c, tc.limit)
				if err == nil || where != tc.where {
					t.Fatalf("%s returned %v, want an error of %s", where, err, tc.where)
				}
				if errors.Is(err, driver.ErrBadConn) || !strings.Contains(err.Error(), "the statements ran") {
					t.Errorf("error %v", err)
				}
				if c.IsValid() {
					t.Error("the connection can be used again")
				}
				commits := 0
				for _, fc := range s.sent(c) {
					if fc == FuncEndTran {
						commits++
					}
				}
				if commits != 1 {
					t.Errorf("%d COMMITs sent, want 1", commits)
				}
			})
		}
	}
}

// If a value cannot be returned, database/sql closes the rows itself and drops
// the error of Close. If the COMMIT fails then, the caller must still learn it,
// together with the first error.
func TestQueryTextReportsAFailedCommitAfterABadValue(t *testing.T) {
	for _, fail := range []string{"", "refuse", "drop"} {
		t.Run("COMMIT "+fail, func(t *testing.T) {
			s := &textServer{inline: 1, set: true, fail: fail}
			c := startText(t, s, true)
			db := sql.OpenDB(fixedConnector{c: c})
			defer func() { _ = db.Close() }()
			rows, err := db.Query("SELECT v FROM t; INSERT INTO t VALUES (1)")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rows.Close() }()
			if rows.Next() {
				t.Fatal("a row with a SET was returned")
			}
			err = rows.Err()
			if err == nil || !strings.Contains(err.Error(), "SET values are not supported") ||
				strings.Contains(err.Error(), "the statements ran") != (fail != "") || errors.Is(err, driver.ErrBadConn) {
				t.Errorf("rows.Err() = %v", err)
			}
			if c.IsValid() != (fail == "") {
				t.Errorf("IsValid = %v", c.IsValid())
			}
			if n := bytes.Count(s.sent(c), []byte{FuncEndTran}); n != 1 {
				t.Errorf("%d COMMITs sent, want 1", n)
			}
		})
	}
}

// A connection that is lost before the COMMIT loses the work of the text, which
// Close must not hide.
func TestQueryTextReportsALostConnection(t *testing.T) {
	s := &textServer{inline: 1}
	c := startText(t, s, true)
	r, err := c.QueryContext(context.Background(), "SELECT v FROM t; INSERT INTO t VALUES (1)", nil)
	if err != nil {
		t.Fatal(err)
	}
	c.retireTransport()
	if err := r.Close(); err == nil || errors.Is(err, driver.ErrBadConn) {
		t.Errorf("Close = %v, want an error that is not ErrBadConn", err)
	}
}

// A COMMIT closes the results of the session. The caller can have other rows
// open on the same sql.Conn, and may have started a transaction there.
func TestQueryTextWaitsForOtherRowsAndTransactions(t *testing.T) {
	const text = "SELECT v FROM t; INSERT INTO t VALUES (1)"
	ctx := context.Background()
	for _, tc := range []struct{ begin, readAll bool }{{false, false}, {false, true}, {true, false}, {true, true}} {
		s := &textServer{inline: 1}
		c := startText(t, s, true)
		first, err := c.QueryContext(ctx, text, nil)
		if err != nil {
			t.Fatal(err)
		}
		second, err := c.QueryContext(ctx, text, nil)
		if err != nil {
			t.Fatal(err)
		}
		dest := make([]driver.Value, 1)
		read := func(name string, r driver.Rows) {
			t.Helper()
			for i := 0; i < 2; i++ {
				if err := r.Next(dest); err != nil {
					t.Fatalf("%+v: row %d of the %s rows: %v", tc, i+1, name, err)
				}
			}
		}
		want := []byte{FuncPrepareAndExecute, FuncPrepareAndExecute}
		if tc.readAll {
			read("second", second) // the last FETCH must not commit
			want = append(want, FuncFetch)
		}
		if err := second.Close(); err != nil {
			t.Fatal(err)
		}
		if tc.begin {
			if _, err := c.Begin(); err != nil {
				t.Fatal(err)
			}
		}
		read("first", first)
		if err := first.Close(); err != nil {
			t.Fatal(err)
		}
		want = append(want, FuncCloseReqHandle, FuncFetch)
		if !tc.begin {
			want = append(want, FuncEndTran)
		}
		want = append(want, FuncCloseReqHandle)
		if got := s.sent(c); !reflect.DeepEqual(got, want) {
			t.Errorf("%+v: requests %v, want %v", tc, got, want)
		}
	}
}

func TestIntegrationQueryTextIsCommitted(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	ctx := context.Background()
	other := openIntegrationDB(t)
	many := newOwnedTable(t, other, "textmany", "v INT")
	target := newOwnedTable(t, other, "texttarget", "v INT")
	var values strings.Builder
	for i := 0; i < 3000; i++ {
		values.WriteString(",(1)")
	}
	if _, err := other.Exec("INSERT INTO " + many + " VALUES " + values.String()[1:]); err != nil {
		t.Fatal(err)
	}
	stored := func(t *testing.T) (n int) {
		t.Helper()
		if err := other.QueryRow("SELECT COUNT(*) FROM " + target).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	insert := "INSERT INTO " + target + " VALUES (1)"
	selectMany := "SELECT v FROM " + many
	setup := func(t *testing.T) *sql.Conn {
		t.Helper()
		if _, err := other.Exec("DELETE FROM " + target); err != nil {
			t.Fatal(err)
		}
		c, err := openIntegrationDB(t).Conn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = c.Close() })
		return c
	}
	read := func(t *testing.T, rows *sql.Rows, limit, want int) {
		t.Helper()
		n := 0
		for n < limit && rows.Next() {
			n++
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil || n != want {
			t.Fatalf("%d rows, %v; want %d", n, err, want)
		}
	}

	for _, tc := range []struct {
		name, text  string
		limit, want int
	}{
		{"INSERT first", insert + "; SELECT 1", 9999, 0},
		{"one row", "SELECT 1; " + insert, 9999, 1},
		{"many rows", selectMany + "; " + insert, 9999, 3000},
		{"closed early", selectMany + "; " + insert, 5, 5},
		{"many rows, SELECT last", selectMany + "; " + insert + "; SELECT 1", 9999, 3000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, err := setup(t).QueryContext(ctx, tc.text)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = rows.Close() }()
			read(t, rows, tc.limit, tc.want)
			if n := stored(t); n != 1 {
				t.Errorf("another session sees %d rows, want 1", n)
			}
		})
	}

	t.Run("other rows open", func(t *testing.T) {
		c := setup(t)
		outer, err := c.QueryContext(ctx, selectMany)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = outer.Close() }()
		if err := c.QueryRowContext(ctx, "SELECT 1; "+insert).Scan(new(int)); err != nil {
			t.Fatal(err)
		}
		read(t, outer, 9999, 3000)
		if n := stored(t); n != 1 {
			t.Errorf("another session sees %d rows, want 1", n)
		}
	})

	t.Run("prepared, with its rows open", func(t *testing.T) {
		stmt, err := setup(t).PrepareContext(ctx, selectMany+"; "+insert)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = stmt.Close() }()
		first, err := stmt.Query()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = first.Close() }()
		second, err := stmt.Query()
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = second.Close() }()
		read(t, second, 5, 5)
		read(t, first, 9999, 3000)
		_ = stmt.Close()
		// The prepared handle runs only the first statement of the text; the
		// second query has a handle of its own and runs both.
		if n := stored(t); n != 1 {
			t.Errorf("another session sees %d rows, want 1", n)
		}
	})

	t.Run("transaction", func(t *testing.T) {
		tx, err := setup(t).BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback() }()
		rows, err := tx.Query(selectMany + "; " + insert)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = rows.Close() }()
		read(t, rows, 9999, 3000)
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
		if n := stored(t); n != 0 {
			t.Errorf("%d rows after the rollback, want 0", n)
		}
	})
}
