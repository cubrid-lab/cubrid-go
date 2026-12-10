package cubrid

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

// Tests for issue #105: each row cell is prefixed with its size, and the
// decoder must consume exactly that many bytes. A cell whose bytes do not
// match its column type must fail the reply instead of shifting every later
// cell, and only size -1 marks NULL.

// rowBytes builds one row (row index, OID, then each cell as given).
func rowBytes(cells ...[]byte) []byte {
	w := newPacketWriter()
	w.writeInt(1)                          // row index
	w.writeRawBytes(make([]byte, SizeOID)) // OID
	for _, c := range cells {
		w.writeRawBytes(c)
	}
	return w.toBytes()
}

// cell returns a size-prefixed cell holding payload.
func cell(payload []byte) []byte {
	w := newPacketWriter()
	w.writeInt(int32(len(payload))) // #nosec G115 -- small test payloads
	w.writeRawBytes(payload)
	return w.toBytes()
}

// cellSize returns a cell whose size field is size, followed by payload.
func cellSize(size int32, payload []byte) []byte {
	w := newPacketWriter()
	w.writeInt(size)
	w.writeRawBytes(payload)
	return w.toBytes()
}

func intBytes(v int32) []byte {
	w := newPacketWriter()
	w.writeInt(v)
	return w.toBytes()
}

func TestRowCellSizeMismatchIsMalformed(t *testing.T) {
	intCols := []ColumnMetaData{{ColumnType: TypeInt, Name: "s"}, {ColumnType: TypeInt, Name: "x"}}
	for _, tc := range []struct {
		name string
		row  []byte
	}{
		// A SET(INT) {1,2,3} cell as CUBRID 11.4 sends it for a column the
		// driver records as INTEGER: element type, count, three INT elements.
		{"INT column holding a larger cell", rowBytes(
			cell(append(append([]byte{TypeInt}, intBytes(3)...),
				append(append(cell(intBytes(1)), cell(intBytes(2))...), cell(intBytes(3))...)...)),
			cell(intBytes(42)))},
		{"INT column with a 2-byte cell", rowBytes(cell([]byte{0, 1}), cell(intBytes(42)))},
		{"INT column with an empty cell", rowBytes(cell(nil), cell(intBytes(42)))},
		{"size -2", rowBytes(cellSize(-2, nil), cell(intBytes(42)))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := newPacketReader(tc.row)
			rows := parseRowData(reader, 1, intCols, StmtSelect)
			if !errors.Is(reader.err, errMalformedReply) {
				t.Fatalf("parseRowData = %#v, err %v; want an error wrapping errMalformedReply", rows, reader.err)
			}
		})
	}
}

// TestRowCellTypeByte covers cells that carry their own type byte (a CALL
// result, or a column whose type is NULL). Their size includes the type byte.
func TestRowCellTypeByte(t *testing.T) {
	cols := []ColumnMetaData{{ColumnType: TypeNull, Name: "v"}, {ColumnType: TypeInt, Name: "x"}}
	parse := func(c []byte) ([]interface{}, error) {
		reader := newPacketReader(rowBytes(c, cell(intBytes(42))))
		rows := parseRowData(reader, 1, cols, StmtSelect)
		if reader.err != nil {
			return nil, reader.err
		}
		return rows[0], nil
	}
	for _, tc := range []struct {
		name string
		cell []byte
		want interface{}
	}{
		{"size -1 is NULL", cellSize(-1, nil), nil},
		{"size 0 is NULL", cell(nil), nil},
		{"only the type byte is NULL", cell([]byte{TypeInt}), nil},
		{"type byte and INT", cell(append([]byte{TypeInt}, intBytes(7)...)), int64(7)},
	} {
		row, err := parse(tc.cell)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if row[0] != tc.want || row[1] != int64(42) {
			t.Fatalf("%s: row = %#v, want %#v, 42", tc.name, row, tc.want)
		}
	}
	for _, tc := range []struct {
		name string
		cell []byte
	}{
		{"size -2", cellSize(-2, nil)},
		{"type byte and a 2-byte INT", cell([]byte{TypeInt, 0, 7})},
	} {
		if _, err := parse(tc.cell); !errors.Is(err, errMalformedReply) {
			t.Fatalf("%s: err = %v, want an error wrapping errMalformedReply", tc.name, err)
		}
	}
	// A CALL result uses the same layout for every column type.
	reader := newPacketReader(rowBytes(cell(append([]byte{TypeInt}, intBytes(7)...))))
	rows := parseRowData(reader, 1, []ColumnMetaData{{ColumnType: TypeString, Name: "out"}}, StmtCallSP)
	if reader.err != nil || rows[0][0] != int64(7) {
		t.Fatalf("CALL cell = %#v, %v; want 7", rows, reader.err)
	}
}

