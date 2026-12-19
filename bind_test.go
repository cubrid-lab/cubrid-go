package cubrid

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"testing"
	"time"
)

// casArgs splits a request body (after the function code) into its
// length-prefixed CAS arguments.
func casArgs(t *testing.T, body []byte) [][]byte {
	t.Helper()
	var out [][]byte
	for len(body) > 0 {
		if len(body) < SizeInt {
			t.Fatalf("truncated argument length in %x", body)
		}
		n := int(binary.BigEndian.Uint32(body[:SizeInt]))
		body = body[SizeInt:]
		if n > len(body) {
			t.Fatalf("argument of %d bytes but only %d left", n, len(body))
		}
		out = append(out, body[:n])
		body = body[n:]
	}
	return out
}

// boundArg is one bound value of an EXECUTE request: its CCI type code and
// its value bytes.
type boundArg struct {
	typ   byte
	value []byte
}

// executeBinds returns the bound values of an EXECUTE request body: every
// argument after the ten fixed ones, in (type, value) pairs.
func executeBinds(t *testing.T, body []byte) []boundArg {
	t.Helper()
	args := casArgs(t, body)
	if len(args) < 10 || (len(args)-10)%2 != 0 {
		t.Fatalf("EXECUTE has %d arguments; want 10 fixed ones and (type, value) pairs", len(args))
	}
	var out []boundArg
	for i := 10; i < len(args); i += 2 {
		if len(args[i]) != 1 {
			t.Fatalf("bind type argument %d has %d bytes, want 1", (i-10)/2+1, len(args[i]))
		}
		out = append(out, boundArg{typ: args[i][0], value: args[i+1]})
	}
	return out
}

func be64(v uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, v)
	return b
}

// TestBindValueEncoding pins the bytes each database/sql value type is bound
// as. TestBindWireProbeIntegration checks the same encodings against a real
// CUBRID server.
func TestBindValueEncoding(t *testing.T) {
	ts := time.Date(2024, 2, 29, 13, 14, 15, 678_900_000, time.FixedZone("KST", 9*3600))
	cases := []struct {
		name  string
		arg   driver.Value
		typ   byte
		value []byte
	}{
		{"nil", nil, TypeNull, []byte{}},
		{"true", true, TypeShort, []byte{0, 1}},
		{"false", false, TypeShort, []byte{0, 0}},
		{"int64 max", int64(math.MaxInt64), TypeBigInt, be64(math.MaxInt64)},
		{"int64 min", int64(math.MinInt64), TypeBigInt, be64(1 << 63)},
		{"float64", 0.1, TypeDouble, be64(math.Float64bits(0.1))},
		{"negative zero", math.Copysign(0, -1), TypeDouble, be64(1 << 63)},
		{"string with quote, backslash and NUL", "it's \\ a\x00b", TypeString, []byte("it's \\ a\x00b\x00")},
		{"empty string", "", TypeString, []byte{0}},
		{"bytes", []byte{0, 1, 0xff}, TypeVarBit, []byte{0, 1, 0xff}},
		{"empty bytes", []byte{}, TypeString, []byte{0}},
		{"nil bytes", []byte(nil), TypeString, []byte{0}},
		// 13:14:15.678 in UTC+9 is 04:14:15.678 UTC; sub-millisecond digits drop.
		{"time", ts, TypeDatetime, []byte{0x07, 0xe8, 0, 2, 0, 29, 0, 4, 0, 14, 0, 15, 0x02, 0xa6}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			enc, err := encodeBindArgs([]driver.Value{tc.arg})
			if err != nil {
				t.Fatalf("encodeBindArgs: %v", err)
			}
			args := casArgs(t, enc)
			if len(args) != 2 || len(args[0]) != 1 {
				t.Fatalf("encoded as %d arguments %x, want a type and a value", len(args), enc)
			}
			if args[0][0] != tc.typ || !bytes.Equal(args[1], tc.value) {
				t.Fatalf("bound as type %d value %x, want type %d value %x", args[0][0], args[1], tc.typ, tc.value)
			}
		})
	}
}

