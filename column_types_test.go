package cubrid

import (
	"database/sql"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

// describeColumns formats the metadata that database/sql reports for each
// column of rs, one line per column.
func describeColumns(t *testing.T, rs *sql.Rows) []string {
	t.Helper()
	types, err := rs.ColumnTypes()
	if err != nil {
		t.Fatalf("ColumnTypes: %v", err)
	}
	var out []string
	for _, ct := range types {
		length, okLength := ct.Length()
		precision, scale, okDecimal := ct.DecimalSize()
		nullable, okNullable := ct.Nullable()
		out = append(out, fmt.Sprintf("%s %s length=%d,%t decimal=%d,%d,%t nullable=%t,%t", ct.DatabaseTypeName(),
			ct.ScanType(), length, okLength, precision, scale, okDecimal, nullable, okNullable))
	}
	return out
}

// The metadata byte that follows the table name is 1 for a NOT NULL column.
func TestColumnMetadataNullableByte(t *testing.T) {
	for _, tc := range []struct {
		notNull byte
		want    bool
	}{{notNull: 0, want: true}, {notNull: 1, want: false}} {
		w := newPacketWriter()
		w.writeByte(TypeInt)
		w.writeShort(0)
		w.writeInt(10)
		for _, s := range []string{"c", "", "t"} {
			w.writeInt(int32(len(s) + 1)) // #nosec G115 -- short test names
			w.writeRawBytes(append([]byte(s), 0))
		}
		w.writeByte(tc.notNull)
		w.writeInt(0)
		w.writeFiller(7)
		reader := newPacketReader(w.toBytes())
		cols := parseColumnMetadata(reader, 1)
		if reader.err != nil {
			t.Fatal(reader.err)
		}
		if cols[0].IsNullable != tc.want {
			t.Errorf("byte %d: IsNullable = %t, want %t", tc.notNull, cols[0].IsNullable, tc.want)
		}
	}
}

func TestColumnTypeNullableUnknownWhenStatementMayAddNulls(t *testing.T) {
	for query, wantOK := range map[string]bool{
		"SELECT id FROM t":                                   true,
		"SELECT id FROM t WHERE (a + 1) > 2":                 true,
		"SELECT id FROM joined":                              true,
		"SELECT b.id FROM a LEFT OUTER\njoin b ON a.x = b.x": false,
		"SELECT b.id FROM a, b WHERE a.x = b.x(+)":           false,
		"SELECT b.id FROM a, b WHERE a.x = b.x ( + /*o*/ )":  false,
		"SELECT id FROM t GROUP BY id WITH ROLLUP":           false,
	} {
		r := &rows{query: query, columns: []ColumnMetaData{
			{ColumnType: TypeInt, TableName: "t"}, {ColumnType: TypeInt, TableName: "t", IsNullable: true},
		}}
		if nullable, ok := r.ColumnTypeNullable(0); nullable || ok != wantOK {
			t.Errorf("%s: NOT NULL column = %t, %t; want false, %t", query, nullable, ok, wantOK)
		}
		if nullable, ok := r.ColumnTypeNullable(1); !nullable || !ok {
			t.Errorf("%s: nullable column = %t, %t; want true, true", query, nullable, ok)
		}
	}
}

func TestColumnTypeOutOfRangeAndPerValueTypes(t *testing.T) {
	r := &rows{columns: []ColumnMetaData{{ColumnType: TypeInt}}, stmtType: StmtSelect}
	for _, i := range []int{-1, 1} {
		if _, ok := r.ColumnTypeLength(i); ok {
			t.Errorf("ColumnTypeLength(%d) ok", i)
		}
		if _, ok := r.ColumnTypeNullable(i); ok {
			t.Errorf("ColumnTypeNullable(%d) ok", i)
		}
		if _, _, ok := r.ColumnTypePrecisionScale(i); ok {
			t.Errorf("ColumnTypePrecisionScale(%d) ok", i)
		}
		if got := r.ColumnTypeScanType(i); got != scanTypeAny {
			t.Errorf("ColumnTypeScanType(%d) = %v", i, got)
		}
	}
	if got := r.ColumnTypeScanType(0); got != scanTypeInt64 {
		t.Errorf("INTEGER scan type = %v", got)
	}
	r.stmtType = StmtCallSP
	if got := r.ColumnTypeScanType(0); got != scanTypeAny {
		t.Errorf("CALL scan type = %v, want interface{}", got)
	}
}

func TestIntegrationColumnTypes(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db := openIntegrationDB(t)
	tbl := newOwnedTable(t, db, "coltypes", `id INT PRIMARY KEY, n NUMERIC(10,2) NOT NULL, v VARCHAR(20),
		c CHAR(5) NOT NULL, si SMALLINT, b BIGINT, f FLOAT, d DOUBLE, bt BIT(12), bv BIT VARYING(100),
		dt DATE, tm TIME, ts TIMESTAMP, dtm DATETIME, tz DATETIMETZ, e ENUM('a','b'), bl BLOB, st SET(INT)`)

	const none = "length=0,false decimal=0,0,false"
	for _, tc := range []struct {
		query string
		want  []string
	}{
		{"SELECT * FROM " + tbl, []string{
			"INTEGER int64 " + none + " nullable=false,true",
			"NUMERIC string length=0,false decimal=10,2,true nullable=false,true",
			"VARCHAR string length=20,true decimal=0,0,false nullable=true,true",
			"CHAR string length=5,true decimal=0,0,false nullable=false,true",
			"SMALLINT int64 " + none + " nullable=true,true",
			"BIGINT int64 " + none + " nullable=true,true",
			"FLOAT float64 " + none + " nullable=true,true",
			"DOUBLE float64 " + none + " nullable=true,true",
			"BIT []uint8 length=12,true decimal=0,0,false nullable=true,true",
			"BIT VARYING []uint8 length=100,true decimal=0,0,false nullable=true,true",
			"DATE time.Time " + none + " nullable=true,true",
			"TIME time.Time " + none + " nullable=true,true",
			"TIMESTAMP time.Time " + none + " nullable=true,true",
			"DATETIME time.Time " + none + " nullable=true,true",
			"DATETIMETZ time.Time " + none + " nullable=true,true",
			"ENUM string " + none + " nullable=true,true",
			"BLOB interface {} " + none + " nullable=true,true",
			"SET interface {} " + none + " nullable=true,true",
		}},
		// Not COUNT(*): it is INTEGER on CUBRID 10.2 and 11.0 and BIGINT on 11.2 and 11.4.
		{"SELECT MAX(b), v || 'x', NULL, MAX(n) FROM " + tbl + " GROUP BY v", []string{
			"BIGINT int64 " + none + " nullable=false,false",
			"VARCHAR string " + none + " nullable=false,false",
			"NULL interface {} " + none + " nullable=false,false",
			"NUMERIC string length=0,false decimal=10,2,true nullable=false,false",
		}},
	} {
		rs, err := db.Query(tc.query)
		if err != nil {
			t.Fatalf("%s: %v", tc.query, err)
		}
		got := describeColumns(t, rs)
		if err := rs.Close(); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s:\ngot  %q\nwant %q", tc.query, got, tc.want)
		}
	}

	// Each statement returns NULL for the NOT NULL column id, which the server
	// still marks as not null.
	if _, err := db.Exec("INSERT INTO " + tbl + " (id, n, c) VALUES (7, 1, 'c')"); err != nil {
		t.Fatalf("INSERT: %v", err)
	}
	for _, query := range []string{
		"SELECT b.id FROM " + tbl + " a LEFT JOIN " + tbl + " b ON b.id = a.id + 1",
		"SELECT id FROM " + tbl + " GROUP BY id WITH ROLLUP HAVING id IS NULL",
	} {
		// With an argument the statement is prepared first, on another code path.
		for _, args := range [][]interface{}{nil, {1}} {
			q := query
			if args != nil {
				q = strings.Replace(query, "SELECT ", "SELECT ?, ", 1)
			}
			rs, err := db.Query(q, args...)
			if err != nil {
				t.Fatalf("%s: %v", q, err)
			}
			types, err := rs.ColumnTypes()
			if err != nil {
				t.Fatal(err)
			}
			last := types[len(types)-1]
			if nullable, ok := last.Nullable(); ok {
				t.Errorf("%s: Nullable = %t, true; want unknown", q, nullable)
			}
			sawNull := false
			for rs.Next() {
				values := make([]interface{}, len(types))
				dest := make([]interface{}, len(types))
				for i := range values {
					dest[i] = &values[i]
				}
				if err := rs.Scan(dest...); err != nil {
					t.Fatal(err)
				}
				sawNull = sawNull || values[len(values)-1] == nil
			}
			if err := rs.Err(); err != nil || !sawNull {
				t.Errorf("%s: NULL in id = %t, err = %v; want a NULL", q, sawNull, err)
			}
			_ = rs.Close()
		}
	}
	if _, err := db.Exec("DELETE FROM " + tbl); err != nil {
		t.Fatal(err)
	}

	// ScanType is the type of the values that a row actually holds.
	if _, err := db.Exec("INSERT INTO " + tbl + ` (id, n, v, c, si, b, f, d, bt, bv, dt, tm, ts, dtm, tz, e)
		VALUES (1, 1.25, 'v', 'c', 2, 3, 4.5, 5.5, B'1', X'ff', DATE'2024-01-02', TIME'03:04:05',
		TIMESTAMP'2024-01-02 03:04:05', DATETIME'2024-01-02 03:04:05.678',
		DATETIMETZ'2024-01-02 03:04:05.678 +09:00', 'a')`); err != nil {
		t.Fatalf("INSERT: %v", err)
	}
	rs, err := db.Query("SELECT id, n, v, c, si, b, f, d, bt, bv, dt, tm, ts, dtm, tz, e FROM " + tbl)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	types, err := rs.ColumnTypes()
	if err != nil {
		t.Fatal(err)
	}
	values := make([]interface{}, len(types))
	dest := make([]interface{}, len(types))
	for i := range values {
		dest[i] = &values[i]
	}
	if !rs.Next() {
		t.Fatalf("no row: %v", rs.Err())
	}
	if err := rs.Scan(dest...); err != nil {
		t.Fatal(err)
	}
	for i, ct := range types {
		if got := reflect.TypeOf(values[i]); got != ct.ScanType() {
			t.Errorf("%s: row holds %v, ScanType is %v", ct.Name(), got, ct.ScanType())
		}
	}
}
