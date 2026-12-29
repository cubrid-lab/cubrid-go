package cubrid

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Live tests for cases of the verification matrix in docs/DRIVER_CONTRACT.md,
// section 5.

// queryer is a *sql.DB or a *sql.Tx.
type queryer interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
	Prepare(query string) (*sql.Stmt, error)
}

// execWays are the ways to run a statement with arguments. They use different
// requests: PREPARE_AND_EXECUTE for a text without arguments, and PREPARE and
// EXECUTE for the others.
var execWays = map[string]func(q queryer, query string, args ...any) (sql.Result, error){
	"literals": func(q queryer, query string, args ...any) (sql.Result, error) {
		return q.Exec(withLiterals(query, args...))
	},
	"arguments": func(q queryer, query string, args ...any) (sql.Result, error) { return q.Exec(query, args...) },
	"prepared": func(q queryer, query string, args ...any) (sql.Result, error) {
		st, err := q.Prepare(query)
		if err != nil {
			return nil, err
		}
		defer st.Close()
		return st.Exec(args...)
	},
}

// withLiterals writes integer arguments into the text in place of their
// placeholders.
func withLiterals(query string, args ...any) string {
	for _, arg := range args {
		query = strings.Replace(query, "?", fmt.Sprint(arg), 1)
	}
	return query
}

// tableState reads the rows of a table with the INTEGER columns id and v, as in
// "1:7 2:0".
func tableState(t *testing.T, q queryer, table string) string {
	t.Helper()
	rows, err := q.Query("SELECT id, v FROM " + table + " ORDER BY id")
	if err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	defer rows.Close()
	var state []string
	for rows.Next() {
		var id, v int
		if err := rows.Scan(&id, &v); err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		state = append(state, fmt.Sprintf("%d:%d", id, v))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	return strings.Join(state, " ")
}

// TestRowsAffectedIntegration checks that RowsAffected is the number of rows
// that a statement changed, and that these rows did change.
func TestRowsAffectedIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	table := newOwnedTable(t, db, "affected", "id INT PRIMARY KEY, v INT")
	steps := []struct {
		query string
		args  []any
		want  int64
		state string
	}{
		{"INSERT INTO " + table + " VALUES (1, ?), (2, ?), (3, ?)", []any{0, 0, 0}, 3, "1:0 2:0 3:0"},
		{"INSERT INTO " + table + " SELECT id + ?, v FROM " + table + " WHERE id < ?", []any{3, 3}, 2, "1:0 2:0 3:0 4:0 5:0"},
		{"UPDATE " + table + " SET v = ? WHERE id <= ?", []any{7, 3}, 3, "1:7 2:7 3:7 4:0 5:0"},
		{"UPDATE " + table + " SET v = ? WHERE id = ?", []any{8, 5}, 1, "1:7 2:7 3:7 4:0 5:8"},
		{"UPDATE " + table + " SET v = ? WHERE id > ?", []any{9, 100}, 0, "1:7 2:7 3:7 4:0 5:8"},
		{"DELETE FROM " + table + " WHERE id > ?", []any{100}, 0, "1:7 2:7 3:7 4:0 5:8"},
		{"DELETE FROM " + table + " WHERE id = ?", []any{4}, 1, "1:7 2:7 3:7 5:8"},
		{"DELETE FROM " + table + " WHERE id > ?", []any{0}, 4, ""},
	}
	run := func(t *testing.T, q queryer, exec func(queryer, string, ...any) (sql.Result, error)) {
		for _, step := range steps {
			res, err := exec(q, step.query, step.args...)
			if err != nil {
				t.Fatalf("%s: %v", step.query, err)
			}
			if n, err := res.RowsAffected(); err != nil || n != step.want {
				t.Errorf("%s: RowsAffected = %d, %v; want %d", step.query, n, err, step.want)
			}
			if state := tableState(t, q, table); state != step.state {
				t.Fatalf("%s: rows %q, want %q", step.query, state, step.state)
			}
		}
	}
	for way, exec := range execWays {
		t.Run(way, func(t *testing.T) { run(t, db, exec) })
		t.Run(way+" in a transaction", func(t *testing.T) {
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			run(t, tx, exec)
		})
	}
}