// TestBindValueRejectsUnverifiedValues verifies that a value without a
// verified encoding is an error before anything is encoded, never a
// stringified or wrapped value.
func TestBindValueRejectsUnverifiedValues(t *testing.T) {
	for name, arg := range map[string]driver.Value{
		"NaN":                 math.NaN(),
		"+Inf":                math.Inf(1),
		"-Inf":                math.Inf(-1),
		"year 0":              time.Date(0, 12, 31, 0, 0, 0, 0, time.UTC),
		"year 10000":          time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC),
		"year wrapping int16": time.Date(67536, 1, 1, 0, 0, 0, 0, time.UTC),
		"int":                 7,
		"uint64":              uint64(7),
		"struct":              struct{}{},
	} {
		t.Run(name, func(t *testing.T) {
			if enc, err := encodeBindArgs([]driver.Value{int64(1), arg}); err == nil {
				t.Fatalf("encoded %#v as %x, want an error", arg, enc)
			} else if !strings.Contains(err.Error(), "parameter 2") {
				t.Fatalf("error %q does not name parameter 2", err)
			}
			if req := WriteExecute(1, StmtUpdate, []driver.Value{arg}, true, [SizeCASInfo]byte{}); req != nil {
				t.Fatalf("WriteExecute returned a packet for %#v", arg)
			}
		})
	}
}

// TestWriteExecuteLayout verifies the EXECUTE argument list the CAS reads:
// ten fixed arguments, the parameter modes NULL, then one (type, value) pair
// per bound value.
func TestWriteExecuteLayout(t *testing.T) {
	req := WriteExecute(7, StmtSelect, []driver.Value{int64(5), "x"}, true, [SizeCASInfo]byte{})
	if req == nil {
		t.Fatal("WriteExecute returned nil")
	}
	if req[SizeDataLength+SizeCASInfo] != FuncExecute {
		t.Fatalf("function code %d, want %d", req[SizeDataLength+SizeCASInfo], FuncExecute)
	}
	body := req[SizeDataLength+SizeCASInfo+1:]
	args := casArgs(t, body)
	if len(args) != 14 {
		t.Fatalf("EXECUTE has %d arguments, want 14", len(args))
	}
	if h := binary.BigEndian.Uint32(args[0]); h != 7 {
		t.Fatalf("query handle %d, want 7", h)
	}
	if len(args[4]) != 0 {
		t.Fatalf("parameter modes %x, want NULL", args[4])
	}
	if !bytes.Equal(args[5], []byte{1}) || !bytes.Equal(args[6], []byte{1}) || !bytes.Equal(args[7], []byte{1}) {
		t.Fatalf("fetch/autocommit/forward-only flags %x %x %x, want 1 1 1", args[5], args[6], args[7])
	}
	binds := executeBinds(t, body)
	if len(binds) != 2 || binds[0].typ != TypeBigInt || binds[1].typ != TypeString {
		t.Fatalf("binds %+v, want BIGINT then STRING", binds)
	}
	if noArgs := casArgs(t, WriteExecute(7, StmtUpdate, nil, false, [SizeCASInfo]byte{})[SizeDataLength+SizeCASInfo+1:]); len(noArgs) != 10 {
		t.Fatalf("EXECUTE without arguments has %d arguments, want 10", len(noArgs))
	}
}

