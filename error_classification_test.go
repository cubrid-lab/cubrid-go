package cubrid

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"testing"
)

// Tests for issue #109: a server error is classified by the reply's error
// indicator (CAS or database server) and its error code, never by the text
// of its message, and errors.As reaches *CubridError from every subtype.

// errorReply returns a reply body (CAS_INFO included, DATA_LENGTH excluded)
// that reports an error: the indicator in place of the result code, then the
// error code and the NUL-terminated message.
func errorReply(indicator, code int32, msg string) []byte {
	b := make([]byte, SizeCASInfo+2*SizeInt)
	binary.BigEndian.PutUint32(b[SizeCASInfo:], uint32(indicator))
	binary.BigEndian.PutUint32(b[SizeCASInfo+SizeInt:], uint32(code))
	return append(append(b, msg...), 0)
}

func TestServerErrorClassifiedByIndicatorAndCode(t *testing.T) {
	const (
		casIndicator  = -1
		dbmsIndicator = -2
	)
	tests := []struct {
		name      string
		indicator int32
		code      int32
		msg       string
		want      string // "integrity", "programming" or "base"
	}{
		// Integrity: unique, foreign key and NOT NULL violations, whatever
		// the message says (an empty or localized message included).
		{"unique key", dbmsIndicator, -670, "Operation would have caused one or more unique constraint violations.", "integrity"},
		{"unique key, localized message", dbmsIndicator, -670, "고유 제약 조건 위반", "integrity"},
		{"unique key with key value", dbmsIndicator, -886, "", "integrity"},
		{"foreign key: missing parent", dbmsIndicator, -922, "", "integrity"},
		{"foreign key: restricted parent", dbmsIndicator, -924, "", "integrity"},
		{"NULL into NOT NULL column", dbmsIndicator, -631, "SQL statement violated NOT NULL constraint.", "integrity"},
		{"NOT NULL column without value", dbmsIndicator, -225, "Missing value for attribute \"nn\" with the NOT NULL constraint.", "integrity"},
		{"NOT NULL added over NULLs", dbmsIndicator, -1063, "", "integrity"},
		// Programming: statement and missing-object errors.
		{"syntax", dbmsIndicator, -493, "Syntax: ...", "programming"},
		{"semantic", dbmsIndicator, -494, "Semantic: Function nofunc is undefined.", "programming"},
		{"semantic mentioning unique", dbmsIndicator, -494, "Semantic: unique duplicate foreign key", "programming"},
		{"unknown class", dbmsIndicator, -64, "", "programming"},
		{"missing index", dbmsIndicator, -273, "", "programming"},
		{"missing trigger", dbmsIndicator, -503, "", "programming"},
		{"missing serial", dbmsIndicator, -773, "", "programming"},
		{"missing stored procedure", dbmsIndicator, -894, "", "programming"},
		// Other codes stay the base type, even when the message contains a
		// word the driver used to look for.
		{"coercion", dbmsIndicator, -181, "Cannot coerce value", "base"},
		{"message says unique", dbmsIndicator, -1428, "HA constraint violation: unique", "base"},
		{"message says not found", dbmsIndicator, -846, "lock is not found in the holder list", "base"},
		{"dropping a referenced primary key", dbmsIndicator, -923, "The primary key referred by a foreign key is not supposed to be dropped.", "base"},
		// A CAS error code is not a database server code, even when the
		// numbers are equal.
		{"CAS error", casIndicator, -1005, "", "base"},
		{"CAS error with a server code number", casIndicator, -670, "unique", "base"},
		{"CAS error with a syntax message", casIndicator, -493, "syntax", "base"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ParseSimpleResponse(errorReply(tc.indicator, tc.code, tc.msg))
			var ie *IntegrityError
			var pe *ProgrammingError
			var oe *OperationalError
			got := "base"
			switch {
			case errors.As(err, &ie):
				got = "integrity"
			case errors.As(err, &pe):
				got = "programming"
			case errors.As(err, &oe):
				got = "operational"
			}
			if got != tc.want {
				t.Fatalf("%T %v classified as %s, want %s", err, err, got, tc.want)
			}
			var ce *CubridError
			if !errors.As(err, &ce) {
				t.Fatalf("errors.As(%T, *CubridError) = false", err)
			}
			if ce.Code != int(tc.code) || ce.Message != tc.msg || ce.Indicator != int(tc.indicator) {
				t.Fatalf("CubridError = %+v, want Code %d, Message %q, Indicator %d", *ce, tc.code, tc.msg, tc.indicator)
			}
			if want := (&CubridError{Code: int(tc.code), Message: tc.msg}).Error(); err.Error() != want {
				t.Fatalf("Error() = %q, want %q", err.Error(), want)
			}
		})
	}
}

// errors.As with a *CubridError target finds the embedded base error of
// every subtype, so code that only needs the code does not switch over all
// of them; the subtype targets keep working.
func TestErrorsAsReachesCubridErrorFromSubtypes(t *testing.T) {
	for code, err := range map[int]error{
		-670: &IntegrityError{CubridError{Code: -670, Message: "m"}},
		-493: &ProgrammingError{CubridError{Code: -493, Message: "m"}},
		-1:   &OperationalError{CubridError{Code: -1, Message: "m"}},
	} {
		wrapped := fmt.Errorf("context: %w", err)
		var ce *CubridError
		if !errors.As(wrapped, &ce) {
			t.Fatalf("errors.As(%T, *CubridError) = false", err)
		}
		if ce.Code != code {
			t.Fatalf("errors.As(%T) gave Code %d, want %d", err, ce.Code, code)
		}
	}
	var ie *IntegrityError
	if !errors.As(fmt.Errorf("context: %w", &IntegrityError{CubridError{Code: -670}}), &ie) || ie.Code != -670 {
		t.Fatalf("errors.As(*IntegrityError) no longer finds the subtype")
	}
}