// TestTransactionEndSeenByAnotherSessionIntegration lets a second session look
// at the table before and after the end of a transaction. A check through the
// same pool can read on the session of the transaction itself.
func TestTransactionEndSeenByAnotherSessionIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	observer := openIntegrationDB(t) // a pool of its own, so never the session of db
	for _, commit := range []bool{false, true} {
		for way, exec := range execWays {
			t.Run(fmt.Sprintf("commit=%t, %s", commit, way), func(t *testing.T) {
				table := newOwnedTable(t, db, "txend", "id INT PRIMARY KEY, v INT")
				if _, err := db.Exec("INSERT INTO " + table + " VALUES (1, 0), (2, 0), (3, 0)"); err != nil {
					t.Fatal(err)
				}
				const before, after = "1:0 2:0 3:0", "1:7 3:0 4:0"
				tx, err := db.Begin()
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback() // so that a failed check leaves no locks for the DROP
				for _, change := range []struct {
					query string
					args  []any
				}{
					{"INSERT INTO " + table + " VALUES (?, ?)", []any{4, 0}},
					{"UPDATE " + table + " SET v = ? WHERE id = ?", []any{7, 1}},
					{"DELETE FROM " + table + " WHERE id = ?", []any{2}},
				} {
					if _, err := exec(tx, change.query, change.args...); err != nil {
						t.Fatalf("%s: %v", change.query, err)
					}
				}
				if state := tableState(t, tx, table); state != after {
					t.Fatalf("inside the transaction: %q, want %q", state, after)
				}
				if state := tableState(t, observer, table); state != before {
					t.Fatalf("another session, before the end: %q, want %q", state, before)
				}
				want := before
				if commit {
					want, err = after, tx.Commit()
				} else {
					err = tx.Rollback()
				}
				if err != nil {
					t.Fatalf("end the transaction: %v", err)
				}
				if state := tableState(t, observer, table); state != want {
					t.Errorf("another session, after the end: %q, want %q", state, want)
				}
			})
		}
	}
}

// TestServerErrorInTransactionIntegration checks that a statement that the
// server refuses changes nothing and does not end the transaction: the work
// before and after it can still be committed or rolled back.
func TestServerErrorInTransactionIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	observer := openIntegrationDB(t)
	for _, commit := range []bool{false, true} {
		for way, exec := range execWays {
			t.Run(fmt.Sprintf("commit=%t, %s", commit, way), func(t *testing.T) {
				table := newOwnedTable(t, db, "txerror", "id INT PRIMARY KEY, v INT")
				tx, err := db.Begin()
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				insert := "INSERT INTO " + table + " VALUES (?, ?)"
				if _, err := exec(tx, insert, 1, 0); err != nil {
					t.Fatalf("first INSERT: %v", err)
				}
				for _, refused := range []struct {
					query string
					args  []any
				}{
					{insert, []any{1, 5}}, // duplicate key
					{"INSERT INTO " + table + " VALUES (?, 5), (?, 5)", []any{8, 1}},              // the second row is the duplicate
					{insert, []any{9, int64(math.MaxInt64)}},                                      // too large for INT
					{"INSERT INTO go_test_no_such_table_0000000000000000 VALUES (?)", []any{1}},   // unknown table
					{"UPDATE " + table + " SET v = 5, id = id + ? WHERE nocol = ?", []any{10, 1}}, // unknown column
				} {
					_, err := exec(tx, refused.query, refused.args...)
					var serverError *CubridError
					var lost *OperationalError
					if !errors.As(err, &serverError) || errors.As(err, &lost) {
						t.Fatalf("%s with %v: error %v, want one that the server sent", refused.query, refused.args, err)
					}
				}
				if _, err := exec(tx, insert, 2, 0); err != nil {
					t.Fatalf("INSERT after the errors: %v", err)
				}
				if state := tableState(t, tx, table); state != "1:0 2:0" {
					t.Fatalf("inside the transaction: %q, want the two accepted rows", state)
				}
				if state := tableState(t, observer, table); state != "" {
					t.Fatalf("another session, before the end: %q, want no rows; an error ended the transaction", state)
				}
				want := ""
				if commit {
					want, err = "1:0 2:0", tx.Commit()
				} else {
					err = tx.Rollback()
				}
				if err != nil {
					t.Fatalf("end the transaction: %v", err)
				}
				if state := tableState(t, observer, table); state != want {
					t.Errorf("another session, after the end: %q, want %q", state, want)
				}
			})
		}
	}
}