// TestRowCellWithTwoByteTypeCode verifies the decoding of a cell of a column
// whose type the server reports only per value (such as SELECT ?): CUBRID
// 11.4 sends such a CHAR value with the two-byte type code 0x83 0x01.
func TestRowCellWithTwoByteTypeCode(t *testing.T) {
	w := newPacketWriter()
	w.writeInt(1) // row index
	w.writeRawBytes(make([]byte, SizeOID))
	w.writeInt(6)
	w.writeRawBytes([]byte{0x83, TypeChar, 'a', 'b', 'c', 0})
	w.writeInt(9)
	w.writeRawBytes([]byte{TypeBigInt, 0, 0, 0, 0, 0, 0, 0, 41})
	cols := []ColumnMetaData{{ColumnType: TypeNull}, {ColumnType: TypeNull}}
	reader := newPacketReader(w.toBytes())
	rows := parseRowData(reader, 1, cols, StmtSelect)
	if reader.err != nil {
		t.Fatalf("parseRowData: %v", reader.err)
	}
	if got := rows[0]; got[0] != "abc" || got[1] != int64(41) {
		t.Fatalf("row %#v, want [abc 41]", got)
	}

	// A cell too short for its two-byte type code is malformed.
	w = newPacketWriter()
	w.writeInt(1)
	w.writeRawBytes(make([]byte, SizeOID))
	w.writeInt(1)
	w.writeRawBytes([]byte{0x83, TypeChar})
	reader = newPacketReader(w.toBytes())
	parseRowData(reader, 1, cols[:1], StmtSelect)
	if !errors.Is(reader.err, errMalformedReply) {
		t.Fatalf("parseRowData of a truncated type code: err %v, want errMalformedReply", reader.err)
	}
}