// Each malformed-reply error is a value of its own: a caller that reaches
// its *OperationalError with errors.As and changes it changes no other error.
func TestMalformedReplyErrorsAreDistinctValues(t *testing.T) {
	newErr := func() error {
		r := newPacketReader(nil)
		r.parseInt()
		return r.err
	}
	first, second := newErr(), newErr()
	assertMalformed(t, first)
	assertMalformed(t, second)
	var a, b *OperationalError
	if !errors.As(first, &a) || !errors.As(second, &b) {
		t.Fatalf("errors.As(*OperationalError) = false")
	}
	if a == b {
		t.Fatalf("two malformed-reply errors share one *OperationalError")
	}
	var ce *CubridError
	if !errors.As(first, &ce) || ce.Code != -1 || ce.Message != "malformed CAS reply" {
		t.Fatalf("errors.As(*CubridError) = %+v", ce)
	}
}

// TestIntegrationErrorClassification checks the classification against a
// live server: the codes the server sends for these statements, the
// database server indicator, and the Go type the driver returns.
func TestIntegrationErrorClassification(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db := openIntegrationDB(t)
	parent := newOwnedTable(t, db, "errparent", "id INT PRIMARY KEY")
	child := newOwnedTable(t, db, "errchild", "id INT PRIMARY KEY, pid INT, FOREIGN KEY (pid) REFERENCES "+parent+" (id)")
	tbl := newOwnedTable(t, db, "errcls", "id INT PRIMARY KEY, u INT UNIQUE, nn INT NOT NULL")
	// Cleanups run last-in first-out, so the child table, which holds the
	// foreign key, is dropped before its parent.
	for _, q := range []string{
		"INSERT INTO " + parent + " VALUES (1)",
		"INSERT INTO " + child + " VALUES (1, 1)",
		"INSERT INTO " + tbl + " (id, u, nn) VALUES (1, 1, 1)",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	tests := []struct {
		name string
		q    string
		args []interface{}
		code int
		want string
	}{
		{"duplicate primary key", "INSERT INTO " + tbl + " (id, u, nn) VALUES (?, ?, ?)", []interface{}{1, 2, 1}, -670, "integrity"},
		{"duplicate unique column", "INSERT INTO " + tbl + " (id, u, nn) VALUES (?, ?, ?)", []interface{}{2, 1, 1}, -670, "integrity"},
		{"foreign key to a missing parent", "INSERT INTO " + child + " VALUES (?, ?)", []interface{}{2, 99}, -922, "integrity"},
		{"delete a referenced parent", "DELETE FROM " + parent + " WHERE id = 1", nil, -924, "integrity"},
		{"NULL into NOT NULL column", "INSERT INTO " + tbl + " (id, u, nn) VALUES (?, ?, ?)", []interface{}{3, 3, nil}, -631, "integrity"},
		{"NULL into primary key", "INSERT INTO " + tbl + " (id, u, nn) VALUES (?, ?, ?)", []interface{}{nil, 4, 1}, -631, "integrity"},
		{"NOT NULL column omitted", "INSERT INTO " + tbl + " (id, u) VALUES (5, 5)", nil, -225, "integrity"},
		{"syntax error", "SELEC 1", nil, -493, "programming"},
		{"unknown table", "SELECT * FROM go_test_no_such_table_0000000000000000", nil, -493, "programming"},
		{"unknown column", "SELECT nocol FROM " + tbl, nil, -494, "programming"},
		{"division by zero", "SELECT 1/0", nil, -494, "programming"},
		{"coercion", "SELECT CAST('abc' AS INT)", nil, -181, "base"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := db.Exec(tc.q, tc.args...)
			var ce *CubridError
			if !errors.As(err, &ce) {
				t.Fatalf("errors.As(%T %v, *CubridError) = false", err, err)
			}
			if ce.Code != tc.code || ce.Indicator != -2 {
				t.Fatalf("got Code %d Indicator %d (%v), want Code %d Indicator -2", ce.Code, ce.Indicator, err, tc.code)
			}
			var ie *IntegrityError
			var pe *ProgrammingError
			got := "base"
			if errors.As(err, &ie) {
				got = "integrity"
			} else if errors.As(err, &pe) {
				got = "programming"
			}
			if got != tc.want {
				t.Fatalf("%T %v classified as %s, want %s", err, err, got, tc.want)
			}
		})
	}
	// The failed statements left the rows as they were.
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM " + tbl).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows in %s = %d, %v; want 1", tbl, n, err)
	}

	// A CAS error: END_TRAN with a transaction type the CAS does not know
	// (CAS_ER_TRAN_TYPE, which the CAS sends as -1005 to this protocol
	// version). It comes with the CAS indicator and is not classified.
	sc, err := db.Conn(context.Background())
	if err != nil {
		t.Fatalf("db.Conn: %v", err)
	}
	defer sc.Close()
	err = sc.Raw(func(dc interface{}) error {
		c := dc.(*conn)
		c.mu.Lock()
		defer c.mu.Unlock()
		resp, err := c.sendAndRecv(WriteEndTran(99, c.casInfo))
		if err != nil {
			return err
		}
		return ParseSimpleResponse(resp)
	})
	var ce *CubridError
	if !errors.As(err, &ce) || ce.Indicator != -1 || ce.Code != -1005 {
		t.Fatalf("END_TRAN with an unknown type: %T %v (%+v), want a CAS error -1005 with indicator -1", err, err, ce)
	}
	var ie *IntegrityError
	var pe *ProgrammingError
	if errors.As(err, &ie) || errors.As(err, &pe) {
		t.Fatalf("CAS error classified as %T", err)
	}
}
