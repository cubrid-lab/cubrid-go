package cubrid

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
)

// TestRemainingValuesIntegration checks the types and limits that
// TestSmallestAndLargestValuesIntegration leaves out, and NULL in the columns
// whose other values the driver refuses to read.
func TestRemainingValuesIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	columns := []string{
		"v_nchar NCHAR(5)", "v_nstr NCHAR VARYING(11)", "v_money MONETARY", "v_tsltz TIMESTAMPLTZ", "v_dtltz DATETIMELTZ",
		"v_blob BLOB", "v_clob CLOB", "v_set SET(INT)", "v_multiset MULTISET(INT)", "v_sequence SEQUENCE(INT)", "v_json JSON",
	}
	table := newOwnedTable(t, db, "values", "k INT PRIMARY KEY, "+strings.Join(columns, ", "))
	utc := func(year int, month time.Month, day, hour, min, sec, ms int) time.Time {
		return time.Date(year, month, day, hour, min, sec, ms*int(time.Millisecond), time.UTC)
	}
	key := 0
	for _, tc := range []struct {
		column, literal string
		want            any
	}{
		{"v_nchar", "N'ab'", "ab   "},
		{"v_nchar", "N'abcde'", "abcde"},
		{"v_nstr", "N''", ""},
		{"v_nstr", "N'abcdefghijk'", "abcdefghijk"},
		{"v_money", "-1.25", -1.25},
		{"v_money", "1.7976931348623157e+308", math.MaxFloat64},
		{"v_money", "-1.7976931348623157e+308", -math.MaxFloat64},
		{"v_tsltz", "TIMESTAMPLTZ'1970-01-01 00:00:01 +00:00'", utc(1970, 1, 1, 0, 0, 1, 0)},
		{"v_tsltz", "TIMESTAMPLTZ'2038-01-19 03:14:07 +00:00'", utc(2038, 1, 19, 3, 14, 7, 0)},
		{"v_dtltz", "DATETIMELTZ'0001-01-02 00:00:00.000 +00:00'", utc(1, 1, 2, 0, 0, 0, 0)},
		{"v_dtltz", "DATETIMELTZ'9999-12-31 09:59:59.999 +00:00'", utc(9999, 12, 31, 9, 59, 59, 999)},
	} {
		t.Run(tc.column+" "+tc.literal, func(t *testing.T) {
			key++
			if _, err := db.Exec(fmt.Sprintf("INSERT INTO %s (k, %s) VALUES (%d, %s)", table, tc.column, key, tc.literal)); err != nil {
				t.Fatalf("INSERT: %v", err)
			}
			var got any
			var k int
			if err := db.QueryRow("SELECT "+tc.column+", k FROM "+table+" WHERE k = ?", key).Scan(&got, &k); err != nil {
				t.Fatalf("read: %v", err)
			}
			if !sameValue(got, tc.want) || k != key {
				t.Errorf("read %#v and k = %d, want %#v and %d", got, k, tc.want, key)
			}
		})
	}
	t.Run("NULL", func(t *testing.T) {
		key++
		if _, err := db.Exec("INSERT INTO "+table+" (k) VALUES (?)", key); err != nil {
			t.Fatal(err)
		}
		for _, column := range columns {
			name := strings.Fields(column)[0]
			var got any = "not read"
			var k int
			if err := db.QueryRow("SELECT "+name+", k FROM "+table+" WHERE k = ?", key).Scan(&got, &k); err != nil || got != nil || k != key {
				t.Errorf("%s: %#v and k = %d, %v; want nil and %d", name, got, k, err, key)
			}
		}
	})
}

