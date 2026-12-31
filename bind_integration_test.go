package cubrid

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/hex"
	"errors"
	"math"
	"os"
	"strings"
	"testing"
	"time"
)

// openIntegrationConn opens one driver connection to the live test database,
// for tests that send hand-built CAS requests.
func openIntegrationConn(t *testing.T) *conn {
	t.Helper()
	dsn := os.Getenv("CUBRID_GO_TEST_DSN")
	if dsn == "" {
		dsn = defaultIntegrationDSN
	}
	dc, err := (&Driver{}).Open(dsn)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = dc.Close() })
	return dc.(*conn)
}

// settleSession returns when the server process of c has stayed the same after a
// statement. The server ends a process that uses too much memory ("CAS MEMORY
// USAGE ... HAS EXCEEDED MAX SIZE" in its log) when a statement has ended, and
// the tests that ran before can leave such a process. A handle that a test
// holds itself would then be lost between two requests.
func settleSession(t *testing.T, c *conn) {
	t.Helper()
	for i := 0; i < 50; i++ { // more than MAX_NUM_APPL_SERVER, which is 40
		c.mu.Lock()
		before := c.generation
		c.mu.Unlock()
		for j := 0; j < 2; j++ { // the second one notices that the process is gone
			if _, err := c.ExecContext(context.Background(), "SELECT 1", nil); err != nil {
				t.Fatalf("settle the session: %v", err)
			}
		}
		c.mu.Lock()
		after := c.generation
		c.mu.Unlock()
		if before == after {
			return
		}
	}
	t.Fatal("the server ends its process after each statement")
}

// probeRoundTrip sends req, logs the request and reply bytes as evidence of
// what the server was sent and answered, and returns the reply.
func probeRoundTrip(t *testing.T, c *conn, what string, req []byte) []byte {
	t.Helper()
	resp, err := c.sendAndRecv(req)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	t.Logf("%s request %s", what, hex.EncodeToString(req))
	t.Logf("%s reply   %s", what, hex.EncodeToString(resp))
	return resp
}

// casErrorCode returns the error indicator and code of a CAS error reply.
func casErrorCode(resp []byte) (indicator, code int32) {
	r := newPacketReader(resp)
	r.parseRawBytes(SizeCASInfo)
	return r.parseInt(), r.parseInt()
}

