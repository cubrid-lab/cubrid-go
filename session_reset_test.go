package cubrid

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// openManualDB opens a pool with autocommit=false on a stand-in for the server
// that keeps a transaction open until END_TRAN.
func openManualDB(t *testing.T) (*fakeCAS, *sql.DB) {
	t.Helper()
	f := newFakeCAS(t)
	f.tracksTransactions = true
	db, err := sql.Open("cubrid", f.dsn()+"&autocommit=false")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return f, db
}

func mustExec(t *testing.T, on interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, query string) {
	t.Helper()
	if _, err := on.ExecContext(context.Background(), query); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

// With autocommit=false, a statement outside a transaction leaves one open. The
// next caller of the pool must not continue it: its COMMIT would also commit
// the work of the first caller.
func TestPoolDropsSessionWithOpenTransaction(t *testing.T) {
	f, db := openManualDB(t)
	mustExec(t, db, "UPDATE t SET v = 1")
	f.waitFor("s1 ROLLED BACK") // at once, so that its locks do not wait for the next caller

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, tx, "UPDATE t SET v = 2")
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	first, second := sessionLog(f.entries(), "s1"), sessionLog(f.entries(), "s2")
	if want := []string{"s1 PREPARE_AND_EXECUTE UPDATE t SET v = 1", "s1 CLOSE_REQ UPDATE t SET v = 1", "s1 CON_CLOSE", "s1 ROLLED BACK"}; !reflect.DeepEqual(first, want) {
		t.Errorf("first session: %q, want %q", first, want)
	}
	if want := []string{"s2 PREPARE_AND_EXECUTE UPDATE t SET v = 2", "s2 CLOSE_REQ UPDATE t SET v = 2", "s2 FC1"}; !reflect.DeepEqual(second, want) {
		t.Errorf("second session: %q, want %q", second, want)
	}
}

// A sql.Conn keeps its session, so a program can leave a transaction open
// between its statements there, and end it itself.
func TestConnKeepsItsOpenTransaction(t *testing.T) {
	f, db := openManualDB(t)
	c, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, c, "UPDATE t SET v = 1")
	mustExec(t, c, "UPDATE t SET v = 2")
	tx, err := c.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, "UPDATE t SET v = 3") // the ended transaction does not cost the session
	log := strings.Join(f.entries(), "\n")
	if strings.Contains(log, "s2 ") || strings.Count(log, "s1 PREPARE_AND_EXECUTE") != 3 {
		t.Errorf("sent\n%s\nwant three statements on one session", log)
	}
}

// Sessions without an open transaction stay in the pool. With autocommit on,
// the server can still report one, for example after rows that were closed
// early; the next statement ends it.
func TestPoolKeepsOtherSessions(t *testing.T) {
	t.Run("autocommit=false", func(t *testing.T) {
		f, db := openManualDB(t)
		for i := 0; i < 3; i++ {
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			mustExec(t, tx, "UPDATE t SET v = 1")
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
		}
		if log := strings.Join(f.entries(), "\n"); strings.Contains(log, "s2 ") {
			t.Errorf("a second session was opened:\n%s", log)
		}
	})
	t.Run("autocommit=true", func(t *testing.T) {
		f := newFakeCAS(t)
		f.rewrite = func(fc byte, reply []byte) []byte {
			if fc != 0 {
				reply[SizeDataLength] = 1 // IN_TRAN
			}
			return reply
		}
		db, err := sql.Open("cubrid", f.dsn())
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for i := 0; i < 3; i++ {
			mustExec(t, db, "UPDATE t SET v = 1")
		}
		if log := strings.Join(f.entries(), "\n"); strings.Contains(log, "s2 ") {
			t.Errorf("a second session was opened:\n%s", log)
		}
	})
}

