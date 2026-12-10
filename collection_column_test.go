package cubrid

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
)

// Tests for issue #104: a SET, MULTISET or SEQUENCE column is recorded as a
// collection (not as its element type), and reading one of its values
// returns a clear error without retiring the connection, since the driver
// does not decode collections yet.

// collectionMeta returns column metadata whose type bytes are first, elem.
func collectionMeta(first, elem byte, name string) []byte {
	w := newPacketWriter()
	w.writeByte(first)
	w.writeByte(elem)
	w.writeShort(0) // scale
	w.writeInt(0)   // precision
	for _, s := range []string{name, name, "t"} {
		w.writeInt(int32(len(s) + 1)) // #nosec G115 -- short test names
		w.writeRawBytes(append([]byte(s), 0))
	}
	w.writeByte(1) // nullable
	w.writeInt(0)  // default length
	w.writeFiller(7)
	return w.toBytes()
}

func TestCollectionColumnMetadata(t *testing.T) {
	for _, tc := range []struct {
		first    byte
		wantType int
		wantName string
	}{
		{0x80 | 0x20, TypeSet, "SET"},
		{0x80 | 0x40, TypeMultiset, "MULTISET"},
		{0x80 | 0x60, TypeSequence, "SEQUENCE"},
		{0x80, TypeInt, "INTEGER"}, // no collection kind: the second byte is the type
	} {
		cols := parseColumnMetadata(newPacketReader(collectionMeta(tc.first, TypeInt, "s")), 1)
		if len(cols) != 1 {
			t.Fatalf("first byte %#x: parsed %d columns", tc.first, len(cols))
		}
		if cols[0].ColumnType != tc.wantType || cols[0].Name != "s" {
			t.Fatalf("first byte %#x: column %+v, want type %d", tc.first, cols[0], tc.wantType)
		}
		r := &rows{columns: cols}
		if got := r.ColumnTypeDatabaseTypeName(0); got != tc.wantName {
			t.Fatalf("first byte %#x: DatabaseTypeName = %q, want %q", tc.first, got, tc.wantName)
		}
	}
}

func TestCollectionValueIsUnsupportedError(t *testing.T) {
	cols := []ColumnMetaData{{ColumnType: TypeSet, Name: "s"}, {ColumnType: TypeInt, Name: "x"}}
	// {1,2,3} as CUBRID 11.4 sends it: element type, count, three INT elements.
	set := append(append([]byte{TypeInt}, intBytes(3)...),
		append(append(cell(intBytes(1)), cell(intBytes(2))...), cell(intBytes(3))...)...)
	reader := newPacketReader(rowBytes(cell(set), cell(intBytes(42))))
	data := parseRowData(reader, 1, cols, StmtSelect)
	if reader.err != nil {
		t.Fatalf("parseRowData: %v", reader.err)
	}
	c := &conn{}
	r := &rows{conn: c, columns: cols, bufferedRows: data, totalCount: 1, fetchedCount: 1, exhausted: true}
	dest := make([]driver.Value, 2)
	err := r.Next(dest)
	if err == nil || !strings.Contains(err.Error(), `column "s": SET values are not supported`) {
		t.Fatalf("Next = %v, want the unsupported SET error", err)
	}
	if errors.Is(err, errMalformedReply) || errors.Is(err, driver.ErrBadConn) {
		t.Fatalf("Next = %v: an undecodable value is not a malformed reply or a bad connection", err)
	}
	if !c.IsValid() {
		t.Fatalf("connection retired after an unsupported value")
	}
	if err := r.Next(dest); err != io.EOF {
		t.Fatalf("second Next = %v, want io.EOF", err)
	}

	// A collection in a later column: the error names that column, and the
	// next buffered row can still be read.
	cols = []ColumnMetaData{{ColumnType: TypeInt, Name: "x"}, {ColumnType: TypeSequence, Name: "q"}}
	reader = newPacketReader(append(rowBytes(cell(intBytes(1)), cell(set)), rowBytes(cell(intBytes(2)), cellSize(-1, nil))...))
	data = parseRowData(reader, 2, cols, StmtSelect)
	if reader.err != nil {
		t.Fatalf("parseRowData: %v", reader.err)
	}
	r = &rows{conn: c, columns: cols, bufferedRows: data, totalCount: 2, fetchedCount: 2, exhausted: true}
	if err := r.Next(dest); err == nil || !strings.Contains(err.Error(), `column "q": SEQUENCE values are not supported`) {
		t.Fatalf("Next = %v, want the unsupported SEQUENCE error for column q", err)
	}
	if err := r.Next(dest); err != nil || dest[0] != int64(2) || dest[1] != nil {
		t.Fatalf("next row = %#v, %v; want [2 <nil>]", dest, err)
	}
}

// TestCollectionColumnsIntegration checks the collection metadata and the
// unsupported-value error against a live server, and that the connection
// stays usable afterwards.
func TestCollectionColumnsIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db := openIntegrationDB(t)
	tbl := newOwnedTable(t, db, "coll", "s SET(INT), m MULTISET(VARCHAR(10)), q SEQUENCE(INT), x INT")
	if _, err := db.Exec("INSERT INTO " + tbl + " VALUES ({1,2,3}, {'a','b'}, {7,8}, 42)"); err != nil {
		t.Fatalf("INSERT: %v", err)
	}
	ctx := context.Background()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatalf("Conn: %v", err)
	}
	defer conn.Close()

	rs, err := conn.QueryContext(ctx, "SELECT s, m, q, x FROM "+tbl)
	if err != nil {
		t.Fatalf("SELECT: %v", err)
	}
	// Closes the rows if an assertion fails, so closing conn does not wait.
	defer rs.Close()
	types, err := rs.ColumnTypes()
	if err != nil {
		t.Fatalf("ColumnTypes: %v", err)
	}
	var names []string
	for _, ct := range types {
		names = append(names, ct.DatabaseTypeName())
	}
	if got := strings.Join(names, ","); got != "SET,MULTISET,SEQUENCE,INTEGER" {
		t.Fatalf("DatabaseTypeName = %s, want SET,MULTISET,SEQUENCE,INTEGER", got)
	}
	if rs.Next() {
		t.Fatalf("Next returned a row with collection values")
	}
	if err := rs.Err(); err == nil || !strings.Contains(err.Error(), `column "s": SET values are not supported`) {
		t.Fatalf("rows.Err = %v, want the unsupported SET error", err)
	}
	_ = rs.Close()

	// A collection of strings is also reported, not read as its encoded
	// bytes.
	var m interface{}
	err = conn.QueryRowContext(ctx, "SELECT m, x FROM "+tbl).Scan(&m, new(int))
	if err == nil || !strings.Contains(err.Error(), `column "m": MULTISET values are not supported`) {
		t.Fatalf("SELECT m, x = %#v, %v; want the unsupported MULTISET error", m, err)
	}

	// The same connection still works, and the other column reads correctly.
	var x int
	if err := conn.QueryRowContext(ctx, "SELECT x FROM "+tbl).Scan(&x); err != nil || x != 42 {
		t.Fatalf("SELECT x on the same connection = %d, %v; want 42", x, err)
	}
}
