package cubrid

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
)

// columnInfoBlock is the block the CAS sends in an execute reply when the SQL
// text holds several statements: here one INTEGER column named name.
func columnInfoBlock(name string) []byte {
	w := newPacketWriter()
	w.writeByte(1) // includes_column_info
	w.writeInt(0)  // result cache lifetime
	w.writeByte(StmtSelect)
	w.writeInt(0)  // bind count
	w.writeByte(0) // is_updatable
	w.writeInt(1)  // column count
	w.writeByte(TypeInt)
	w.writeShort(0)
	w.writeInt(0)
	w.writeNullTermString(name)
	w.writeNullTermString("")
	w.writeNullTermString("")
	w.writeByte(1)
	w.writeNullTermString("")
	for i := 0; i < 7; i++ {
		w.writeByte(0)
	}
	return w.toBytes()
}

// executeReplyWithColumnInfo is an EXECUTE reply with that block followed by
// one inline row holding 7.
func executeReplyWithColumnInfo() []byte {
	w := newPacketWriter()
	w.writeRawBytes(make([]byte, SizeCASInfo))
	w.writeInt(1) // total tuple count
	w.writeByte(0)
	w.writeInt(0) // result-info count
	w.writeRawBytes(columnInfoBlock("first"))
	w.writeInt(0) // shard_id
	w.writeInt(0) // fetch_code
	w.writeInt(1) // tuple count
	w.writeInt(0) // row index
	w.writeRawBytes(make([]byte, SizeOID))
	w.writeInt(4)
	w.writeInt(7)
	return w.toBytes()
}

// isSeveralStatementsError reports whether err is the refusal of a text with
// several statements.
func isSeveralStatementsError(err error) bool {
	var refused *ProgrammingError
	return errors.As(err, &refused) && refused.Message == severalStatementsMessage
}

// Without reading the block, the rest of the reply is decoded from the wrong
// offset and the query returns no rows and no error.
func TestParseExecuteReadsColumnInfoBlock(t *testing.T) {
	res, err := ParseExecute(executeReplyWithColumnInfo(), nil, StmtSelect, ProtoVersion)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 1 || res.Rows[0][0] != int64(7) {
		t.Fatalf("rows = %v", res.Rows)
	}
	if len(res.Columns) != 1 || res.Columns[0].Name != "first" || res.StatementType != StmtSelect {
		t.Fatalf("columns = %+v, statement type = %d", res.Columns, res.StatementType)
	}
}

// severalStatements are texts that would lose all but their first statement if
// they were prepared.
var severalStatements = []string{
	"INSERT INTO t VALUES (?); INSERT INTO t VALUES (2)",
	"INSERT INTO t VALUES (?);INSERT INTO t VALUES (?);",
	"SELECT 1; SELECT 2",
	"SELECT 1;; ; -- a comment\n; /* another */ SELECT 2",
	"SELECT 1; (SELECT 2)",
	"; SELECT 1; SELECT 2",
	"/*+ RECOMPILE */ update t set a = ? // one\n; delete from t",
	"UPDATE t SET a = 'it''s; one' WHERE b = ?; DELETE FROM u",
	"SELECT [a;b], `c;d`, \"e;f\" FROM t WHERE a = ?; DELETE FROM u",
	`UPDATE t SET a = 'C:\\' WHERE b = ?; DELETE FROM u`,
	`DELETE FROM t WHERE a = ?; UPDATE u SET b = 'it\'s'`,
	"DROP PROCEDURE p; CREATE PROCEDURE p AS BEGIN NULL; END",
	"CREATE TABLE t (function INT, begin_at DATE); INSERT INTO t VALUES (?, ?)",
	"CREATE OR REPLACE VIEW v AS SELECT 1; SELECT ?",
	"INSERT INTO 표 VALUES (?); DELETE FROM 표",
}