// Callers that wait for the only connection get a new one, not an error. If
// the pool learned only from ResetSession that a session cannot be used, it
// would hand it to a waiting caller, and give up after the third.
func TestWaitingCallersGetNewSession(t *testing.T) {
	_, db := openManualDB(t)
	db.SetMaxOpenConns(1)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := 0; n < 10; n++ {
				if _, err := db.Exec("UPDATE t SET v = 1"); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
}

// IsValid and ResetSession answer from what the driver knows. This conn has no
// server behind it, so a request would fail.
func TestResetSession(t *testing.T) {
	for name, tc := range map[string]struct {
		autoCommit, inTran, closed bool
		usable                     bool
	}{
		"autocommit=false, no transaction":   {usable: true},
		"autocommit=false, open transaction": {inTran: true},
		"autocommit=true":                    {autoCommit: true, usable: true},
		"autocommit=true, IN_TRAN":           {autoCommit: true, inTran: true, usable: true},
		"retired":                            {autoCommit: true, closed: true},
	} {
		c := &conn{autoCommit: tc.autoCommit, defaultAutoCommit: tc.autoCommit, closed: tc.closed}
		if tc.inTran {
			c.casInfo[0] = 1
		}
		var reset driver.SessionResetter = c
		err := reset.ResetSession(context.Background())
		if tc.usable && err != nil || !tc.usable && !errors.Is(err, driver.ErrBadConn) {
			t.Errorf("%s: ResetSession: %v, want usable %t", name, err, tc.usable)
		}
		if c.IsValid() != tc.usable {
			t.Errorf("%s: IsValid: %t, want %t", name, !tc.usable, tc.usable)
		}
	}
}

// The same against a server: with autocommit=false, an INSERT outside a
// transaction is not committed by the transaction of the next caller, and the
// pool, here of one connection, goes on to work.
func TestPoolDropsSessionWithOpenTransactionIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	observer := openIntegrationDB(t)
	table := newOwnedTable(t, observer, "reset", "id INT")
	dsn := os.Getenv("CUBRID_GO_TEST_DSN")
	if dsn == "" {
		dsn = defaultIntegrationDSN
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	q := u.Query()
	q.Set("autocommit", "false")
	u.RawQuery = q.Encode()
	manual, err := sql.Open("cubrid", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer manual.Close()
	manual.SetMaxOpenConns(1)

	mustExec(t, manual, "INSERT INTO "+table+" VALUES (1)")
	for id := 2; id <= 3; id++ { // the second one reuses the session of the first
		tx, err := manual.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec("INSERT INTO "+table+" VALUES (?)", id); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	var rows, least, most int
	if err := observer.QueryRow("SELECT COUNT(*), MIN(id), MAX(id) FROM "+table).Scan(&rows, &least, &most); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || least != 2 || most != 3 {
		t.Errorf("another session sees %d rows from %d to %d, want 2 and 3: the INSERT of an earlier caller was committed", rows, least, most)
	}

	// The same holds for DDL: the table is gone when the Exec returns.
	ddl := table + "_ddl"
	t.Cleanup(func() {
		if _, err := observer.Exec("DROP TABLE IF EXISTS " + ddl); err != nil {
			t.Errorf("drop %s: %v", ddl, err)
		}
	})
	mustExec(t, manual, "CREATE TABLE "+ddl+" (id INT)")
	var tables int
	if err := observer.QueryRow("SELECT COUNT(*) FROM db_class WHERE class_name = ?", strings.ToLower(ddl)).Scan(&tables); err != nil || tables != 0 {
		t.Errorf("after a CREATE TABLE outside a transaction: %d tables, %v, want 0", tables, err)
	}

	// A sql.Conn keeps the open transaction until its caller ends it.
	c, err := manual.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	mustExec(t, c, "INSERT INTO "+table+" VALUES (4)")
	mustExec(t, c, "INSERT INTO "+table+" VALUES (5)")
	tx, err := c.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := observer.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&rows); err != nil || rows != 4 {
		t.Errorf("after the commit on a sql.Conn: %d rows, %v, want 4", rows, err)
	}
}