// TestBindWireProbeIntegration records, against a real CUBRID server, how the
// CAS reads bound values, and keeps the evidence for the encoding the driver
// uses. Run with -v to see the request and reply bytes.
//
//   - The layout the driver sent before #110 (the bound values in the
//     parameter-mode argument, then a fetch flag) is refused with
//     CAS_ER_NUM_BIND (-1007 in the numbering this driver gets): the CAS saw
//     no bound values.
//   - PREPARE_AND_EXECUTE (FC=41) with a bound value appended is refused the
//     same way: the CAS gives its EXECUTE part a fixed argument count, so
//     direct execution with arguments needs PREPARE and EXECUTE.
//   - EXECUTE with the values after the ten fixed arguments, each as a (type,
//     value) pair, binds every database/sql value type, and the values come
//     back unchanged from SELECT ?, whose column type the server reports per
//     value.
func TestBindWireProbeIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	c := openIntegrationConn(t)
	settleSession(t, c)
	c.mu.Lock()
	defer c.mu.Unlock()

	prepare := func(query string) *PrepareResult {
		t.Helper()
		resp := probeRoundTrip(t, c, "PREPARE "+query, WritePrepare(query, c.autoCommit, c.casInfo))
		pr, err := ParsePrepare(resp)
		if err != nil {
			t.Fatalf("PREPARE %s: %v", query, err)
		}
		return pr
	}

	pr := prepare("SELECT ? + 0 FROM db_root")
	if pr.BindCount != 1 {
		t.Fatalf("bind count %d, want 1", pr.BindCount)
	}

	// The pre-#110 layout: the bound values as one argument in place of the
	// parameter modes, then a fetch flag.
	legacy := newPacketWriter()
	legacy.writeByte(FuncExecute)
	legacy.addInt(int32(pr.QueryHandle))
	legacy.addByte(ExecuteNormal)
	legacy.addInt(0)
	legacy.addInt(0)
	param := newPacketWriter()
	param.writeInt(1 + SizeLong)
	param.writeByte(TypeBigInt)
	param.writeLong(41)
	legacy.addBytes(param.toBytes())
	legacy.addByte(1) // fetch flag
	legacy.addByte(1) // autocommit
	legacy.addByte(1) // forward only
	legacy.addCacheTime()
	legacy.addInt(0)
	payload := legacy.toBytes()
	resp := probeRoundTrip(t, c, "EXECUTE (pre-#110 layout)", append(buildProtocolHeader(len(payload), c.casInfo), payload...))
	if ind, code := casErrorCode(resp); ind != casErrorIndicator || code != -1007 {
		t.Fatalf("pre-#110 layout: indicator %d code %d, want CAS_ER_NUM_BIND (-1, -1007)", ind, code)
	}

	// PREPARE_AND_EXECUTE with a bound value appended.
	pae := newPacketWriter()
	pae.writeByte(FuncPrepareAndExecute)
	pae.addInt(3)
	pae.writeNullTermString("SELECT ? + 0 FROM db_root")
	pae.addByte(PrepareNormal)
	pae.addByte(1)
	pae.addByte(ExecuteQueryAll)
	pae.addInt(0)
	pae.addInt(0)
	pae.addNull()
	pae.addCacheTime()
	pae.addInt(0)
	if err := addBindValue(pae, int64(41)); err != nil {
		t.Fatal(err)
	}
	payload = pae.toBytes()
	resp = probeRoundTrip(t, c, "PREPARE_AND_EXECUTE with a bound value", append(buildProtocolHeader(len(payload), c.casInfo), payload...))
	if ind, code := casErrorCode(resp); ind != casErrorIndicator || code != -1007 {
		t.Fatalf("PREPARE_AND_EXECUTE with a bound value: indicator %d code %d, want CAS_ER_NUM_BIND (-1, -1007)", ind, code)
	}

	// The verified layout, with too few and too many values first.
	for _, args := range [][]driver.Value{nil, {int64(1), int64(2)}} {
		resp = probeRoundTrip(t, c, "EXECUTE with a wrong value count", WriteExecute(pr.QueryHandle, pr.StatementType, args, c.autoCommit, c.casInfo))
		if ind, code := casErrorCode(resp); ind != casErrorIndicator || code != -1007 {
			t.Fatalf("%d values for 1 placeholder: indicator %d code %d, want CAS_ER_NUM_BIND", len(args), ind, code)
		}
	}
	resp = probeRoundTrip(t, c, "EXECUTE", WriteExecute(pr.QueryHandle, pr.StatementType, []driver.Value{int64(41)}, c.autoCommit, c.casInfo))
	res, err := ParseExecute(resp, pr.Columns, pr.StatementType, c.protoVer)
	if err != nil {
		t.Fatalf("EXECUTE: %v", err)
	}
	if len(res.Rows) != 1 || res.Rows[0][0] != int64(41) {
		t.Fatalf("SELECT ? + 0 with 41 bound returned %#v", res.Rows)
	}

	// Every database/sql value type through SELECT ?.
	sel := prepare("SELECT ? FROM db_root")
	when := time.Date(2024, 2, 29, 13, 14, 15, 678_000_000, time.UTC)
	for _, tc := range []struct {
		arg  driver.Value
		want interface{}
	}{
		{nil, nil},
		{true, int64(1)},
		{int64(math.MaxInt64), int64(math.MaxInt64)},
		{int64(math.MinInt64), int64(math.MinInt64)},
		{0.1, 0.1},
		{"it's a \\ back\\\\slash; DROP TABLE x; --", "it's a \\ back\\\\slash; DROP TABLE x; --"},
		{"nul\x00byte", "nul\x00byte"},
		{"", ""},
		{[]byte{0, 1, 0xfe, 0xff}, []byte{0, 1, 0xfe, 0xff}},
		{when, when},
	} {
		resp := probeRoundTrip(t, c, "EXECUTE SELECT ?", WriteExecute(sel.QueryHandle, sel.StatementType, []driver.Value{tc.arg}, c.autoCommit, c.casInfo))
		res, err := ParseExecute(resp, sel.Columns, sel.StatementType, c.protoVer)
		if err != nil {
			t.Fatalf("SELECT ? with %#v: %v", tc.arg, err)
		}
		if len(res.Rows) != 1 {
			t.Fatalf("SELECT ? with %#v: %d rows", tc.arg, len(res.Rows))
		}
		got := res.Rows[0][0]
		if b, ok := tc.want.([]byte); ok {
			if gb, ok := got.([]byte); !ok || !bytes.Equal(gb, b) {
				t.Fatalf("SELECT ? with %#v returned %#v", tc.arg, got)
			}
			continue
		}
		if wt, ok := tc.want.(time.Time); ok {
			if gt, ok := got.(time.Time); !ok || !gt.Equal(wt) {
				t.Fatalf("SELECT ? with %v returned %#v", tc.arg, got)
			}
			continue
		}
		if got != tc.want {
			t.Fatalf("SELECT ? with %#v returned %#v, want %#v", tc.arg, got, tc.want)
		}
	}

	// An empty []byte is bound as an empty STRING, because a zero-length
	// VARBIT value is read as NULL; the empty STRING equals X''.
	eq := prepare("SELECT X'' = ?, ? IS NULL FROM db_root")
	resp = probeRoundTrip(t, c, "EXECUTE X'' = ?", WriteExecute(eq.QueryHandle, eq.StatementType, []driver.Value{[]byte{}, []byte{}}, c.autoCommit, c.casInfo))
	res, err = ParseExecute(resp, eq.Columns, eq.StatementType, c.protoVer)
	if err != nil {
		t.Fatalf("X'' = ?: %v", err)
	}
	if res.Rows[0][0] != int64(1) || res.Rows[0][1] != int64(0) {
		t.Fatalf("X'' = ? and ? IS NULL with empty bytes returned %#v, want [1 0]", res.Rows[0])
	}
}

