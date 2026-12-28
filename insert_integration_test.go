package cubrid

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
)

// insertRunner runs one INSERT on db, commits it and returns its result.
type insertRunner func(t *testing.T, db *sql.DB, query string) (sql.Result, error)

// liveInsertPaths are the ways in which database/sql sends an INSERT.
var liveInsertPaths = map[string]insertRunner{
	"autocommit": func(_ *testing.T, db *sql.DB, query string) (sql.Result, error) { return db.Exec(query) },
	"autocommit, prepared": func(t *testing.T, db *sql.DB, query string) (sql.Result, error) {
		st, err := db.Prepare(query)
		if err != nil {
			t.Fatalf("Prepare(%q): %v", query, err)
		}
		defer func() { _ = st.Close() }()
		return st.Exec()
	},
	"transaction": func(t *testing.T, db *sql.DB, query string) (sql.Result, error) {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		res, err := tx.Exec(query)
		if commitErr := tx.Commit(); commitErr != nil {
			t.Fatalf("Commit: %v", commitErr)
		}
		return res, err
	},
}

// newInsertTables creates a table with an AUTO_INCREMENT key and one without.
func newInsertTables(t *testing.T, db *sql.DB) (auto, plain string) {
	auto = newOwnedTable(t, db, "auto", "id INT AUTO_INCREMENT PRIMARY KEY, v INT NOT NULL, u INT UNIQUE")
	return auto, newOwnedTable(t, db, "plain", "v INT")
}

func countRows(t *testing.T, db *sql.DB, table string) int {
	t.Helper()
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestLastInsertIdIntegration runs INSERTs one after the other on one
// connection, so that a stale id would show, and checks from another
// connection that each is committed.
func TestLastInsertIdIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	other := openIntegrationDB(t)
	for name, run := range liveInsertPaths {
		t.Run(name, func(t *testing.T) {
			db := openIntegrationDB(t)
			db.SetMaxOpenConns(1)
			auto, plain := newInsertTables(t, other)
			for _, tc := range []struct {
				query    string
				id       int64
				affected int64
				rows     int // in auto and plain together, afterwards
			}{
				{"INSERT INTO " + auto + " (v) VALUES (1)", 1, 1, 1},
				{"INSERT INTO " + auto + " (v) VALUES (2), (3), (4)", 2, 3, 4},
				{"INSERT INTO " + plain + " VALUES (5)", 0, 1, 5},
				{"INSERT INTO " + auto + " (id, v) VALUES (100, 6)", 0, 1, 6},
				{"INSERT INTO " + auto + " (v, u) VALUES (7, 7)", 5, 1, 7},
				{"INSERT INTO " + auto + " (v, u) VALUES (8, 7) ON DUPLICATE KEY UPDATE v = 9", 0, 2, 7},
				{"REPLACE INTO " + auto + " (id, v) VALUES (100, 10)", 0, 2, 7},
				{"INSERT INTO " + auto + " (id, v) VALUES (200, 1), (NULL, 2)", 7, 2, 9},
				{"INSERT INTO " + auto + " SET v = 11", 8, 1, 10},
			} {
				res, err := run(t, db, tc.query)
				if err != nil {
					t.Fatalf("%s: %v", tc.query, err)
				}
				if id, err := res.LastInsertId(); id != tc.id || err != nil {
					t.Errorf("%s: LastInsertId = %d, %v; want %d", tc.query, id, err, tc.id)
				}
				if n, err := res.RowsAffected(); n != tc.affected || err != nil {
					t.Errorf("%s: RowsAffected = %d, %v; want %d", tc.query, n, err, tc.affected)
				}
				if n := countRows(t, other, auto) + countRows(t, other, plain); n != tc.rows {
					t.Errorf("%s: %d rows seen by another session, want %d", tc.query, n, tc.rows)
				}
			}

			// A refused INSERT leaves nothing behind and the connection usable.
			var integrity *IntegrityError
			if _, err := run(t, db, "INSERT INTO "+auto+" (v, u) VALUES (1, 50), (2, 7)"); !errors.As(err, &integrity) || integrity.Code != -670 {
				t.Errorf("duplicate key: error %v; want -670", err)
			}
			if n := countRows(t, other, auto); n != 9 {
				t.Errorf("%d rows after a refused INSERT, want 9", n)
			}

			res, err := run(t, db, "INSERT INTO "+auto+" (v) SELECT v FROM "+plain)
			if err != nil {
				t.Fatal(err)
			}
			if id, err := res.LastInsertId(); id != 0 || err == nil {
				t.Errorf("INSERT ... SELECT: LastInsertId = %d, %v; want an error", id, err)
			}
			if n, err := res.RowsAffected(); n != 1 || err != nil {
				t.Errorf("INSERT ... SELECT: RowsAffected = %d, %v", n, err)
			}
			if n := countRows(t, other, auto); n != 10 {
				t.Errorf("%d rows after INSERT ... SELECT, want 10", n)
			}
		})
	}
}