// sameValue compares a value that the driver returned with the wanted one.
func sameValue(got, want any) bool {
	if w, ok := want.(time.Time); ok {
		g, ok := got.(time.Time)
		return ok && g.Equal(w)
	}
	return reflect.DeepEqual(got, want)
}

// TestSmallestAndLargestValuesIntegration checks the ends of the range of each
// type, in both directions: a value that the server reads from SQL text is read
// through the driver, and a value that the driver binds is compared by the
// server. A round trip through the driver alone could hide two errors that
// cancel out.
//
// The TIMESTAMP rows need a session in UTC, as in the CI container.
func TestSmallestAndLargestValuesIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	columns := []string{
		"v_small SMALLINT", "v_int INT", "v_big BIGINT", "v_num NUMERIC(38,0)", "v_float FLOAT", "v_double DOUBLE",
		"v_char CHAR(5)", "v_str VARCHAR(11)", "v_bit BIT(3)", "v_bits BIT VARYING(16)", "v_enum ENUM('2','1')",
		"v_date DATE", "v_time TIME", "v_dt DATETIME", "v_ts TIMESTAMP", "v_dttz DATETIMETZ", "v_tstz TIMESTAMPTZ",
	}
	table := newOwnedTable(t, db, "limits", "k INT PRIMARY KEY, "+strings.Join(columns, ", "))

	utc := func(year int, month time.Month, day, hour, min, sec, ms int) time.Time {
		return time.Date(year, month, day, hour, min, sec, ms*int(time.Millisecond), time.UTC)
	}
	double := func(v float64) string { return strconv.FormatFloat(v, 'e', -1, 64) }
	const (
		minNormalFloat32 = 0x1p-126
		minNormalFloat64 = 0x1p-1022
	)
	digits := strings.Repeat("9", 38)
	const notBound = "not bound" // no Go value is sent as this type
	cases := []struct {
		column, literal string
		want, bind      any
	}{
		{"v_small", "-32768", int64(math.MinInt16), int64(math.MinInt16)},
		{"v_small", "32767", int64(math.MaxInt16), int64(math.MaxInt16)},
		{"v_int", "-2147483648", int64(math.MinInt32), int64(math.MinInt32)},
		{"v_int", "2147483647", int64(math.MaxInt32), int64(math.MaxInt32)},
		{"v_big", "-9223372036854775807 - 1", int64(math.MinInt64), int64(math.MinInt64)},
		{"v_big", "9223372036854775807", int64(math.MaxInt64), int64(math.MaxInt64)},
		{"v_num", "-" + digits, "-" + digits, "-" + digits},
		{"v_num", digits, digits, digits},
		{"v_float", double(-math.MaxFloat32), -math.MaxFloat32, -math.MaxFloat32},
		{"v_float", double(math.MaxFloat32), math.MaxFloat32, math.MaxFloat32},
		{"v_float", double(minNormalFloat32), minNormalFloat32, minNormalFloat32},
		{"v_double", double(-math.MaxFloat64), -math.MaxFloat64, -math.MaxFloat64},
		{"v_double", double(math.MaxFloat64), math.MaxFloat64, math.MaxFloat64},
		{"v_double", double(minNormalFloat64), minNormalFloat64, minNormalFloat64},

		// CHAR is padded to its length, VARCHAR is not.
		{"v_char", "''", "     ", ""},
		{"v_char", "'ab'", "ab   ", "ab"},
		{"v_char", "'abcde'", "abcde", "abcde"},
		{"v_str", "''", "", ""},
		{"v_str", "'ab'", "ab", "ab"},
		{"v_str", "'abcdefghijk'", "abcdefghijk", "abcdefghijk"},
		// 11 bytes: the length counts bytes in a database with a one-byte character set.
		{"v_str", "'한국어12'", "한국어12", "한국어12"},

		// The bits are left aligned in the bytes.
		{"v_bit", "B'101'", []byte{0xa0}, notBound},
		{"v_bits", "B'101'", []byte{0xa0}, notBound},
		{"v_bits", "X''", []byte{}, []byte{}},
		{"v_bits", "X'ff00'", []byte{0xff, 0}, []byte{0xff, 0}},

		// The label '1' has the index 2, and the label '2' the index 1.
		{"v_enum", "'2'", "2", "2"},
		{"v_enum", "'1'", "1", "1"},

		{"v_date", "DATE'0001-01-01'", utc(1, 1, 1, 0, 0, 0, 0), utc(1, 1, 1, 0, 0, 0, 0)},
		{"v_date", "DATE'9999-12-31'", utc(9999, 12, 31, 0, 0, 0, 0), utc(9999, 12, 31, 0, 0, 0, 0)},
		{"v_time", "TIME'00:00:00'", utc(0, 1, 1, 0, 0, 0, 0), "00:00:00"},
		{"v_time", "TIME'23:59:59'", utc(0, 1, 1, 23, 59, 59, 0), "23:59:59"},
		{"v_dt", "DATETIME'0001-01-01 00:00:00.000'", utc(1, 1, 1, 0, 0, 0, 0), utc(1, 1, 1, 0, 0, 0, 0)},
		{"v_dt", "DATETIME'9999-12-31 23:59:59.999'", utc(9999, 12, 31, 23, 59, 59, 999), utc(9999, 12, 31, 23, 59, 59, 999)},
		{"v_ts", "TIMESTAMP'1970-01-01 00:00:01'", utc(1970, 1, 1, 0, 0, 1, 0), utc(1970, 1, 1, 0, 0, 1, 0)},
		{"v_ts", "TIMESTAMP'2038-01-19 03:14:07'", utc(2038, 1, 19, 3, 14, 7, 0), utc(2038, 1, 19, 3, 14, 7, 0)},
		{"v_dttz", "DATETIMETZ'0001-01-01 00:00:00.000 +00:00'", utc(1, 1, 1, 0, 0, 0, 0), notBound},
		{"v_dttz", "DATETIMETZ'9999-12-31 23:59:59.999 +14:00'", utc(9999, 12, 31, 9, 59, 59, 999), notBound},
		{"v_tstz", "TIMESTAMPTZ'1970-01-01 00:00:01 +00:00'", utc(1970, 1, 1, 0, 0, 1, 0), notBound},
		{"v_tstz", "TIMESTAMPTZ'2038-01-19 03:14:07 +00:00'", utc(2038, 1, 19, 3, 14, 7, 0), notBound},
	}
	key := 0
	read := func(t *testing.T, column string, want any) {
		t.Helper()
		query := "SELECT " + column + ", k FROM " + table + " WHERE k = "
		for way, row := range map[string]*sql.Row{
			"text": db.QueryRow(query + strconv.Itoa(key)), "arguments": db.QueryRow(query+"?", key),
		} {
			var got any
			var k int
			if err := row.Scan(&got, &k); err != nil {
				t.Errorf("read, %s: %v", way, err)
			} else if !sameValue(got, want) || k != key {
				t.Errorf("read, %s: %#v and k = %d, want %#v and %d", way, got, k, want, key)
			}
		}
	}
	for _, tc := range cases {
		t.Run(tc.column+" "+tc.literal, func(t *testing.T) {
			key++
			if _, err := db.Exec(fmt.Sprintf("INSERT INTO %s (k, %s) VALUES (%d, %s)", table, tc.column, key, tc.literal)); err != nil {
				t.Fatalf("INSERT of the literal: %v", err)
			}
			read(t, tc.column, tc.want)
			if tc.bind == notBound {
				return
			}
			key++
			if _, err := db.Exec("INSERT INTO "+table+" (k, "+tc.column+") VALUES (?, ?)", key, tc.bind); err != nil {
				t.Fatalf("INSERT of the bound value: %v", err)
			}
			var equal int
			if err := db.QueryRow(fmt.Sprintf("SELECT COUNT(*) FROM %s WHERE k = %d AND %s = %s", table, key, tc.column, tc.literal)).Scan(&equal); err != nil || equal != 1 {
				t.Errorf("the server says that the bound %#v is not %s: %d rows, %v", tc.bind, tc.literal, equal, err)
			}
			read(t, tc.column, tc.want)
		})
	}

	// NULL is nil for each type, and never a zero value.
	t.Run("NULL", func(t *testing.T) {
		key++
		if _, err := db.Exec("INSERT INTO "+table+" (k) VALUES (?)", key); err != nil {
			t.Fatal(err)
		}
		for _, column := range columns {
			read(t, strings.Fields(column)[0], nil)
		}
	})
}