// TestPreparedBindingIntegration checks the values a prepared statement
// stores and finds with bound parameters, column type by column type.
func TestPreparedBindingIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	table := newOwnedTable(t, db, "bind", "k INT PRIMARY KEY, i INT, b BIGINT, n NUMERIC(38,10), f FLOAT, d DOUBLE, "+
		"s VARCHAR(200), bits BIT VARYING(800), dt DATETIME, da DATE, ts TIMESTAMP")

	ins, err := db.Prepare("INSERT INTO " + table + " (k, i, b, n, f, d, s, bits, dt, da, ts) VALUES (?,?,?,?,?,?,?,?,?,?,?)")
	if err != nil {
		t.Fatalf("Prepare INSERT: %v", err)
	}
	defer func() { _ = ins.Close() }()

	when := time.Date(2024, 2, 29, 13, 14, 15, 678_000_000, time.UTC)
	tricky := "it's a \\ back\\\\slash\n'; DROP TABLE " + table + "; --"
	f32 := float32(1.1)
	rows := []struct {
		k                   int64
		i, b, n, f, d, s    interface{}
		bits, dt, da, ts    interface{}
		wantN               string
		wantBits            []byte
		wantF, wantD        float64
		wantS               string
		wantNullI, wantNull bool
	}{
		{k: 1, i: int64(math.MaxInt32), b: int64(math.MaxInt64), n: "12345678901234567890.0123456789", f: f32, d: 0.1,
			s: tricky, bits: []byte{0, 1, 0xff}, dt: when, da: when, ts: when,
			wantN: "12345678901234567890.0123456789", wantBits: []byte{0, 1, 0xff}, wantF: float64(f32), wantD: 0.1, wantS: tricky},
		{k: 2, i: int64(math.MinInt32), b: int64(math.MinInt64), n: "-0.0000000001", f: 0.0, d: -1e308,
			s: "", bits: []byte{}, dt: when, da: when, ts: when,
			wantN: "-0.0000000001", wantBits: []byte{}, wantF: 0, wantD: -1e308, wantS: ""},
		{k: 3, wantNull: true, wantNullI: true},
	}
	for _, r := range rows {
		if _, err := ins.Exec(r.k, r.i, r.b, r.n, r.f, r.d, r.s, r.bits, r.dt, r.da, r.ts); err != nil {
			t.Fatalf("INSERT row %d: %v", r.k, err)
		}
	}

	sel, err := db.Prepare("SELECT i, b, n, f, d, s, bits, dt, da, ts FROM " + table + " WHERE k = ?")
	if err != nil {
		t.Fatalf("Prepare SELECT: %v", err)
	}
	defer func() { _ = sel.Close() }()
	for _, r := range rows {
		var i, b sql.NullInt64
		var n, s sql.NullString
		var f, d sql.NullFloat64
		var bits []byte
		var dt, da, ts sql.NullTime
		if err := sel.QueryRow(r.k).Scan(&i, &b, &n, &f, &d, &s, &bits, &dt, &da, &ts); err != nil {
			t.Fatalf("SELECT row %d: %v", r.k, err)
		}
		if r.wantNull {
			if i.Valid || b.Valid || n.Valid || f.Valid || d.Valid || s.Valid || bits != nil || dt.Valid || da.Valid || ts.Valid {
				t.Fatalf("row %d: want every column NULL", r.k)
			}
			continue
		}
		if i.Int64 != r.i.(int64) || b.Int64 != r.b.(int64) {
			t.Fatalf("row %d: INT %d BIGINT %d, want %d %d", r.k, i.Int64, b.Int64, r.i, r.b)
		}
		if n.String != r.wantN || f.Float64 != r.wantF || d.Float64 != r.wantD || s.String != r.wantS {
			t.Fatalf("row %d: NUMERIC %q FLOAT %v DOUBLE %v VARCHAR %q", r.k, n.String, f.Float64, d.Float64, s.String)
		}
		if !s.Valid || !bytes.Equal(bits, r.wantBits) || bits == nil {
			t.Fatalf("row %d: VARCHAR valid %v, BIT VARYING %#v, want %#v (not NULL)", r.k, s.Valid, bits, r.wantBits)
		}
		if !dt.Time.Equal(when) || !da.Time.Equal(time.Date(2024, 2, 29, 0, 0, 0, 0, time.UTC)) ||
			!ts.Time.Equal(when.Truncate(time.Second)) {
			t.Fatalf("row %d: DATETIME %v DATE %v TIMESTAMP %v", r.k, dt.Time, da.Time, ts.Time)
		}
	}

	// Bound values compare by value, not as SQL text.
	find, err := db.Prepare("SELECT COUNT(*) FROM " + table + " WHERE s = ? AND n = ? AND bits = ?")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	defer func() { _ = find.Close() }()
	var count int
	if err := find.QueryRow(tricky, "12345678901234567890.0123456789", []byte{0, 1, 0xff}).Scan(&count); err != nil || count != 1 {
		t.Fatalf("lookup by bound values: count %d err %v, want 1", count, err)
	}
	if err := find.QueryRow("' OR '1'='1", "0", []byte{}).Scan(&count); err != nil || count != 0 {
		t.Fatalf("lookup with an injection attempt: count %d err %v, want 0", count, err)
	}

	// Values the driver cannot encode, and values the server cannot store,
	// fail without leaving the statement unusable.
	for _, bad := range []driver.Value{math.NaN(), math.Inf(1)} {
		if _, err := ins.Exec(int64(9), nil, nil, nil, nil, bad, nil, nil, nil, nil, nil); err == nil {
			t.Fatalf("INSERT %v: want an error", bad)
		}
	}
	if _, err := ins.Exec(int64(9), int64(math.MaxInt64), nil, nil, nil, nil, nil, nil, nil, nil, nil); err == nil {
		t.Fatal("INSERT of an int64 that does not fit INT: want an error")
	}
	if _, err := ins.Exec(int64(9), nil, nil, "123456789012345678901234567890.123456789", nil, nil, nil, nil, nil, nil, nil); err == nil {
		t.Fatal("INSERT of a NUMERIC beyond its precision: want an error")
	}
	if _, err := ins.Exec(int64(9), nil, nil, nil, nil, nil, nil, nil, nil, nil, time.Date(1960, 1, 1, 0, 0, 0, 0, time.UTC)); err == nil {
		t.Fatal("INSERT of a TIMESTAMP before 1970: want an error")
	}
	// After the server refused to convert a bound value, CUBRID 11.4
	// answers the next EXECUTE of the handle with CAS_ER_STMT_POOLING; the
	// statement is prepared again and runs.
	if _, err := ins.Exec(int64(9), int64(9), nil, nil, nil, nil, nil, nil, nil, nil, nil); err != nil {
		t.Fatalf("INSERT after refused values: %v", err)
	}
	if _, err := ins.Exec(int64(10)); err == nil || !strings.Contains(err.Error(), "arguments") {
		t.Fatalf("INSERT with 1 of 11 arguments: err %v, want an argument count error", err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil || count != 4 {
		t.Fatalf("rows stored: %d err %v, want 4 (no refused INSERT stored a row)", count, err)
	}
}

// TestPreparedStmtLifecycleIntegration checks handle reuse across repeated
// executions, transactions, open cursors and schema changes on a real server.
func TestPreparedStmtLifecycleIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	db.SetMaxOpenConns(1)
	table := newOwnedTable(t, db, "bindlife", "k INT PRIMARY KEY, v VARCHAR(20)")
	ctx := context.Background()

	// One handle, executed 250 times in one transaction (one commit keeps
	// the test fast on a slow disk).
	bulk, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	// The pool holds a single connection, so a failed step must still end the
	// transaction; otherwise the table cleanup waits on it forever. After a
	// successful Commit this Rollback returns sql.ErrTxDone, which is ignored.
	defer func() { _ = bulk.Rollback() }()
	bulkIns, err := bulk.Prepare("INSERT INTO " + table + " (k, v) VALUES (?, ?)")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	for k := int64(1); k <= 250; k++ {
		res, err := bulkIns.Exec(k, "v")
		if err != nil {
			t.Fatalf("INSERT %d: %v", k, err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			t.Fatalf("INSERT %d: RowsAffected %d", k, n)
		}
	}
	if err := bulk.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	ins, err := db.Prepare("INSERT INTO " + table + " (k, v) VALUES (?, ?)")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	defer func() { _ = ins.Close() }()

	// Rollback and commit with statements prepared on the transaction.
	for _, commit := range []bool{false, true} {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("BeginTx: %v", err)
		}
		// Same reason as above: release the only pooled connection on an early
		// failure. The explicit Commit or Rollback below ends it on success.
		defer func() { _ = tx.Rollback() }()
		st, err := tx.Prepare("INSERT INTO " + table + " (k, v) VALUES (?, ?)")
		if err != nil {
			t.Fatalf("tx Prepare: %v", err)
		}
		for k := int64(1001); k <= 1003; k++ {
			if _, err := st.Exec(k, "tx"); err != nil {
				t.Fatalf("tx INSERT %d: %v", k, err)
			}
		}
		if commit {
			err = tx.Commit()
		} else {
			err = tx.Rollback()
		}
		if err != nil {
			t.Fatalf("end transaction (commit %v): %v", commit, err)
		}
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM " + table + " WHERE v = 'tx'").Scan(&n); err != nil {
			t.Fatalf("count: %v", err)
		}
		if want := map[bool]int{false: 0, true: 3}[commit]; n != want {
			t.Fatalf("after commit=%v: %d transaction rows, want %d", commit, n, want)
		}
	}

	// A cursor that still fetches with the handle while the statement runs
	// again with other arguments: both results stay intact.
	cn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("Conn: %v", err)
	}
	defer func() { _ = cn.Close() }()
	sel, err := cn.PrepareContext(ctx, "SELECT k FROM "+table+" WHERE k >= ? AND k <= 250 ORDER BY k")
	if err != nil {
		t.Fatalf("Prepare SELECT: %v", err)
	}
	first, err := sel.Query(int64(1))
	if err != nil {
		t.Fatalf("first Query: %v", err)
	}
	// Close the result sets before the pinned connection is released, even if
	// the test stops early (deferred calls run in reverse order).
	defer func() { _ = first.Close() }()
	var got []int64
	for i := 0; i < 5 && first.Next(); i++ {
		var k int64
		_ = first.Scan(&k)
		got = append(got, k)
	}
	second, err := sel.Query(int64(200))
	if err != nil {
		t.Fatalf("second Query while the first is open: %v", err)
	}
	defer func() { _ = second.Close() }()
	n2 := 0
	for second.Next() {
		n2++
	}
	if err := second.Err(); err != nil || n2 != 51 {
		t.Fatalf("second Query: %d rows err %v, want 51", n2, err)
	}
	_ = second.Close()
	for first.Next() {
		var k int64
		_ = first.Scan(&k)
		got = append(got, k)
	}
	if err := first.Err(); err != nil || len(got) != 250 || got[249] != 250 {
		t.Fatalf("first Query: %d rows err %v, want 250 in order", len(got), err)
	}
	_ = first.Close()
	if err := sel.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	_ = cn.Close() // the pool's only connection

	// A schema change invalidates the server's plan for a prepared handle;
	// the statement is prepared again, with and without arguments.
	byKey, err := db.Prepare("SELECT v FROM " + table + " WHERE k = ?")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	defer func() { _ = byKey.Close() }()
	all, err := db.Prepare("SELECT COUNT(*) FROM " + table)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	defer func() { _ = all.Close() }()
	var v string
	var n int
	if err := byKey.QueryRow(int64(1)).Scan(&v); err != nil || v != "v" {
		t.Fatalf("before ALTER: %q %v", v, err)
	}
	if err := all.QueryRow().Scan(&n); err != nil {
		t.Fatalf("before ALTER: %v", err)
	}
	if _, err := db.Exec("ALTER TABLE " + table + " ADD COLUMN z INT"); err != nil {
		t.Fatalf("ALTER TABLE: %v", err)
	}
	if err := byKey.QueryRow(int64(1)).Scan(&v); err != nil || v != "v" {
		t.Fatalf("after ALTER with an argument: %q %v", v, err)
	}
	if err := all.QueryRow().Scan(&n); err != nil || n != 253 {
		t.Fatalf("after ALTER without arguments: %d %v, want 253", n, err)
	}
	if _, err := ins.Exec(int64(2000), "after"); err != nil {
		t.Fatalf("INSERT after ALTER: %v", err)
	}
}