// TestPreparedExecReusesHandleWithBoundValues is the #110 regression: a
// statement prepared once and executed with arguments sends EXECUTE on its
// prepared handle each time, with the values bound next to the unchanged
// SQL, instead of a new PREPARE_AND_EXECUTE of interpolated SQL text.
func TestPreparedExecReusesHandleWithBoundValues(t *testing.T) {
	f := newFakeCAS(t)
	db, err := sql.Open("cubrid", f.dsn())
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)

	st, err := db.Prepare("UPDATE t SET v = ? WHERE k = ?")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	for _, v := range []string{"it's", `C:\x`, "plain"} {
		if _, err := st.Exec(v, int64(7)); err != nil {
			t.Fatalf("Exec(%q): %v", v, err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	want := []string{
		"s1 PREPARE UPDATE t SET v = ? WHERE k = ?",
		"s1 EXECUTE UPDATE t SET v = ? WHERE k = ?",
		"s1 EXECUTE UPDATE t SET v = ? WHERE k = ?",
		"s1 EXECUTE UPDATE t SET v = ? WHERE k = ?",
		"s1 CLOSE_REQ UPDATE t SET v = ? WHERE k = ?",
	}
	if got := f.entries(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests %q, want %q (no PREPARE_AND_EXECUTE, no escaping probe)", got, want)
	}
	f.mu.Lock()
	bodies := f.executeBodies
	f.mu.Unlock()
	for i, v := range []string{"it's", `C:\x`, "plain"} {
		binds := executeBinds(t, bodies[i])
		if len(binds) != 2 || binds[0].typ != TypeString || string(binds[0].value) != v+"\x00" ||
			binds[1].typ != TypeBigInt || !bytes.Equal(binds[1].value, be64(7)) {
			t.Fatalf("execution %d bound %+v, want STRING %q and BIGINT 7", i+1, binds, v)
		}
	}
}

// TestPreparedQueryReusesHandleWithBoundValues covers stmt.Query: repeated
// queries with arguments EXECUTE the prepared handle, and the rows fetch
// with it.
func TestPreparedQueryReusesHandleWithBoundValues(t *testing.T) {
	f := newFakeCAS(t)
	db, err := sql.Open("cubrid", f.dsn())
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)

	st, err := db.Prepare("SELECT v FROM t WHERE k = ?")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	defer func() { _ = st.Close() }()
	for i := int64(1); i <= 2; i++ {
		var v int
		if err := st.QueryRow(i).Scan(&v); err != nil {
			t.Fatalf("QueryRow(%d): %v", i, err)
		}
		if v != 7 {
			t.Fatalf("QueryRow(%d) = %d, want 7", i, v)
		}
	}
	want := []string{
		"s1 PREPARE SELECT v FROM t WHERE k = ?",
		"s1 EXECUTE SELECT v FROM t WHERE k = ?",
		"s1 EXECUTE SELECT v FROM t WHERE k = ?",
	}
	if got := f.entries(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests %q, want %q", got, want)
	}
}

// TestPreparedExecRejectsBeforeSending verifies that an argument count that
// differs from the placeholders, or an argument without a verified encoding,
// fails before EXECUTE is sent, and that the connection stays usable.
func TestPreparedExecRejectsBeforeSending(t *testing.T) {
	f := newFakeCAS(t)
	dc, err := (&Driver{}).Open(f.dsn())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	c := dc.(*conn)
	defer func() { _ = c.Close() }()
	prepared, err := c.Prepare("UPDATE t SET v = ?")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	s := prepared.(*stmt)
	if s.NumInput() != 1 {
		t.Fatalf("NumInput = %d, want 1", s.NumInput())
	}

	for name, args := range map[string][]driver.Value{
		"no arguments":  nil,
		"two arguments": {int64(1), int64(2)},
		"NaN":           {math.NaN()},
		"unsupported":   {struct{}{}},
	} {
		if _, err := s.Exec(args); err == nil || errors.Is(err, driver.ErrBadConn) {
			t.Fatalf("Exec with %s: err %v, want a non-retryable error", name, err)
		}
		if _, err := s.Query(args); err == nil || errors.Is(err, driver.ErrBadConn) {
			t.Fatalf("Query with %s: err %v, want a non-retryable error", name, err)
		}
	}
	if _, err := s.Exec([]driver.Value{int64(1)}); err != nil {
		t.Fatalf("Exec after rejected calls: %v", err)
	}
	executes := 0
	for _, e := range f.entries() {
		if strings.Contains(e, " EXECUTE ") {
			executes++
		}
	}
	if executes != 1 {
		t.Fatalf("server saw %d EXECUTE requests, want only the valid one; log %q", executes, f.entries())
	}
}

// stmtPoolingReply is the CAS's CAS_ER_STMT_POOLING reply (error indicator
// -1, the old-numbered code -1024), as CUBRID 11.4 sends it to this driver
// when a pooled statement's plan is no longer valid.
func stmtPoolingReply(indicator int32) []byte {
	w := newPacketWriter()
	w.writeInt(indicator)
	w.writeInt(casErStmtPoolingLegacy)
	w.writeByte(0)
	return outTranPacket(w.toBytes())
}

// TestPreparedExecReprepareOnStmtPooling verifies the server-side stale
// handle case: when the CAS answers EXECUTE with CAS_ER_STMT_POOLING, it did
// not run the statement, so the driver releases the handle, prepares the SQL
// again and executes it once more. A second refusal is returned, not retried
// again.
func TestPreparedExecReprepareOnStmtPooling(t *testing.T) {
	for _, refusals := range []int{1, 2} {
		f := newFakeCAS(t)
		executes := 0
		f.rewrite = func(fc byte, reply []byte) []byte {
			if fc != FuncExecute {
				return reply
			}
			executes++
			if executes <= refusals {
				return stmtPoolingReply(casErrorIndicator)
			}
			return reply
		}
		dc, err := (&Driver{}).Open(f.dsn())
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		c := dc.(*conn)
		prepared, err := c.Prepare("UPDATE t SET v = ?")
		if err != nil {
			t.Fatalf("Prepare: %v", err)
		}
		_, err = prepared.(*stmt).Exec([]driver.Value{"x"})
		if refusals == 1 && err != nil {
			t.Fatalf("Exec after one refusal: %v", err)
		}
		if refusals == 2 && (err == nil || errors.Is(err, driver.ErrBadConn)) {
			t.Fatalf("Exec after two refusals: err %v, want the CAS error", err)
		}
		_ = c.Close()
		f.waitFor("s1 CON_CLOSE")
		want := []string{
			"s1 PREPARE UPDATE t SET v = ?",
			"s1 EXECUTE UPDATE t SET v = ?",
			"s1 CLOSE_REQ UPDATE t SET v = ?",
			"s1 PREPARE UPDATE t SET v = ?",
			"s1 EXECUTE UPDATE t SET v = ?",
			"s1 CON_CLOSE",
		}
		if got := f.entries(); strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("%d refusals: requests %q, want %q", refusals, got, want)
		}
	}
}