// A key can be a NUMERIC that int64 cannot hold.
func TestLastInsertIdNumericIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	small := newOwnedTable(t, db, "numeric", "id NUMERIC(38,0) AUTO_INCREMENT(9223372036854775806, 1) PRIMARY KEY, v INT")
	for i, want := range []int64{9223372036854775806, 9223372036854775807, 0} {
		res, err := db.Exec("INSERT INTO "+small+" (v) VALUES (?)", i)
		if err != nil {
			t.Fatal(err)
		}
		id, err := res.LastInsertId()
		if id != want || (want == 0) != (err != nil) {
			t.Errorf("INSERT %d: LastInsertId = %d, %v; want %d", i, id, err, want)
		}
	}
	if n := countRows(t, db, small); n != 3 {
		t.Errorf("%d rows, want 3", n)
	}
}

// For a table with an INSERT trigger CUBRID cannot return the keys, or fails
// the INSERT when it is asked for them. The INSERT must work as before, once,
// with one run of the trigger that counts.
func TestInsertIntoTableWithTriggerIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	other := openIntegrationDB(t)
	for name, run := range liveInsertPaths {
		t.Run(name, func(t *testing.T) {
			db := openIntegrationDB(t)
			db.SetMaxOpenConns(1)
			auto, _ := newInsertTables(t, other)
			// The ids of the log show whether an id of the trigger is returned.
			log := newOwnedTable(t, other, "log", "id INT AUTO_INCREMENT(5000, 1), v INT")
			if _, err := other.Exec("CREATE TRIGGER " + auto + "_t AFTER INSERT ON " + auto +
				" EXECUTE INSERT INTO " + log + " (v) VALUES (obj.id)"); err != nil {
				t.Fatal(err)
			}
			total := 0
			for i, query := range []string{
				"INSERT INTO " + auto + " (v) VALUES (1)",
				"INSERT INTO " + auto + " (v) VALUES (1), (2), (3)",
				"INSERT INTO " + auto + " (v, u) VALUES (1, 1), (2, 2)",
				"INSERT INTO " + auto + " (v) VALUES (4)",
			} {
				want := strings.Count(query, "), (") + 1
				res, err := run(t, db, query)
				if err != nil {
					t.Fatalf("%s: %v", query, err)
				}
				var first int64
				if err := other.QueryRow("SELECT id FROM " + auto + " ORDER BY id DESC LIMIT " + fmt.Sprint(want-1) + ", 1").Scan(&first); err != nil {
					t.Fatal(err)
				}
				if id, err := res.LastInsertId(); id != first || err != nil {
					t.Errorf("INSERT %d: LastInsertId = %d, %v; want %d", i, id, err, first)
				}
				if n, err := res.RowsAffected(); n != int64(want) || err != nil {
					t.Errorf("INSERT %d: RowsAffected = %d, %v; want %d", i, n, err, want)
				}
				total += want
				if a, l := countRows(t, other, auto), countRows(t, other, log); a != total || l != total {
					t.Errorf("INSERT %d: %d rows and %d runs of the trigger, want %d", i, a, l, total)
				}
			}
		})
	}
}