// TestPreparedBindingErrorsKeepConnIntegration checks that a refused
// execution is a plain error, never driver.ErrBadConn, so database/sql does
// not run it again on another connection.
func TestPreparedBindingErrorsKeepConnIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	table := newOwnedTable(t, db, "binderr", "k INT PRIMARY KEY")
	st, err := db.Prepare("INSERT INTO " + table + " (k) VALUES (?)")
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	defer func() { _ = st.Close() }()
	if _, err := st.Exec(int64(1)); err != nil {
		t.Fatalf("INSERT: %v", err)
	}
	_, err = st.Exec(int64(1))
	if err == nil || errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("duplicate INSERT: err %v, want a unique-key error", err)
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows: %d err %v, want 1", n, err)
	}
}

// TestDirectBindingIntegration checks direct queries and executions with
// arguments (db.Exec, db.Query, tx.Exec without Prepare), which bind their
// values like prepared statements: stored values, lookups, argument count
// errors, transactions and LastInsertId.
func TestDirectBindingIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	table := newOwnedTable(t, db, "direct", "id INT AUTO_INCREMENT PRIMARY KEY, s VARCHAR(200), bits BIT VARYING(800), "+
		"n NUMERIC(38,10), b BIGINT, d DOUBLE, dt DATETIME")
	tricky := "it's a \\ back\\\\slash\r\n'); DELETE FROM " + table + "; --\x00\x1a"
	when := time.Date(2024, 2, 29, 13, 14, 15, 678_000_000, time.UTC)

	res, err := db.Exec("INSERT INTO "+table+" (s, bits, n, b, d, dt) VALUES (?, ?, ?, ?, ?, ?)",
		tricky, []byte{0, 0x1a, 0xff}, "-12345678901234567890.0123456789", int64(math.MinInt64), 2.5e-300, when)
	if err != nil {
		t.Fatalf("INSERT: %v", err)
	}
	id, err := res.LastInsertId()
	if err != nil || id <= 0 {
		t.Fatalf("LastInsertId = %d, %v", id, err)
	}
	if _, err := db.Exec("INSERT INTO "+table+" (s, bits, n, b, d, dt) VALUES (?, ?, ?, ?, ?, ?)",
		nil, []byte{}, nil, nil, nil, nil); err != nil {
		t.Fatalf("INSERT NULLs: %v", err)
	}

	var s sql.NullString
	var bits []byte
	var n sql.NullString
	var b sql.NullInt64
	var d sql.NullFloat64
	var dt sql.NullTime
	if err := db.QueryRow("SELECT s, bits, n, b, d, dt FROM "+table+" WHERE id = ?", id).Scan(&s, &bits, &n, &b, &d, &dt); err != nil {
		t.Fatalf("SELECT: %v", err)
	}
	if s.String != tricky || !bytes.Equal(bits, []byte{0, 0x1a, 0xff}) || n.String != "-12345678901234567890.0123456789" ||
		b.Int64 != math.MinInt64 || d.Float64 != 2.5e-300 || !dt.Time.Equal(when) {
		t.Fatalf("row %d: %q %x %q %d %v %v", id, s.String, bits, n.String, b.Int64, d.Float64, dt.Time)
	}
	var count int
	if err := db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE s = ? AND bits = ? AND n = ?",
		tricky, []byte{0, 0x1a, 0xff}, "-12345678901234567890.0123456789").Scan(&count); err != nil || count != 1 {
		t.Fatalf("lookup by bound values: %d %v, want 1", count, err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE s = ?", "' OR '1'='1").Scan(&count); err != nil || count != 0 {
		t.Fatalf("lookup with an injection attempt: %d %v, want 0", count, err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table + " WHERE s IS NULL AND bits = X''").Scan(&count); err != nil || count != 1 {
		t.Fatalf("NULL string and empty bytes stored: %d %v, want 1", count, err)
	}

	// Argument count errors and refused values fail without storing anything.
	if _, err := db.Exec("INSERT INTO "+table+" (s, b) VALUES (?, ?)", "x"); err == nil {
		t.Fatal("INSERT with 1 argument for 2 placeholders: want an error")
	}
	if _, err := db.Exec("INSERT INTO "+table+" (s, b) VALUES (?, ?)", "x", int64(1), int64(2)); err == nil {
		t.Fatal("INSERT with 3 arguments for 2 placeholders: want an error")
	}
	if _, err := db.Exec("INSERT INTO "+table+" (d) VALUES (?)", math.NaN()); err == nil {
		t.Fatal("INSERT NaN: want an error")
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&count); err != nil || count != 2 {
		t.Fatalf("rows after refused INSERTs: %d %v, want 2", count, err)
	}

	// Repeated direct executions in a transaction, rolled back, then committed.
	ctx := context.Background()
	for _, commit := range []bool{false, true} {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatalf("BeginTx: %v", err)
		}
		for i := int64(0); i < 3; i++ {
			if _, err := tx.Exec("INSERT INTO "+table+" (s, b) VALUES (?, ?)", "tx", i); err != nil {
				t.Fatalf("tx INSERT %d: %v", i, err)
			}
		}
		var inTx int
		if err := tx.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE s = ?", "tx").Scan(&inTx); err != nil || inTx != 3 {
			t.Fatalf("rows seen inside the transaction: %d %v, want 3", inTx, err)
		}
		if commit {
			err = tx.Commit()
		} else {
			err = tx.Rollback()
		}
		if err != nil {
			t.Fatalf("end transaction: %v", err)
		}
		if err := db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE s = ?", "tx").Scan(&count); err != nil {
			t.Fatalf("count: %v", err)
		}
		if want := map[bool]int{false: 0, true: 3}[commit]; count != want {
			t.Fatalf("after commit=%v: %d rows, want %d", commit, count, want)
		}
	}
}