// TestSessionTimeZoneIntegration reads times in a session whose time
// zone is not UTC. Types with a zone keep the instant; the others are the
// fields that the server shows in the session, as the driver contract says.
func TestSessionTimeZoneIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	ctx := context.Background()
	db := openIntegrationDB(t)
	table := newOwnedTable(t, db, "zone", "ts TIMESTAMP, dt DATETIME, tstz TIMESTAMPTZ, tsltz TIMESTAMPLTZ, dttz DATETIMETZ, dtltz DATETIMELTZ")
	session, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Dropped and not reused: the session keeps its time zone.
	defer func() { _ = session.Raw(func(any) error { return driver.ErrBadConn }) }()
	if _, err := session.ExecContext(ctx, "SET TIME ZONE '+09:00'"); err != nil {
		t.Fatal(err)
	}
	if _, err := session.ExecContext(ctx, "INSERT INTO "+table+" VALUES (TIMESTAMP'2026-02-28 01:02:03', DATETIME'2026-02-28 01:02:03.004', "+
		"TIMESTAMPTZ'2026-02-28 01:02:03 +09:00', TIMESTAMPLTZ'2026-02-28 01:02:03 +09:00', "+
		"DATETIMETZ'2026-02-28 01:02:03.004 +09:00', DATETIMELTZ'2026-02-28 01:02:03.004 +09:00')"); err != nil {
		t.Fatal(err)
	}
	seoul := time.FixedZone("", 9*60*60)
	want := []time.Time{
		time.Date(2026, 2, 28, 1, 2, 3, 0, time.UTC), time.Date(2026, 2, 28, 1, 2, 3, 4e6, time.UTC),
		time.Date(2026, 2, 28, 1, 2, 3, 0, seoul), time.Date(2026, 2, 28, 1, 2, 3, 0, seoul),
		time.Date(2026, 2, 28, 1, 2, 3, 4e6, seoul), time.Date(2026, 2, 28, 1, 2, 3, 4e6, seoul),
	}
	read := func(row *sql.Row) []time.Time {
		got := make([]time.Time, len(want))
		if err := row.Scan(&got[0], &got[1], &got[2], &got[3], &got[4], &got[5]); err != nil {
			t.Fatal(err)
		}
		return got
	}
	for i, got := range read(session.QueryRowContext(ctx, "SELECT * FROM "+table)) {
		if !got.Equal(want[i]) {
			t.Errorf("column %d: %v, want %v", i+1, got, want[i])
		}
	}
}

// TestLongValuesIntegration sends and reads strings that need many network
// reads.
//
// Larger values need much memory in the server process of the session, which is
// then replaced between two requests of a later test ("CAS MEMORY USAGE ... HAS
// EXCEEDED MAX SIZE" in its log).
func TestLongValuesIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	table := newOwnedTable(t, db, "long", "k INT PRIMARY KEY, s STRING, b BIT VARYING")
	for k, size := range []int{16 << 10, 1 << 20, 4 << 20} {
		text := strings.Repeat("0123456789abcde\n", size/16)
		if _, err := db.Exec("INSERT INTO "+table+" VALUES (?, ?, ?)", k, text, []byte(text)); err != nil {
			t.Fatalf("%d bytes: INSERT: %v", size, err)
		}
		var s string
		var b []byte
		var n int
		if err := db.QueryRow("SELECT s, b, OCTET_LENGTH(s) FROM "+table+" WHERE k = ?", k).Scan(&s, &b, &n); err != nil {
			t.Fatalf("%d bytes: read: %v", size, err)
		}
		if s != text || string(b) != text || n != size {
			t.Errorf("%d bytes: read %d and %d bytes, and the server has %d; want the same content", size, len(s), len(b), n)
		}
	}
}

// TestComparisonsWithArgumentsIntegration checks the ways that the API
// reference gives to compare a CHAR column with a list of arguments, and a FLOAT
// column with an argument. The plain forms, c IN (?, ?) and f = ?, give other
// results than the same values written into the SQL: the server does so for a
// bound value, also with the official JDBC driver.
func TestComparisonsWithArgumentsIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	table := newOwnedTable(t, db, "compare", "c CHAR(5), v VARCHAR(5), f FLOAT")
	if _, err := db.Exec("INSERT INTO " + table + " VALUES ('ab', 'ab', 1.1), ('10', '10', 2.5), ('abcde', 'abcde', 2.5)"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		where string
		args  []any
		want  int
	}{
		{"c = ?", []any{"ab"}, 1},
		{"v IN (?, ?)", []any{"ab", "10"}, 2},
		{"v NOT IN (?, ?)", []any{"ab", "10"}, 1},
		{"c IN (?, ?)", []any{"ab   ", "10   "}, 2},
		{"c NOT IN (?, ?)", []any{"ab   ", "10   "}, 1},
		{"RTRIM(c) IN (?, ?)", []any{"ab", "10"}, 2},
		{"RTRIM(c) NOT IN (?, ?)", []any{"ab", "10"}, 1},
		{"c IN (CAST(? AS CHAR(5)), CAST(? AS CHAR(5)))", []any{"ab", "10"}, 2},
		{"c NOT IN (CAST(? AS CHAR(5)), CAST(? AS CHAR(5)))", []any{"ab", "10"}, 1},
		{"f = CAST(? AS FLOAT)", []any{1.1}, 1},
		{"f = ?", []any{float32(1.1)}, 1},
	} {
		var got int
		if err := db.QueryRow("SELECT COUNT(*) FROM "+table+" WHERE "+tc.where, tc.args...).Scan(&got); err != nil || got != tc.want {
			t.Errorf("%s with %q: %d rows, %v; want %d", tc.where, tc.args, got, err, tc.want)
		}
	}
}