// A trigger can appear after the connection has seen the table return its keys.
// With autocommit on the caller does not notice. In a transaction the INSERT
// fails once (from 11.0 on, where the server refuses it), and nothing of it is
// left.
func TestTriggerCreatedLaterIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	other := openIntegrationDB(t)
	for name, run := range liveInsertPaths {
		db := openIntegrationDB(t)
		db.SetMaxOpenConns(1)
		auto, _ := newInsertTables(t, other)
		query := "INSERT INTO " + auto + " (v) VALUES (1)"
		if _, err := run(t, db, query); err != nil {
			t.Fatal(err)
		}
		if _, err := other.Exec("CREATE TRIGGER " + auto + "_t BEFORE INSERT ON " + auto + " IF new.v < 0 EXECUTE REJECT"); err != nil {
			t.Fatal(err)
		}
		res, err := run(t, db, query)
		if err != nil {
			if name != "transaction" || !strings.Contains(err.Error(), "roll back the transaction and run it again") {
				t.Fatalf("%s: %v", name, err)
			}
			if res, err = run(t, db, query); err != nil {
				t.Fatalf("%s, again: %v", name, err)
			}
		}
		var last int64
		if err := other.QueryRow("SELECT MAX(id) FROM " + auto).Scan(&last); err != nil {
			t.Fatal(err)
		}
		if id, err := res.LastInsertId(); id != last || err != nil {
			t.Errorf("%s: LastInsertId = %d, %v; want %d", name, id, err, last)
		}
		if n := countRows(t, other, auto); n != 2 {
			t.Errorf("%s: %d rows, want 2", name, n)
		}
	}
}

// A user with only the INSERT privilege gets the keys without their values.
func TestInsertWithoutSelectPrivilegeIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	dba := openIntegrationDB(t)
	auto, _ := newInsertTables(t, dba)
	user := strings.ToUpper(newLiveTableName(t, "ins"))
	if _, err := dba.Exec("CREATE USER " + user); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := dba.Exec("REVOKE INSERT ON " + auto + " FROM " + user); err != nil {
			t.Errorf("REVOKE: %v", err)
		}
		if _, err := dba.Exec("DROP USER " + user); err != nil {
			t.Errorf("DROP USER: %v", err)
		}
	})
	if _, err := dba.Exec("GRANT INSERT ON " + auto + " TO " + user); err != nil {
		t.Fatal(err)
	}
	table := auto
	if err := dba.QueryRow("SELECT COUNT(*) FROM dba." + auto).Scan(new(int)); err == nil {
		table = "dba." + auto // since 11.2 another user has to name the owner
	}
	dsn := os.Getenv("CUBRID_GO_TEST_DSN")
	if dsn == "" {
		dsn = defaultIntegrationDSN
	}
	db, err := sql.Open("cubrid", strings.Replace(dsn, "://dba:", "://"+user+":", 1))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	rows := 0
	for name, run := range liveInsertPaths {
		for i := 0; i < 2; i++ {
			res, err := run(t, db, "INSERT INTO "+table+" (v) VALUES (1)")
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			rows++
			var last int64
			if err := dba.QueryRow("SELECT MAX(id) FROM " + auto).Scan(&last); err != nil {
				t.Fatal(err)
			}
			if id, err := res.LastInsertId(); id != last || err != nil {
				t.Errorf("%s: LastInsertId = %d, %v; want %d", name, id, err, last)
			}
			if n := countRows(t, dba, auto); n != rows {
				t.Errorf("%s: %d rows, want %d", name, n, rows)
			}
		}
	}
}

// With this hint the server fails an INSERT of one row that it is asked to
// return keys for, and leaves the row in the transaction (seen on 11.0 to
// 11.4). Running it again without the savepoint would insert it twice.
func TestInsertThatFailsAndLeavesItsRowIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	for name, run := range liveInsertPaths {
		auto, _ := newInsertTables(t, db)
		for i := 1; i <= 2; i++ {
			res, err := run(t, db, "INSERT /*+ INSERT_EXECUTION_MODE(0) */ INTO "+auto+" (v) VALUES (1)")
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if id, err := res.LastInsertId(); id < int64(i) || err != nil {
				t.Errorf("%s: LastInsertId = %d, %v", name, id, err)
			}
			if n := countRows(t, db, auto); n != i {
				t.Errorf("%s: %d rows after %d INSERTs", name, n, i)
			}
		}
	}
}

