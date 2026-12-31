package cubrid

import (
	"strings"
	"testing"
	"time"
)

// zonedCell builds the cell of a time-zone-aware value: the date and time
// fields as shorts, then the zone text the server prints after them.
func zonedCell(zone string, fields ...int16) []byte {
	w := newPacketWriter()
	for _, f := range fields {
		w.writeShort(f)
	}
	w.writeRawBytes(append([]byte(zone), 0))
	return w.toBytes()
}

func TestReadCellDecodesTimeZoneTypes(t *testing.T) {
	want := time.Date(2024, 1, 1, 18, 4, 5, 0, time.UTC)
	wantMs := want.Add(678 * time.Millisecond)
	for _, c := range []struct {
		name    string
		colType int
		cell    []byte
		want    time.Time
		offset  int
	}{
		{"TIMESTAMPTZ", TypeTimestampTZ, zonedCell("+09:00", 2024, 1, 2, 3, 4, 5), want, 9 * 3600},
		{"TIMESTAMPLTZ", TypeTimestampLTZ, zonedCell("UTC UTC", 2024, 1, 1, 18, 4, 5), want, 0},
		{"DATETIMETZ", TypeDatetimeTZ, zonedCell("+09:00", 2024, 1, 2, 3, 4, 5, 678), wantMs, 9 * 3600},
		{"DATETIMELTZ", TypeDatetimeLTZ, zonedCell("-05:30", 2024, 1, 1, 12, 34, 5, 678), wantMs, -(5*3600 + 1800)},
		{"region", TypeDatetimeTZ, zonedCell("Asia/Seoul KST", 2024, 1, 2, 3, 4, 5, 0), want, 9 * 3600},
		// 01:30 happens twice in New York on this day; the abbreviation picks one.
		{"DATETIMETZ", TypeDatetimeTZ, zonedCell("America/New_York EDT", 2024, 11, 3, 1, 30, 0, 0),
			time.Date(2024, 11, 3, 5, 30, 0, 0, time.UTC), -4 * 3600},
		{"DATETIMETZ", TypeDatetimeTZ, zonedCell("America/New_York EST", 2024, 11, 3, 1, 30, 0, 0),
			time.Date(2024, 11, 3, 6, 30, 0, 0, time.UTC), -5 * 3600},
		{"offset with seconds", TypeDatetimeTZ, zonedCell("+09:00:30", 2024, 1, 2, 3, 4, 35, 0), want, 9*3600 + 30},
		// Lord Howe sets its clocks back by half an hour, not an hour.
		{"half-hour repeat", TypeDatetimeTZ, zonedCell("Australia/Lord_Howe +11", 2024, 4, 7, 1, 45, 0, 0),
			time.Date(2024, 4, 6, 14, 45, 0, 0, time.UTC), 11 * 3600},
	} {
		reader := newPacketReader(c.cell)
		got, ok := readCell(reader, c.colType, len(c.cell), 0).(time.Time)
		if !ok || reader.err != nil {
			t.Errorf("%s: got %v, err %v", c.name, got, reader.err)
			continue
		}
		if _, offset := got.Zone(); !got.Equal(c.want) || offset != c.offset {
			t.Errorf("%s: got %v, want %v at offset %d", c.name, got, c.want, c.offset)
		}
	}
}

func TestTimeZoneTypeNames(t *testing.T) {
	for code, want := range map[int]string{29: "TIMESTAMPTZ", 30: "TIMESTAMPLTZ", 31: "DATETIMETZ", 32: "DATETIMELTZ"} {
		if got := typeName(code); got != want {
			t.Errorf("typeName(%d) = %q, want %q", code, got, want)
		}
	}
}

func TestReadCellRejectsNonexistentDSTGapTime(t *testing.T) {
	// Ensure the zone database is available before asserting gap rejection.
	if _, err := time.LoadLocation("America/New_York"); err != nil {
		t.Skipf("zone database unavailable: %v", err)
	}
	// In America/New_York, clocks sprang forward from 02:00 EST to 03:00 EDT on 2024-03-10.
	cell := zonedCell("America/New_York EDT", 2024, 3, 10, 2, 30, 0, 0)
	reader := newPacketReader(cell)
	got := readCell(reader, TypeDatetimeTZ, len(cell), 0)
	u, ok := got.(undecodableValue)
	if !ok {
		t.Fatalf("got %T (%v), want undecodableValue for spring-forward gap time", got, got)
	}
	if !strings.Contains(string(u), "nonexistent local wall-clock time") {
		t.Fatalf("unexpected undecodableValue message: %q", string(u))
	}
}

func TestIntegrationTimeZoneTypes(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db := openIntegrationDB(t)
	rows, err := db.Query(`SELECT TIMESTAMPTZ'2024-01-02 03:04:05 +09:00',
		DATETIMETZ'2024-01-02 03:04:05.678 +09:00',
		DATETIMETZ'2024-01-02 03:04:05.678 Asia/Seoul',
		TIMESTAMPLTZ'2024-01-02 03:04:05 +09:00',
		DATETIMELTZ'2024-01-02 03:04:05.678 +09:00'`)
	if err != nil {
		t.Fatalf("Query: %v", err)
	}
	defer func() { _ = rows.Close() }()
	types, err := rows.ColumnTypes()
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"TIMESTAMPTZ", "DATETIMETZ", "DATETIMETZ", "TIMESTAMPLTZ", "DATETIMELTZ"}
	for i, ct := range types {
		if ct.DatabaseTypeName() != names[i] {
			t.Errorf("column %d type = %q, want %q", i, ct.DatabaseTypeName(), names[i])
		}
	}
	if !rows.Next() {
		t.Fatalf("no row: %v", rows.Err())
	}
	var got [5]time.Time
	if err := rows.Scan(&got[0], &got[1], &got[2], &got[3], &got[4]); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	base := time.Date(2024, 1, 1, 18, 4, 5, 0, time.UTC)
	ms := base.Add(678 * time.Millisecond)
	for i, want := range []time.Time{base, ms, ms, base, ms} {
		if !got[i].Equal(want) {
			t.Errorf("column %d (%s) = %v, want the instant %v", i, names[i], got[i], want)
		}
	}
}