// TestPreparedExecNoRetryOnDatabaseErrorWithPoolingCode verifies that a
// database error that happens to carry the same number (error indicator -2)
// is returned as is: only the CAS's own refusal shows the statement did not
// run.
func TestPreparedExecNoRetryOnDatabaseErrorWithPoolingCode(t *testing.T) {
	f := newFakeCAS(t)
	f.rewrite = func(fc byte, reply []byte) []byte {
		if fc == FuncExecute {
			return stmtPoolingReply(-2)
		}
		return reply
	}
	dc, err := (&Driver{}).Open(f.dsn())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	c := dc.(*conn)
	defer func() { _ = c.Close() }()
	prepared, err := c.Prepare("UPDATE t SET v = ?")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if _, err := prepared.(*stmt).Exec([]driver.Value{"x"}); err == nil {
		t.Fatal("Exec: want the database error")
	}
	executes := 0
	for _, e := range f.entries() {
		if strings.Contains(e, " EXECUTE ") || strings.Contains(e, " PREPARE ") {
			executes++
		}
	}
	if executes != 2 {
		t.Fatalf("log %q, want one PREPARE and one EXECUTE", f.entries())
	}
}

// TestPreparedQueryWithArgsWhileRowsOpenUsesOwnHandle covers re-executing a
// statement with arguments while rows from it still fetch with its handle:
// EXECUTE on that handle would replace their cursor, and
// PREPARE_AND_EXECUTE cannot carry bound values, so the new execution is
// prepared as a handle of its own, which its rows release on Close.
func TestPreparedQueryWithArgsWhileRowsOpenUsesOwnHandle(t *testing.T) {
	f := newFakeCAS(t)
	f.rowsTotal = 2
	f.answerFetch = true
	db, err := sql.Open("cubrid", f.dsn())
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	cn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("Conn: %v", err)
	}
	defer func() { _ = cn.Close() }()

	st, err := cn.PrepareContext(ctx, "SELECT v FROM t WHERE k = ?")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	first, err := st.Query(int64(1))
	if err != nil {
		t.Fatalf("first Query: %v", err)
	}
	// Close the rows before the pinned connection is released, even if the test
	// stops early. The explicit Close calls below stay, because the expected
	// request order depends on when each result set is closed.
	defer func() { _ = first.Close() }()
	if !first.Next() {
		t.Fatalf("first rows: %v", first.Err())
	}
	second, err := st.Query(int64(2))
	if err != nil {
		t.Fatalf("second Query: %v", err)
	}
	defer func() { _ = second.Close() }()
	for second.Next() {
	}
	if err := second.Err(); err != nil {
		t.Fatalf("second rows: %v", err)
	}
	_ = second.Close()
	for first.Next() {
	}
	if err := first.Err(); err != nil {
		t.Fatalf("first rows: %v", err)
	}
	_ = first.Close()
	_ = st.Close()

	want := []string{
		"s1 PREPARE SELECT v FROM t WHERE k = ?",
		"s1 EXECUTE SELECT v FROM t WHERE k = ?",
		"s1 PREPARE SELECT v FROM t WHERE k = ?",
		"s1 EXECUTE SELECT v FROM t WHERE k = ?",
		"s1 FETCH SELECT v FROM t WHERE k = ?",
		"s1 CLOSE_REQ SELECT v FROM t WHERE k = ?",
		"s1 FETCH SELECT v FROM t WHERE k = ?",
		"s1 CLOSE_REQ SELECT v FROM t WHERE k = ?",
	}
	if got := f.entries(); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("requests %q, want %q", got, want)
	}
	f.mu.Lock()
	bodies := f.executeBodies
	f.mu.Unlock()
	if h1, h2 := binary.BigEndian.Uint32(bodies[0][4:8]), binary.BigEndian.Uint32(bodies[1][4:8]); h1 == h2 {
		t.Fatalf("both executions used handle %d, want a handle of its own for the second", h1)
	}
}

