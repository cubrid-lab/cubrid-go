package cubrid

import (
	"strings"
	"testing"
)

// A BLOB or CLOB cell holds the server's LOB locator, not the content, so
// reading one must fail instead of handing the locator out as the data.
func TestReadCellDoesNotReturnLOBLocator(t *testing.T) {
	locator := []byte("\x00\x00\x00!file:ces_450/dba.t.0001\x00")
	for _, colType := range []int{TypeBlob, TypeClob} {
		reader := newPacketReader(locator)
		value := readCell(reader, colType, len(locator), 0)
		if reader.err != nil {
			t.Fatalf("%s: %v", typeName(colType), reader.err)
		}
		reason, ok := value.(undecodableValue)
		if !ok {
			t.Fatalf("%s: got %T %q, want an undecodable value", typeName(colType), value, value)
		}
		if !strings.Contains(string(reason), typeName(colType)) {
			t.Errorf("%s: reason %q does not name the type", typeName(colType), reason)
		}
	}
}

func TestIntegrationLOBScanFailsAndConversionWorks(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db := openIntegrationDB(t)
	db.SetMaxOpenConns(1)
	_, _ = db.Exec("DROP TABLE IF EXISTS go_lob_scan")
	if _, err := db.Exec("CREATE TABLE go_lob_scan (b BLOB, c CLOB)"); err != nil {
		t.Fatalf("create: %v", err)
	}
	defer func() { _, _ = db.Exec("DROP TABLE go_lob_scan") }()
	if _, err := db.Exec("INSERT INTO go_lob_scan VALUES (CHAR_TO_BLOB('hello'), CHAR_TO_CLOB('hello'))"); err != nil {
		t.Fatalf("insert: %v", err)
	}
	for _, column := range []string{"b", "c"} {
		var v []byte
		if err := db.QueryRow("SELECT " + column + " FROM go_lob_scan").Scan(&v); err == nil {
			t.Errorf("column %s: Scan returned %q, want an error", column, v)
		}
	}
	if _, err := db.Exec("INSERT INTO go_lob_scan VALUES (NULL, NULL)"); err != nil {
		t.Fatalf("insert NULL: %v", err)
	}
	var nullBlob, nullClob []byte
	if err := db.QueryRow("SELECT b, c FROM go_lob_scan WHERE b IS NULL").Scan(&nullBlob, &nullClob); err != nil || nullBlob != nil || nullClob != nil {
		t.Errorf("NULL LOB: %q, %q, %v", nullBlob, nullClob, err)
	}
	// The documented way to read the content; also shows the connection is
	// still usable after the error.
	var bits []byte
	var text string
	if err := db.QueryRow("SELECT BLOB_TO_BIT(b), CLOB_TO_CHAR(c) FROM go_lob_scan WHERE b IS NOT NULL").Scan(&bits, &text); err != nil {
		t.Fatalf("conversion: %v", err)
	}
	if string(bits) != "hello" || text != "hello" {
		t.Errorf("got %q and %q, want hello", bits, text)
	}
}