// The savepoint must not undo or keep more than the INSERT it is for.
func TestInsertKeepsTransactionIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	auto, plain := newInsertTables(t, db)
	if _, err := db.Exec("CREATE TRIGGER " + auto + "_t BEFORE INSERT ON " + auto + " IF new.v < 0 EXECUTE REJECT"); err != nil {
		t.Fatal(err)
	}
	for _, commit := range []bool{true, false} {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		for _, query := range []string{
			"INSERT INTO " + plain + " VALUES (1)",
			"SAVEPOINT mine",
			"INSERT INTO " + auto + " (v) VALUES (1)",
			"INSERT INTO " + plain + " VALUES (2)",
			"ROLLBACK TO SAVEPOINT mine",
			"INSERT INTO " + auto + " (v) VALUES (2)",
		} {
			if _, err := tx.Exec(query); err != nil {
				t.Fatalf("%s: %v", query, err)
			}
		}
		end := tx.Rollback
		if commit {
			end = tx.Commit
		}
		if err := end(); err != nil {
			t.Fatal(err)
		}
		if a, p := countRows(t, db, auto), countRows(t, db, plain); a != 1 || p != 1 {
			t.Errorf("commit %v: %d and %d rows, want 1 and 1", commit, a, p)
		}
	}
}

// An autocommitted INSERT ends the other results that are open on its
// connection, as it did when the server committed it, and a prepared INSERT
// can be used many times.
func TestInsertAndOtherHandlesIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	auto, plain := newInsertTables(t, db)
	if _, err := db.Exec("INSERT INTO " + plain + " SELECT ROWNUM FROM db_class a, db_class b LIMIT 1000"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	c, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	st, err := c.PrepareContext(ctx, "INSERT INTO "+auto+" (v) VALUES (?)")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()

	rows, err := c.QueryContext(ctx, "SELECT v FROM "+plain)
	if err != nil {
		t.Fatal(err)
	}
	if !rows.Next() {
		t.Fatal(rows.Err())
	}
	if _, err := st.ExecContext(ctx, 1); err != nil {
		t.Fatalf("INSERT with an open result: %v", err)
	}
	for rows.Next() {
	}
	if rows.Err() == nil || errors.Is(rows.Err(), driver.ErrBadConn) {
		t.Errorf("reading on after the commit: error %v; want the server's", rows.Err())
	}
	_ = rows.Close()

	for i := int64(2); i <= 300; i++ {
		res, err := st.ExecContext(ctx, i)
		if err != nil {
			t.Fatalf("INSERT %d: %v", i, err)
		}
		if id, err := res.LastInsertId(); id != i || err != nil {
			t.Fatalf("INSERT %d: LastInsertId = %d, %v", i, id, err)
		}
	}
	if n := countRows(t, db, auto); n != 300 {
		t.Errorf("%d rows, want 300", n)
	}
}

// If the connection is lost before the COMMIT, the INSERT is not in the table
// and the error says so.
func TestInsertLostBeforeCommitIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	auto, _ := newInsertTables(t, db)
	for _, lostAt := range []byte{FuncGetGeneratedKeys, FuncEndTran} {
		c, err := db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		_ = c.Raw(func(dc any) error {
			lost := dc.(*conn)
			lost.socket = &closeAtRequest{Conn: lost.socket, at: lostAt}
			_, err = lost.ExecContext(context.Background(), "INSERT INTO "+auto+" (v) VALUES (1)", nil)
			return nil
		})
		if err == nil || errors.Is(err, driver.ErrBadConn) || !strings.Contains(err.Error(), "was not committed") {
			t.Errorf("lost at FC%d: error %v; want one that says the INSERT was not committed", lostAt, err)
		}
		_ = c.Close()
		if n := countRows(t, db, auto); n != 0 {
			t.Errorf("lost at FC%d: %d rows in the table", lostAt, n)
		}
	}
}