// TestPreparedStmtAfterFailedReprepareDoesNotAdoptNewSession covers a
// statement whose automatic re-prepare failed: it is left without a handle.
// If the broker restarts before the next call, the connection reconnects, and
// that call must not prepare the statement on the new session. The statement
// belongs to the session that prepared it, so the call returns
// driver.ErrBadConn and sends nothing for it, as for any other statement from
// an earlier session.
func TestPreparedStmtAfterFailedReprepareDoesNotAdoptNewSession(t *testing.T) {
	f := newFakeCAS(t)
	prepares := 0
	f.rewrite = func(fc byte, reply []byte) []byte {
		switch fc {
		case FuncExecute:
			// The server no longer has a valid plan: the driver re-prepares.
			return stmtPoolingReply(casErrorIndicator)
		case FuncPrepare:
			prepares++
			if prepares == 2 { // the re-prepare fails with a database error
				return stmtPoolingReply(-2)
			}
		}
		return reply
	}
	dc, err := (&Driver{}).Open(f.dsn())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	c := dc.(*conn)
	defer func() { _ = c.Close() }()
	prepared, err := c.Prepare("UPDATE t SET v = ?")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	st := prepared.(*stmt)
	if _, err := st.Exec([]driver.Value{"x"}); err == nil || errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("Exec with a failing re-prepare: got %v, want the database error", err)
	}

	f.restart() // the next call finds the session gone and reconnects

	if _, err := st.Exec([]driver.Value{"x"}); !errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("Exec after the session was replaced: got %v, want driver.ErrBadConn", err)
	}
	if got := sessionLog(f.entries(), "s2"); len(got) != 0 {
		t.Fatalf("the new session received %q for a statement of the earlier session", got)
	}
}

// TestPreparedQueryWithArgsWhileRowsOpenSucceedsAfterReconnect pins the one
// case in which a call on a statement from an earlier session does not return
// driver.ErrBadConn: the call has arguments and rows from the statement are
// still open. It prepares a temporary handle of its own, so it never sends
// the statement's old handle, and it runs on whichever session the
// connection has when it prepares. The earlier rows lost their server cursor
// with the old session and are only closed.
func TestPreparedQueryWithArgsWhileRowsOpenSucceedsAfterReconnect(t *testing.T) {
	f := newFakeCAS(t)
	f.rowsTotal = 2
	f.answerFetch = true
	db, err := sql.Open("cubrid", f.dsn())
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	cn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("Conn: %v", err)
	}
	defer func() { _ = cn.Close() }()

	st, err := cn.PrepareContext(ctx, "SELECT v FROM t WHERE k = ?")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	first, err := st.Query(int64(1))
	if err != nil {
		t.Fatalf("first Query: %v", err)
	}
	defer func() { _ = first.Close() }()
	if !first.Next() {
		t.Fatalf("first rows: %v", first.Err())
	}

	f.restart() // the broker restarts while the first rows are still open

	second, err := st.Query(int64(2))
	if err != nil {
		t.Fatalf("Query with arguments while rows are open after a reconnect: got %v, want success", err)
	}
	defer func() { _ = second.Close() }()
	if !second.Next() {
		t.Fatalf("second rows: %v", second.Err())
	}

	got := sessionLog(f.entries(), "s2")
	want := []string{
		"s2 PREPARE SELECT v FROM t WHERE k = ?",
		"s2 EXECUTE SELECT v FROM t WHERE k = ?",
	}
	if len(got) < len(want) || strings.Join(got[:len(want)], "\n") != strings.Join(want, "\n") {
		t.Fatalf("new session received %q, want it to start with %q", got, want)
	}
}