func TestRowCellSizeExact(t *testing.T) {
	// An unknown type is kept as its raw bytes, and the next cell is read
	// from the right offset.
	cols := []ColumnMetaData{{ColumnType: 31, Name: "tz"}, {ColumnType: TypeInt, Name: "x"}}
	reader := newPacketReader(rowBytes(cell([]byte("2020-01-02\x00")), cell(intBytes(42))))
	rows := parseRowData(reader, 1, cols, StmtSelect)
	if reader.err != nil {
		t.Fatalf("parseRowData: %v", reader.err)
	}
	if got, ok := rows[0][0].([]byte); !ok || !bytes.Equal(got, []byte("2020-01-02\x00")) {
		t.Fatalf("unknown type cell = %#v", rows[0][0])
	}
	if rows[0][1] != int64(42) {
		t.Fatalf("x = %#v, want 42", rows[0][1])
	}

	// Size -1 is NULL; size 0 is an empty, non-NULL value. CUBRID 11.4 sends
	// size 0 for an empty BIT VARYING value.
	cols = []ColumnMetaData{
		{ColumnType: TypeVarBit, Name: "empty"},
		{ColumnType: TypeVarBit, Name: "null"},
		{ColumnType: TypeString, Name: "s"},
	}
	reader = newPacketReader(rowBytes(cell(nil), cellSize(-1, nil), cell([]byte("ab\x00"))))
	rows = parseRowData(reader, 1, cols, StmtSelect)
	if reader.err != nil {
		t.Fatalf("parseRowData: %v", reader.err)
	}
	if got, ok := rows[0][0].([]byte); !ok || got == nil || len(got) != 0 {
		t.Fatalf("empty BIT VARYING = %#v, want a non-nil empty []byte", rows[0][0])
	}
	if rows[0][1] != nil {
		t.Fatalf("size -1 = %#v, want nil", rows[0][1])
	}
	if rows[0][2] != "ab" {
		t.Fatalf("s = %#v, want \"ab\"", rows[0][2])
	}
}

// TestRowCellSizesIntegration checks against a live server that every cell
// is read at its declared size: values of each fixed-size type, followed by an
// INTEGER that must still read 42, an empty BIT VARYING (size 0) that is an
// empty value and not NULL, and a collection, which the driver does not
// decode: reading it must fail instead of shifting the column after it.
func TestRowCellSizesIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db := openIntegrationDB(t)

	var (
		small, i, big, x int64
		f, d, m          float64
		dt, tm, ts, dtm  time.Time
		empty, null      []byte
		n                string
	)
	err := db.QueryRow(`SELECT CAST(1 AS SMALLINT), CAST(2 AS INT), CAST(3 AS BIGINT),
		CAST(1.5 AS FLOAT), CAST(2.5 AS DOUBLE), CAST(3.5 AS MONETARY), CAST(1.25 AS NUMERIC(10,2)),
		DATE'2020-01-02', TIME'01:02:03', TIMESTAMP'2020-01-02 01:02:03',
		DATETIME'2020-01-02 01:02:03.004',
		CAST(X'' AS BIT VARYING(8)), CAST(NULL AS BIT VARYING(8)), 42`).Scan(
		&small, &i, &big, &f, &d, &m, &n, &dt, &tm, &ts, &dtm, &empty, &null, &x)
	if err != nil {
		t.Fatalf("SELECT: %v", err)
	}
	if small != 1 || i != 2 || big != 3 || f != 1.5 || d != 2.5 || m != 3.5 || n != "1.25" || x != 42 {
		t.Fatalf("got %d %d %d %v %v %v %q x=%d", small, i, big, f, d, m, n, x)
	}
	if dt.Day() != 2 || tm.Second() != 3 || ts.Hour() != 1 || dtm.Nanosecond() != 4000000 {
		t.Fatalf("got %v %v %v %v", dt, tm, ts, dtm)
	}
	if empty == nil || len(empty) != 0 {
		t.Fatalf("empty BIT VARYING = %#v, want a non-nil empty []byte", empty)
	}
	if null != nil {
		t.Fatalf("NULL BIT VARYING = %#v, want nil", null)
	}

	// A collection literal is a SEQUENCE. The driver does not decode
	// collections; the value must be reported as unsupported, not read as
	// its element type and not shift the column after it.
	err = db.QueryRow("SELECT {1,2,3}, 42").Scan(new(interface{}), new(int64))
	if err == nil || !strings.Contains(err.Error(), "SEQUENCE values are not supported") {
		t.Fatalf("SELECT {1,2,3}, 42: err = %v; want the unsupported SEQUENCE error", err)
	}
}