// TestDirectBindingIgnoresBackslashModeIntegration checks that bound string
// values do not depend on no_backslash_escapes: with the session switched to
// backslash-escape processing (where the literal '\\' is one character), a
// bound string with backslashes and quotes is stored and found unchanged.
func TestDirectBindingIgnoresBackslashModeIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	table := newOwnedTable(t, db, "bsmode", "s VARCHAR(100)")
	ctx := context.Background()
	cn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("Conn: %v", err)
	}
	defer func() { _ = cn.Close() }()
	if _, err := cn.ExecContext(ctx, "SET SYSTEM PARAMETERS 'no_backslash_escapes=no'"); err != nil {
		t.Fatalf("SET SYSTEM PARAMETERS: %v", err)
	}
	defer func() {
		if _, err := cn.ExecContext(ctx, "SET SYSTEM PARAMETERS 'no_backslash_escapes=yes'"); err != nil {
			t.Errorf("restoring no_backslash_escapes: %v", err)
		}
	}()
	var literalLen int
	if err := cn.QueryRowContext(ctx, `SELECT CHAR_LENGTH('\\') FROM db_root`).Scan(&literalLen); err != nil || literalLen != 1 {
		t.Fatalf("CHAR_LENGTH('\\\\') = %d %v; want 1 (backslash escapes active)", literalLen, err)
	}
	value := `C:\new\table 'x' \\ \'`
	if _, err := cn.ExecContext(ctx, "INSERT INTO "+table+" (s) VALUES (?)", value); err != nil {
		t.Fatalf("INSERT: %v", err)
	}
	var got string
	if err := cn.QueryRowContext(ctx, "SELECT s FROM "+table+" WHERE s = ?", value).Scan(&got); err != nil || got != value {
		t.Fatalf("stored %q (%v), want %q", got, err, value)
	}
}