// oneStatement are texts with a semicolon that hold one statement, or for which
// the driver cannot tell. The server gets them unchanged.
var oneStatement = []string{
	"INSERT INTO t VALUES (?);",
	"INSERT INTO t VALUES (?) ; ;\t;\r\n",
	"INSERT INTO t VALUES (?); -- done; SELECT 1",
	"INSERT INTO t VALUES (?); // done; SELECT 1",
	"INSERT INTO t VALUES (?); /* done; SELECT 1 */ ;",
	"INSERT INTO t VALUES (?); /* not closed; SELECT 1",
	"; INSERT INTO t VALUES (?)",
	"-- a; b\nSELECT ? /* c; d */ // e; f\r+ 1",
	"SELECT 'a; SELECT 1', ?",
	"SELECT 'it''s; SELECT 1', ?",
	"SELECT 'not closed; SELECT 1",
	`SELECT [a; b], "c; ""d", ` + "`e; f` FROM t WHERE a = ?",
	// The end of the string depends on parameters of the session.
	`INSERT INTO t VALUES ('a\'; SELECT 1 -- ', ?)`,
	`INSERT INTO t VALUES ('C:\', ?); DELETE FROM u WHERE a = 'b'`,
	`SELECT "a\" FROM t WHERE b = ?; DELETE FROM u WHERE c = "d"`,
	`SELECT "a\"" FROM t WHERE b = ?; DELETE FROM u`,
	// A body holds statements of its own.
	"CREATE PROCEDURE p(a INT) AS b INT; BEGIN b := a; INSERT INTO t VALUES (b); END;",
	"create or replace /* x */ function f RETURN INT IS BEGIN DELETE FROM t; RETURN 1; END",
	"CREATE TRIGGER tr AFTER INSERT ON t EXECUTE UPDATE u SET a = 1; END",
	"CREATE OR REPLACE PACKAGE p AS FUNCTION f RETURN INT; END",
	"BEGIN INSERT INTO t VALUES (?); DELETE FROM u; END;",
	"DECLARE a INT; BEGIN a := ?; END;",
	// No statement starts like this, so the server decides.
	"SELECT ?;\u3000",
	"SELECT ?;\u00a0\ufeff",
	"SELECT ?; /",
	"SELECT ?; 5",
	"SELECT (?; SELECT 1)",
	"SELECT ?); SELECT 1",
}

// A text with several statements is refused before anything is sent where the
// server would run only the first of them, and only there.
func TestSeveralStatementsAreRefused(t *testing.T) {
	ctx := context.Background()
	arg := []driver.NamedValue{{Ordinal: 1, Value: int64(1)}}
	paths := map[string]func(*conn, string) error{
		"Exec with arguments":  func(c *conn, q string) error { _, err := c.ExecContext(ctx, q, arg); return err },
		"Query with arguments": func(c *conn, q string) error { _, err := c.QueryContext(ctx, q, arg); return err },
		"PrepareContext":       func(c *conn, q string) error { _, err := c.PrepareContext(ctx, q); return err },
		"Prepare":              func(c *conn, q string) error { _, err := c.Prepare(q); return err },
	}
	for path, run := range paths {
		s := &insertServer{}
		c := startInsert(t, s, true)
		for _, query := range severalStatements {
			err := run(c, query)
			var refused *ProgrammingError
			if !isSeveralStatementsError(err) || !errors.As(err, &refused) || errors.Is(err, driver.ErrBadConn) {
				t.Errorf("%s, %q: error %v, want a refusal", path, query, err)
			}
		}
		if !c.IsValid() {
			t.Errorf("%s: the connection must stay usable", path)
		}
		if log := s.stop(c); len(log) != 0 {
			t.Errorf("%s: requests %q, want none", path, log)
		}
	}
	for path, run := range paths {
		s := &insertServer{}
		c := startInsert(t, s, true)
		for i, query := range oneStatement {
			// The server of the test takes each ? for a placeholder, so a wrong
			// count of arguments is expected here.
			if err := run(c, query); isSeveralStatementsError(err) {
				t.Errorf("%s, %q: refused", path, query)
			}
			if n := count(s.log, "PREPARE"); n != i+1 {
				t.Fatalf("%s, %q: %d PREPAREs sent, want %d", path, query, n, i+1)
			}
		}
		s.stop(c)
	}

	// Without arguments the server runs the whole text.
	for _, query := range severalStatements {
		s := &insertServer{}
		c := startInsert(t, s, true)
		// The server of the test knows no other SELECT than those of the driver,
		// so some of the texts fail there.
		if _, err := c.ExecContext(ctx, query, nil); isSeveralStatementsError(err) {
			t.Errorf("Exec(%q): refused", query)
		}
		if log := s.stop(c); len(log) == 0 || log[0] == "PREPARE" {
			t.Errorf("Exec(%q): requests %q, want the whole text in one", query, log)
		}
	}
}