// TestJSONValuesIntegration checks that a JSON column is read as JSON text with
// the same content, whether it was stored from SQL text or from a bound string,
// and that the server parsed that string.
func TestJSONValuesIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	table := newOwnedTable(t, db, "json", "k INT PRIMARY KEY, j JSON")
	const document = `{"list": [1, -2.5, true, null, "it's"], "empty": {}}`
	if _, err := db.Exec("INSERT INTO " + table + " VALUES (1, '" + strings.ReplaceAll(document, "'", "''") + "')"); err != nil {
		t.Fatalf("INSERT of the literal: %v", err)
	}
	if _, err := db.Exec("INSERT INTO "+table+" VALUES (?, ?)", 2, document); err != nil {
		t.Fatalf("INSERT of the bound string: %v", err)
	}
	if _, err := db.Exec("INSERT INTO "+table+" VALUES (?, ?)", 3, nil); err != nil {
		t.Fatalf("INSERT of NULL: %v", err)
	}
	var want any
	if err := json.Unmarshal([]byte(document), &want); err != nil {
		t.Fatal(err)
	}
	for k := 1; k <= 2; k++ {
		var value any
		var members, elements int
		if err := db.QueryRow("SELECT j, JSON_LENGTH(j), JSON_LENGTH(j, '$.list') FROM "+table+" WHERE k = ?", k).
			Scan(&value, &members, &elements); err != nil {
			t.Fatalf("row %d: %v", k, err)
		}
		text, ok := value.(string)
		if !ok {
			t.Fatalf("row %d: read %#v, want a string", k, value)
		}
		var got any
		if err := json.Unmarshal([]byte(text), &got); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("row %d: read %s, %v; want %s", k, text, err, document)
		}
		if members != 2 || elements != 5 {
			t.Errorf("row %d: the server counts %d members and %d list elements, want 2 and 5", k, members, elements)
		}
	}
	var null any = "not read"
	if err := db.QueryRow("SELECT j FROM " + table + " WHERE k = 3").Scan(&null); err != nil || null != nil {
		t.Errorf("NULL: read %#v, %v; want nil", null, err)
	}
}
