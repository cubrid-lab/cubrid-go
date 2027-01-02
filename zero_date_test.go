package cubrid

import (
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestReadCellZeroDateWrongSize(t *testing.T) {
	for _, c := range []struct {
		colType int
		size    int
	}{
		{TypeDate, 5},
		{TypeDate, 7},
		{TypeTimestamp, 11},
		{TypeTimestamp, 13},
		{TypeDatetime, 6}, // Only the year, month and day.
		{TypeDatetime, 13},
		{TypeDatetime, 15},
	} {
		reader := newPacketReader(make([]byte, c.size))
		got := readCell(reader, c.colType, c.size, 0)
		if !errors.Is(reader.err, errMalformedReply) {
			t.Errorf("%s with %d bytes: got %v, err %v; want errMalformedReply", typeName(c.colType), c.size, got, reader.err)
		}
	}
}

func TestReadCellRejectsZeroDate(t *testing.T) {
	for _, c := range []struct {
		colType int
		cell    []byte
	}{
		{TypeDate, make([]byte, 6)},
		{TypeTimestamp, make([]byte, 12)},
		{TypeDatetime, make([]byte, 14)},
		{TypeTimestampTZ, zonedCell("UTC UTC", 0, 0, 0, 0, 0, 0)},
		{TypeTimestampLTZ, zonedCell("+09:00", 0, 0, 0, 0, 0, 0)},
		{TypeDatetimeTZ, zonedCell("Asia/Seoul KST", 0, 0, 0, 0, 0, 0, 0)},
		{TypeDatetimeLTZ, zonedCell("UTC UTC", 0, 0, 0, 0, 0, 0, 0)},
	} {
		// The value after the cell must still be read from its own bytes.
		reader := newPacketReader(append(append([]byte{}, c.cell...), 7))
		got, ok := readCell(reader, c.colType, len(c.cell), 0).(undecodableValue)
		if !ok || !strings.Contains(string(got), "zero date") || reader.err != nil {
			t.Errorf("%s: got %v, err %v; want the zero date error", typeName(c.colType), got, reader.err)
		}
		if next := reader.parseByte(); next != 7 {
			t.Errorf("%s: next byte = %d, want 7", typeName(c.colType), next)
		}
	}
}

func TestReadCellKeepsRealDatesNearZero(t *testing.T) {
	w := newPacketWriter()
	for _, f := range []int16{1, 1, 1} {
		w.writeShort(f)
	}
	got := readCell(newPacketReader(w.toBytes()), TypeDate, 6, 0)
	if want := time.Date(1, 1, 1, 0, 0, 0, 0, time.UTC); got != want {
		t.Errorf("DATE 0001-01-01 = %v, want %v", got, want)
	}
	// Midnight is all zero bytes, but TIME has no date.
	got = readCell(newPacketReader(make([]byte, 6)), TypeTime, 6, 0)
	if want := time.Date(0, 1, 1, 0, 0, 0, 0, time.UTC); got != want {
		t.Errorf("TIME 00:00:00 = %v, want %v", got, want)
	}
}

// TestZeroDateIntegration checks, on a live server, that a zero date is an
// error that names the column, that it ends the result set, that the connection
// stays usable for other queries, and that both ways the error suggests work.
func TestZeroDateIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	db.SetMaxOpenConns(1)
	table := newOwnedTable(t, db, "zerodate", "id INT PRIMARY KEY, d DATE, dt DATETIME, ts TIMESTAMP, dtz DATETIMETZ")
	if _, err := db.Exec("INSERT INTO " + table + " VALUES " +
		"(1, DATE'2024-02-29', DATETIME'2024-02-29 01:02:03', TIMESTAMP'2024-02-29 01:02:03', DATETIMETZ'2024-02-29 01:02:03 UTC'), " +
		"(2, DATE'0000-00-00', DATETIME'0000-00-00 00:00:00', TIMESTAMP'0000-00-00 00:00:00', DATETIMETZ'0000-00-00 00:00:00 UTC')"); err != nil {
		t.Fatalf("INSERT: %v", err)
	}

	for _, col := range []string{"d", "dt", "ts", "dtz"} {
		var got sql.NullTime
		if err := db.QueryRow("SELECT " + col + " FROM " + table + " WHERE id = 1").Scan(&got); err != nil || !got.Valid {
			t.Errorf("%s: a real date: %v, %v", col, got, err)
		}
		err := db.QueryRow("SELECT " + col + " FROM " + table + " WHERE id = 2").Scan(&got)
		if err == nil || !strings.Contains(err.Error(), "zero date") || !strings.Contains(err.Error(), `"`+col+`"`) {
			t.Errorf("%s: zero date: got %v, err %v; want an error that names the column", col, got, err)
		}
	}

	// The error ends the result set: the row after the zero date is not read.
	if _, err := db.Exec("INSERT INTO " + table + " (id, d) VALUES (3, DATE'2024-02-29')"); err != nil {
		t.Fatalf("INSERT: %v", err)
	}
	rows, err := db.Query("SELECT id, d FROM " + table + " ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	read := 0
	for rows.Next() {
		read++
	}
	if err := rows.Err(); read != 1 || err == nil || !strings.Contains(err.Error(), "zero date") {
		t.Errorf("read %d rows, err %v; want 1 row and the zero date error", read, err)
	}

	var text string
	if err := db.QueryRow("SELECT CAST(d AS VARCHAR) FROM " + table + " WHERE id = 2").Scan(&text); err != nil || !strings.Contains(text, "0000") {
		t.Errorf("CAST(d AS VARCHAR) = %q, %v", text, err)
	}
	for _, col := range []string{"d", "dt", "ts"} {
		var null sql.NullTime
		if err := db.QueryRow("SELECT NULLIF(" + col + ", DATE'0000-00-00') FROM " + table + " WHERE id = 2").Scan(&null); err != nil || null.Valid {
			t.Errorf("NULLIF(%s, zero date) = %v, %v; want NULL", col, null, err)
		}
		if err := db.QueryRow("SELECT NULLIF(" + col + ", DATE'0000-00-00') FROM " + table + " WHERE id = 1").Scan(&null); err != nil || !null.Valid || null.Time.Day() != 29 {
			t.Errorf("NULLIF(%s, zero date) of a real date = %v, %v", col, null, err)
		}
	}
}