// database/sql returns the refusal as it is and does not try again, also in a
// transaction, which stays usable.
func TestSeveralStatementsThroughDatabaseSQL(t *testing.T) {
	s := &insertServer{}
	c := startInsert(t, s, true)
	db := sql.OpenDB(fixedConnector{c: c})
	defer func() { _ = db.Close() }()
	const query = "INSERT INTO t (v) VALUES (?); INSERT INTO t (v) VALUES (2)"
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(query, 1)
	if !isSeveralStatementsError(err) {
		t.Errorf("Exec: %v", err)
	}
	if err != nil && !strings.Contains(err.Error(), "nothing was executed") {
		t.Errorf("the error does not say that nothing ran: %v", err)
	}
	if err := tx.QueryRow(query, 1).Scan(new(int)); !isSeveralStatementsError(err) {
		t.Errorf("QueryRow: %v", err)
	}
	if _, err := tx.Prepare(query); !isSeveralStatementsError(err) {
		t.Errorf("Prepare: %v", err)
	}
	if _, err := tx.Exec("INSERT INTO t (v) VALUES (?);", 1); err != nil {
		t.Errorf("one statement in the same transaction: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if log := s.stop(c); count(log, "PREPARE") != 1 || count(log, "INSERT") != 1 || count(log, "COMMIT") != 1 {
		t.Errorf("requests %q, want one PREPARE, one INSERT and one COMMIT", log)
	}
}

// Every way to run a text with several statements, against a server: what is
// refused runs nothing, and everything else runs whole.
func TestSeveralStatementsIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db := openIntegrationDB(t)
	_, plain := newInsertTables(t, db)
	insert := "INSERT INTO " + plain + " VALUES "
	expect := func(what string, want int) {
		t.Helper()
		if n := countRows(t, db, plain); n != want {
			t.Fatalf("%s: %d rows, want %d", what, n, want)
		}
	}

	both := insert + "(?); " + insert + "(2)"
	if _, err := db.Exec(both, 1); !isSeveralStatementsError(err) {
		t.Errorf("Exec with an argument: %v", err)
	}
	if err := db.QueryRow("SELECT ?; "+insert+"(2)", 1).Scan(new(int)); !isSeveralStatementsError(err) {
		t.Errorf("Query with an argument: %v", err)
	}
	for _, query := range []string{both, insert + "(1); " + insert + "(2)"} {
		if st, err := db.Prepare(query); !isSeveralStatementsError(err) {
			t.Errorf("Prepare(%q): %v", query, err)
			if err == nil {
				_ = st.Close()
			}
		}
	}
	expect("after the refusals", 0)

	if _, err := db.Exec(insert + "(1); " + insert + "(2)"); err != nil {
		t.Fatal(err)
	}
	expect("Exec without arguments", 2)

	// One statement each.
	for i, query := range []string{
		insert + "(?);",
		insert + "(?); -- done; SELECT 1",
		insert + "(? + CHAR_LENGTH('a; SELECT 1')) /* b; c */",
	} {
		if _, err := db.Exec(query, 1); err != nil {
			t.Errorf("Exec(%q): %v", query, err)
		}
		expect(query, 3+2*i)
		st, err := db.Prepare(query)
		if err != nil {
			t.Fatalf("Prepare(%q): %v", query, err)
		}
		if _, err := st.Exec(1); err != nil {
			t.Errorf("prepared Exec(%q): %v", query, err)
		}
		_ = st.Close()
		expect("prepared "+query, 4+2*i)
	}

	// The server may not know PL/CSQL or refuse it, but the driver must not.
	name := newLiveTableName(t, "proc")
	st, err := db.Prepare("CREATE OR REPLACE PROCEDURE " + name + " AS BEGIN " + insert + "(1); " + insert + "(2); END;")
	if isSeveralStatementsError(err) {
		t.Errorf("a procedure is refused: %v", err)
	} else if err != nil {
		t.Logf("PREPARE of a procedure: %v", err)
	} else {
		_ = st.Close()
	}
}

func TestIntegrationSeveralStatementsReturnFirstResult(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db := openIntegrationDB(t)
	rows, err := db.Query("SELECT 41 + 1 AS v; SELECT 2")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got []int
	for rows.Next() {
		var v int
		if err := rows.Scan(&v); err != nil {
			t.Fatal(err)
		}
		got = append(got, v)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != 42 {
		t.Errorf("got %v, want [42]", got)
	}
}

// The fields of the error are exported. A caller that changes them must not
// change the error of the next caller.
func TestSeveralStatementsErrorIsNotShared(t *testing.T) {
	var refused *ProgrammingError
	if !errors.As(severalStatementsError(), &refused) {
		t.Fatal("not a *ProgrammingError")
	}
	refused.Message = "changed by a caller"
	if err := severalStatementsError(); !isSeveralStatementsError(err) {
		t.Errorf("the next refusal is %v", err)
	}
}
