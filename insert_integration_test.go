package cubrid

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
)

// insertRunner runs one INSERT on db, commits it and returns its result.
type insertRunner func(t *testing.T, db *sql.DB, query string, args ...any) (sql.Result, error)

// liveInsertPaths are the ways in which database/sql sends an INSERT.
var liveInsertPaths = map[string]insertRunner{
	"autocommit": func(_ *testing.T, db *sql.DB, query string, args ...any) (sql.Result, error) {
		return db.Exec(query, args...)
	},
	"autocommit, prepared": func(t *testing.T, db *sql.DB, query string, args ...any) (sql.Result, error) {
		st, err := db.Prepare(query)
		if err != nil {
			t.Fatalf("Prepare(%q): %v", query, err)
		}
		defer func() { _ = st.Close() }()
		return st.Exec(args...)
	},
	"transaction": func(t *testing.T, db *sql.DB, query string, args ...any) (sql.Result, error) {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		res, err := tx.Exec(query, args...)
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

// integrationConfig is the configuration of openIntegrationDB.
func integrationConfig(t *testing.T) config {
	t.Helper()
	dsn := os.Getenv("CUBRID_GO_TEST_DSN")
	if dsn == "" {
		dsn = defaultIntegrationDSN
	}
	cfg, err := parseDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	return *cfg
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
			const unknown = -1 // LastInsertId returns an error
			null := any(nil)
			for _, tc := range []struct {
				query    string // A is the table with the key, P the other one
				args     []any
				id       int64
				affected int64
				rows     int // in both tables, afterwards
			}{
				{"INSERT INTO A (v) VALUES (1)", nil, 1, 1, 1},
				{"INSERT INTO A (v) VALUES (2), (3), (4)", nil, 2, 3, 4},
				{"INSERT INTO P VALUES (5)", nil, 0, 1, 5},
				{"INSERT INTO A (id, v) VALUES (100, 6)", nil, 0, 1, 6},
				{"INSERT INTO A (v, u) VALUES (7, 7)", nil, 5, 1, 7},
				{"INSERT INTO A (v, u) VALUES (8, 7) ON DUPLICATE KEY UPDATE v = 9", nil, 0, 2, 7}, // uses up 6
				{"REPLACE INTO A (id, v) VALUES (100, 10)", nil, 0, 2, 7},
				{"REPLACE INTO A (v, u) VALUES (10, 7)", nil, 7, 2, 7},
				{"INSERT INTO A (id, v) VALUES (200, 1), (NULL, 2)", nil, 8, 2, 9},
				{"INSERT INTO A SET v = 11", nil, 9, 1, 10},
				{"INSERT INTO A SET id = 300, v = 11", nil, 0, 1, 11},
				{"INSERT INTO A SET v = ?, id = ?", []any{1, null}, 10, 1, 12},
				{"INSERT INTO A VALUES (NULL, 12, NULL)", nil, 11, 1, 13},
				{"INSERT INTO A VALUES (301, 1 + 1, NULL)", nil, 0, 1, 14},
				{"INSERT INTO A VALUES (DEFAULT, 12, 12);", nil, 12, 1, 15},
				{"INSERT INTO A (V, ID) VALUES (?, ?)", []any{1, 302}, 0, 1, 16},
				{"INSERT INTO A (V, ID) VALUES (?, ?), (?, ?)", []any{1, 303, 1, null}, 13, 2, 18},
				{"INSERT INTO [A] ([v], `id`, \"u\") VALUES (1, NULL, 14)", nil, 14, 1, 19},
				{"INSERT /* A */ INTO OWNER.A (v) VALUES ((SELECT COUNT(*) FROM P))", nil, 15, 1, 20},
				{"INSERT INTO A (v, u) VALUES (1, 16), (2, 17) ON DUPLICATE KEY UPDATE v = 9", nil, 16, 2, 22},
				{"INSERT INTO A (v, u) VALUES (1, 16), (2, 17) ON DUPLICATE KEY UPDATE v = 9", nil, 0, 4, 22}, // uses up 18 and 19
				{"INSERT INTO A (v, u) VALUES (1, 16), (2, 21) ON DUPLICATE KEY UPDATE v = 9", nil, 0, 3, 23}, // 21 was inserted
				{"INSERT INTO A (v) SELECT v FROM P", nil, 22, 1, 24},
				{"INSERT INTO A (v) SELECT v FROM P WHERE v = 0", nil, 0, 0, 24},
				{"INSERT INTO A (id, v) SELECT 304, v FROM P", nil, unknown, 1, 25},
				{"INSERT INTO P SELECT v FROM P", nil, 0, 1, 26},
				{"INSERT INTO A (v) VALUES (1);;", nil, 23, 1, 27},
				{"INSERT INTO A (v, id) VALUES (1, --x\rNULL)", nil, 24, 1, 28},
			} {
				query := strings.NewReplacer("OWNER.A", integrationConfig(t).user+"."+auto, "[A]", "["+auto+"]", " A", " "+auto, " P", " "+plain).Replace(tc.query)
				res, err := run(t, db, query, tc.args...)
				if err != nil {
					t.Fatalf("%s: %v", tc.query, err)
				}
				if id, err := res.LastInsertId(); id != max(tc.id, 0) || (err != nil) != (tc.id == unknown) {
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
			before := countRows(t, other, auto)
			var integrity *IntegrityError
			if _, err := run(t, db, "INSERT INTO "+auto+" (v, u) VALUES (1, 50), (2, 7)"); !errors.As(err, &integrity) || integrity.Code != -670 {
				t.Errorf("duplicate key: error %v; want -670", err)
			}
			if n := countRows(t, other, auto); n != before {
				t.Errorf("%d rows after a refused INSERT, want %d", n, before)
			}
		})
	}
}

// With two AUTO_INCREMENT columns, LastInsertId is a value that the server
// generated, never the one that the statement gives.
func TestLastInsertIdTwoKeysIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	db.SetMaxOpenConns(1)
	table := newOwnedTable(t, db, "twokeys", "id INT AUTO_INCREMENT, n BIGINT AUTO_INCREMENT(100, 1), v INT")
	for _, tc := range []struct {
		columns string
		want    int64
	}{{"(v) VALUES (1)", 1}, {"(v, id) VALUES (1, 7)", 101}, {"(v, n) VALUES (1, 7)", 2}, {"(id, n, v) VALUES (1, 1, 1)", 0}} {
		res, err := db.Exec("INSERT INTO " + table + " " + tc.columns)
		if err != nil {
			t.Fatal(err)
		}
		if id, err := res.LastInsertId(); id != tc.want || err != nil {
			t.Errorf("%s: LastInsertId = %d, %v; want %d", tc.columns, id, err, tc.want)
		}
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

// An INSERT into a table with a trigger runs once, also in a transaction and
// with a DEFERRED trigger, which runs at COMMIT, and it uses up one key for each
// row. The trigger may exist from the start or appear while the connection is in
// use.
func TestInsertIntoTableWithTriggerIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	other := openIntegrationDB(t)
	for name, run := range liveInsertPaths {
		for _, when := range []string{"BEFORE", "AFTER", "DEFERRED"} {
			for _, later := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/later=%v", name, when, later), func(t *testing.T) {
					db := openIntegrationDB(t)
					db.SetMaxOpenConns(1)
					auto, _ := newInsertTables(t, other)
					// The ids of the log show whether an id of the trigger is returned.
					log := newOwnedTable(t, other, "log", "id INT AUTO_INCREMENT(5000, 1), v INT")
					next := int64(1)
					if later {
						if _, err := run(t, db, "INSERT INTO "+auto+" (v) VALUES (0)"); err != nil {
							t.Fatal(err)
						}
						next++
					}
					row := map[string]string{"BEFORE": "new"}[when]
					if row == "" {
						row = "obj" // fails if the row is gone when the trigger runs
					}
					if _, err := other.Exec("CREATE TRIGGER " + auto + "_t " + when + " INSERT ON " + auto +
						" EXECUTE INSERT INTO " + log + " (v) VALUES (" + row + ".v)"); err != nil {
						t.Fatal(err)
					}
					first := next
					for i, rows := range []int64{1, 3, 1} {
						query := "INSERT INTO " + auto + " (v) VALUES (1)" + strings.Repeat(", (2)", int(rows)-1)
						res, err := run(t, db, query)
						if err != nil {
							t.Fatalf("INSERT %d: %v", i, err)
						}
						if id, err := res.LastInsertId(); id != next || err != nil {
							t.Errorf("INSERT %d: LastInsertId = %d, %v; want %d", i, id, err, next)
						}
						if n, err := res.RowsAffected(); n != rows || err != nil {
							t.Errorf("INSERT %d: RowsAffected = %d, %v; want %d", i, n, err, rows)
						}
						next += rows
						a, l := countRows(t, other, auto), countRows(t, other, log)
						if int64(a) != next-1 || int64(l) != next-first {
							t.Errorf("INSERT %d: %d rows and %d runs of the trigger, want %d and %d", i, a, l, next-1, next-first)
						}
					}
				})
			}
		}
	}
}

// The row of an INSERT into a table of another server (dblink) is stored once.
// It is committed there at once, so nothing that the driver does afterwards
// could take it back.
func TestInsertIntoRemoteTableIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	auto, _ := newInsertTables(t, db)
	server := newLiveTableName(t, "srv")
	// The server links to itself. An INSERT into such a table is new in 11.4.
	var version string
	if err := db.QueryRow("SELECT version()").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if v := strings.SplitN(version, ".", 3); v[0] < "11" || v[0] == "11" && v[1] < "4" {
		return
	}
	// The server reaches its own broker at an address that the client may not
	// know, for example if a port of a container is published under another number.
	addr := os.Getenv("CUBRID_GO_TEST_LINK_ADDR")
	if addr == "" {
		addr = "localhost:33000"
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("CUBRID_GO_TEST_LINK_ADDR: %v", err)
	}
	cfg := integrationConfig(t)
	if _, err := db.Exec(fmt.Sprintf("CREATE SERVER %s (HOST='%s', PORT=%s, DBNAME=[%s], USER=[%s], PASSWORD='%s')",
		server, host, port, cfg.database, cfg.user, strings.ReplaceAll(cfg.password, "'", "''"))); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec("DROP SERVER " + server); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	rows := 0
	for name, run := range liveInsertPaths {
		db := openIntegrationDB(t)
		db.SetMaxOpenConns(1)
		for i := 0; i < 2; i++ {
			// The session has an id of its own, which is not the key of the row.
			if _, err := db.Exec("INSERT INTO " + auto + " (v) VALUES (1)"); err != nil {
				t.Fatal(err)
			}
			res, err := run(t, db, "INSERT INTO "+auto+"@"+server+" (v) VALUES (?)", i)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if id, err := res.LastInsertId(); id != 0 || err != nil {
				t.Errorf("%s: LastInsertId = %d, %v; want 0", name, id, err)
			}
			if rows += 2; countRows(t, db, auto) != rows {
				t.Errorf("%s: %d rows, want %d", name, countRows(t, db, auto), rows)
			}
		}
	}
}

// With autocommit on, Exec of a text with several statements commits them, even
// if the last one is a SELECT, for whose result the CAS keeps the transaction
// open.
func TestAutocommittedTextIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	other := openIntegrationDB(t)
	_, plain := newInsertTables(t, other)
	rows := 0
	for _, text := range []string{
		"INSERT INTO " + plain + " VALUES (1); SELECT 1",
		"INSERT INTO " + plain + " VALUES (1); SELECT LAST_INSERT_ID()",
		"INSERT INTO " + plain + " VALUES (1); SELECT * FROM " + plain,
		"SELECT 1; INSERT INTO " + plain + " VALUES (1); SELECT 1",
		"INSERT INTO " + plain + " SELECT 1; SELECT 1",
	} {
		for name, run := range liveInsertPaths {
			db := openIntegrationDB(t)
			db.SetMaxOpenConns(1)
			if _, err := run(t, db, text); err != nil {
				t.Fatalf("%s: %s: %v", name, text, err)
			}
			if name != "autocommit, prepared" || !strings.HasPrefix(text, "SELECT") {
				rows++ // PREPARE takes only the first statement of the text
			}
			if n := countRows(t, other, plain); n != rows {
				t.Fatalf("%s: %s: %d rows seen by another session, want %d", name, text, n, rows)
			}
			assertNoOpenTransaction(t, db)
			_ = db.Close()
			if n := countRows(t, other, plain); n != rows {
				t.Errorf("%s: %s: %d rows after the connection closed, want %d", name, text, n, rows)
			}
		}
	}

	// With arguments only the first statement runs.
	if _, err := other.Exec("INSERT INTO "+plain+" VALUES (?); INSERT INTO "+plain+" VALUES (2)", 1); err != nil {
		t.Fatal(err)
	}
	if rows++; countRows(t, other, plain) != rows {
		t.Errorf("with arguments: %d rows, want %d", countRows(t, other, plain), rows)
	}

	// A transaction of the caller stays open.
	tx, err := other.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("INSERT INTO " + plain + " VALUES (1); SELECT 1"); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, other, plain); n != rows {
		t.Errorf("%d rows after a rollback, want %d", n, rows)
	}
}

// assertNoOpenTransaction checks that the server holds no transaction, and so no
// locks, for the connection of db.
func assertNoOpenTransaction(t *testing.T, db *sql.DB) {
	t.Helper()
	c, err := db.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	_ = c.Raw(func(dc any) error {
		if status := dc.(*conn).casInfo[0]; status != casInfoStatusOutTran {
			t.Errorf("the CAS reports an open transaction")
		}
		return nil
	})
}

// Work that is open on the connection before an INSERT is neither undone nor
// committed by the driver.
func TestInsertKeepsTransactionIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	db.SetMaxOpenConns(1)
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

	// A text that runs with Query leaves its transaction open until the next
	// statement. The first INSERT of a connection into a table with a trigger
	// must not lose it.
	fresh := openIntegrationDB(t)
	fresh.SetMaxOpenConns(1)
	rows, err := fresh.Query("INSERT INTO " + plain + " VALUES (3); SELECT 1")
	if err != nil {
		t.Fatal(err)
	}
	_ = rows.Close()
	if _, err := fresh.Exec("INSERT INTO " + auto + " (v) VALUES (3)"); err != nil {
		t.Fatal(err)
	}
	if a, p := countRows(t, db, auto), countRows(t, db, plain); a != 2 || p != 2 {
		t.Errorf("after Query: %d and %d rows, want 2 and 2", a, p)
	}
}

// The driver keeps the columns of a table for the connection and notices when
// the table has got other columns.
func TestLastInsertIdAfterAlterIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db, other := openIntegrationDB(t), openIntegrationDB(t)
	db.SetMaxOpenConns(1)
	auto := newOwnedTable(t, other, "auto", "id INT AUTO_INCREMENT, v INT")
	plain := newOwnedTable(t, other, "plain", "v INT")
	insert := func(table string, want int64) {
		t.Helper()
		res, err := db.Exec("INSERT INTO " + table + " (v) VALUES (1)")
		if err != nil {
			t.Fatal(err)
		}
		if id, err := res.LastInsertId(); id != want || err != nil {
			t.Errorf("LastInsertId = %d, %v; want %d", id, err, want)
		}
	}
	alter := func(db *sql.DB, ddl string) {
		t.Helper()
		if _, err := db.Exec("ALTER TABLE " + ddl); err != nil {
			t.Fatal(err)
		}
	}
	insert(auto, 1)
	insert(plain, 0)
	alter(other, plain+" ADD COLUMN id INT AUTO_INCREMENT(500, 1)")
	alter(other, auto+" DROP COLUMN id")
	insert(plain, 500)
	insert(auto, 0)
	// A change on the same connection is noticed even if the names stay.
	alter(db, plain+" DROP COLUMN id")
	alter(db, plain+" ADD COLUMN id INT")
	insert(plain, 0)
	if _, err := db.Exec("UPDATE " + plain + " SET id = 1"); err != nil {
		t.Fatal(err)
	}
	alter(db, plain+" MODIFY id INT AUTO_INCREMENT(700, 1)")
	insert(plain, 700)
}

// ROLLBACK can bring back another definition of the table, and DDL can also run
// with Query. The names of the columns stay the same in each case.
func TestLastInsertIdAfterRollbackAndQueryIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	const auto, plain = "id INT AUTO_INCREMENT PRIMARY KEY, v INT", "id INT, v INT"
	for _, tc := range []struct {
		name    string
		columns string
		change  func(t *testing.T, db *sql.DB, table string)
		want    int64 // of the INSERT after the change
	}{
		{"rollback", auto, func(t *testing.T, db *sql.DB, table string) {
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			for _, query := range []string{"DROP TABLE " + table, "CREATE TABLE " + table + " (" + plain + ")", "INSERT INTO " + table + " (id, v) VALUES (9, 9)"} {
				if _, err := tx.Exec(query); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
		}, 2},
		{"rollback to a savepoint", auto, func(t *testing.T, db *sql.DB, table string) {
			tx, err := db.Begin()
			if err != nil {
				t.Fatal(err)
			}
			for _, query := range []string{"SAVEPOINT s", "DROP TABLE " + table, "CREATE TABLE " + table + " (" + plain + ")",
				"INSERT INTO " + table + " (id, v) VALUES (9, 9)", "ROLLBACK TO SAVEPOINT s"} {
				if _, err := tx.Exec(query); err != nil {
					t.Fatal(err)
				}
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
		}, 2},
		{"DDL with Query", plain, func(t *testing.T, db *sql.DB, table string) {
			for _, query := range []string{"DELETE FROM " + table, "ALTER TABLE " + table + " MODIFY id INT AUTO_INCREMENT(700, 1)"} {
				rows, err := db.Query(query)
				if err != nil {
					t.Fatal(err)
				}
				if err := rows.Close(); err != nil {
					t.Fatal(err)
				}
			}
		}, 700},
		{"DDL with Query, prepared", plain, func(t *testing.T, db *sql.DB, table string) {
			for _, query := range []string{"DELETE FROM " + table, "ALTER TABLE " + table + " MODIFY id INT AUTO_INCREMENT(700, 1)"} {
				st, err := db.Prepare(query)
				if err != nil {
					t.Fatal(err)
				}
				rows, err := st.Query()
				if err != nil {
					t.Fatal(err)
				}
				if err := errors.Join(rows.Close(), st.Close()); err != nil {
					t.Fatal(err)
				}
			}
		}, 700},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openIntegrationDB(t)
			db.SetMaxOpenConns(1)
			table := newOwnedTable(t, openIntegrationDB(t), "layout", tc.columns)
			insert := func(query string) int64 {
				t.Helper()
				res, err := db.Exec(query)
				if err != nil {
					t.Fatal(err)
				}
				id, err := res.LastInsertId()
				if err != nil {
					t.Fatal(err)
				}
				return id
			}
			insert("INSERT INTO " + table + " (v) VALUES (1)")
			tc.change(t, db, table)
			if id := insert("INSERT INTO " + table + " (v) VALUES (2)"); id != tc.want {
				t.Errorf("LastInsertId = %d, want %d", id, tc.want)
			}
		})
	}
}

// Since 11.2 two users can have tables of the same name. Which one an
// unqualified name means can change on a connection, and a view of another user
// says nothing about the table.
func TestLastInsertIdSameNameOfTwoUsersIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db, other := openIntegrationDB(t), openIntegrationDB(t)
	db.SetMaxOpenConns(1)
	auto := newOwnedTable(t, other, "auto", "id INT AUTO_INCREMENT(50, 1), v INT")
	table := newOwnedTable(t, other, "twice", "id INT, v INT")
	exec := func(db *sql.DB, query string) {
		t.Helper()
		if _, err := db.Exec(query); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	insert := func(into string, want int64) {
		t.Helper()
		res, err := db.Exec("INSERT INTO " + into + " (v) VALUES (1)")
		if err != nil {
			t.Fatal(err)
		}
		if id, err := res.LastInsertId(); id != want || err != nil {
			t.Errorf("INSERT INTO %s: LastInsertId = %d, %v; want %d", into, id, err, want)
		}
	}
	insert(auto, 50)
	insert(integrationConfig(t).user+"."+table, 0)

	var version string
	if err := other.QueryRow("SELECT VERSION()").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(version, "10.") || strings.HasPrefix(version, "11.0.") {
		t.Logf("CUBRID %s has one table of a name", version)
		return
	}
	var users []string
	for _, purpose := range []string{"one", "two"} {
		user := strings.ToUpper(newLiveTableName(t, purpose))
		exec(other, "CREATE USER "+user)
		t.Cleanup(func() { exec(other, "DROP USER "+user) })
		users = append(users, user)
	}
	exec(other, "CREATE VIEW "+users[0]+"."+table+" AS SELECT 1 AS id, 1 AS v FROM db_root")
	t.Cleanup(func() { exec(other, "DROP VIEW "+users[0]+"."+table) })
	exec(other, "CREATE TABLE "+users[1]+"."+table+" (id INT AUTO_INCREMENT(900, 1), v INT)")
	t.Cleanup(func() { exec(other, "DROP TABLE "+users[1]+"."+table) })

	fresh := openIntegrationDB(t)
	fresh.SetMaxOpenConns(1)
	db = fresh
	insert(auto, 51)
	insert(table, 0)
	exec(db, "CALL login('"+users[1]+"', '') ON CLASS db_user")
	insert(table, 900)
}

// The server does not say whether a column of a view is AUTO_INCREMENT, so the
// driver returns the last id of the session.
func TestLastInsertIdOfViewIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	db.SetMaxOpenConns(1)
	auto := newLiveTableName(t, "viewed")
	// A view can be updated only if its table can be referred to. That is an
	// option since 11.0, and the only kind before.
	create := "CREATE TABLE " + auto + " (id INT AUTO_INCREMENT(40, 1), v INT)"
	if _, err := db.Exec(create + " DONT_REUSE_OID"); err != nil {
		if _, err := db.Exec(create); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if _, err := db.Exec("DROP TABLE " + auto); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	if _, err := db.Exec("CREATE VIEW " + auto + "_v AS SELECT id, v FROM " + auto); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := db.Exec("DROP VIEW " + auto + "_v"); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	for want := int64(40); want < 42; want++ {
		res, err := db.Exec("INSERT INTO " + auto + "_v (v) VALUES (1)")
		if err != nil {
			t.Fatal(err)
		}
		if id, err := res.LastInsertId(); id != want || err != nil {
			t.Errorf("LastInsertId = %d, %v; want %d", id, err, want)
		}
	}
}

// Commas and NULLs in a collection are not values of the INSERT.
func TestLastInsertIdWithCollectionIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	table := newOwnedTable(t, db, "coll", "v SET(INT), id INT AUTO_INCREMENT PRIMARY KEY, l LIST(INT)")
	for name, run := range liveInsertPaths {
		db := openIntegrationDB(t)
		db.SetMaxOpenConns(1)
		for _, tc := range []struct {
			query     string // after INSERT INTO t
			args      []any
			generated bool
		}{
			{"VALUES ({1, 2}, NULL, {3})", nil, true},
			{"VALUES ({1, NULL, 2}, %d, {NULL, NULL})", nil, false},
			{"VALUES ({}, NULL, NULL)", nil, true},
			{"SET v = {1, 2}, l = {4, NULL}, id = NULL", nil, true},
			{"SET v = {1, NULL}, id = %d, l = {4, 5}", nil, false},
			{"VALUES ({1, ?}, %d, {?, 1})", []any{1, 2}, false},
			{"(l, v, id) VALUES ({?, 1}, {2, ?}, ?)", []any{1, 2, nil}, true},
			{"(l, v, id) VALUES ({(SELECT MAX(id) FROM T), 1}, {2, ABS(-1)}, NULL)", nil, true},
		} {
			var last int64
			if err := db.QueryRow("SELECT NVL(MAX(id), 0) FROM " + table).Scan(&last); err != nil {
				t.Fatal(err)
			}
			query := strings.Replace(tc.query, "%d", fmt.Sprint(last+1000), 1)
			res, err := run(t, db, "INSERT INTO "+table+" "+strings.Replace(query, "FROM T", "FROM "+table, 1), tc.args...)
			if err != nil {
				t.Fatalf("%s, %s: %v", name, tc.query, err)
			}
			want := int64(0)
			if tc.generated {
				if err := db.QueryRow("SELECT LAST_INSERT_ID()").Scan(&want); err != nil {
					t.Fatal(err)
				}
			}
			if id, err := res.LastInsertId(); id != want || err != nil || tc.generated == (id == 0) {
				t.Errorf("%s, %s: LastInsertId = %d, %v; want %d", name, tc.query, id, err, want)
			}
		}
	}
}

// Where a string with \' in it ends depends on no_backslash_escapes, which a
// session can change.
func TestLastInsertIdWithBackslashIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	ctx := context.Background()
	db := openIntegrationDB(t)
	table := newOwnedTable(t, db, "escaped", "v VARCHAR(100), id INT AUTO_INCREMENT PRIMARY KEY")
	c, err := openIntegrationDB(t).Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	set := func(noEscapes string) {
		t.Helper()
		if _, err := c.ExecContext(ctx, "SET SYSTEM PARAMETERS 'no_backslash_escapes="+noEscapes+"'"); err != nil {
			t.Fatal(err)
		}
	}
	defer set("yes")
	type insert func(query string, args ...any) (sql.Result, error)
	next := int64(1)
	check := func(name string, value string, id int64, res sql.Result, err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got, err := res.LastInsertId(); got != id || err != nil {
			t.Errorf("%s: LastInsertId = %d, %v; want %d", name, got, err, id)
		}
		var stored string
		if err := db.QueryRow("SELECT v FROM " + table + " ORDER BY id DESC LIMIT 1").Scan(&stored); err != nil || stored != value {
			t.Errorf("%s: stored %q, %v; want %q", name, stored, err, value)
		}
	}
	paths := map[string]insert{
		"Exec": func(query string, args ...any) (sql.Result, error) { return c.ExecContext(ctx, query, args...) },
		"Prepare": func(query string, args ...any) (sql.Result, error) {
			st, err := c.PrepareContext(ctx, query)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = st.Close() }()
			return st.ExecContext(ctx, args...)
		},
	}
	into := "INSERT INTO " + table
	for name, run := range paths {
		// Escapes are off by default: \' ends the string.
		res, err := run(into + ` VALUES ('a\', NULL) -- ', 5)`)
		check(name, `a\`, next, res, err)
		res, err = run(into+` VALUES ('C:\', ?)`, nil)
		check(name, `C:\`, next+1, res, err)
		set("no")
		res, err = run(into + ` VALUES ('a\'b', NULL)`)
		check(name, `a'b`, next+2, res, err)
		res, err = run(into+` VALUES ('C:\\', ?)`, nil)
		check(name, `C:\`, next+3, res, err)
		res, err = run(fmt.Sprintf("%s SET v = 'a\\', id = NULL, v = ', id = %d", into, next+100))
		check(name, `a', id = NULL, v = `, 0, res, err)
		set("yes")
		next += 4
		if _, err := db.Exec(fmt.Sprintf("DELETE FROM %s WHERE id > %d", table, next)); err != nil {
			t.Fatal(err)
		}
	}

	// A prepared INSERT keeps the way in which it was compiled.
	st, err := c.PrepareContext(ctx, into+` VALUES ('a\', NULL) -- ', 5)`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	res, err := st.ExecContext(ctx)
	check("prepared", `a\`, next, res, err)
	set("no")
	if res, err = st.ExecContext(ctx); err != nil {
		t.Fatal(err)
	}
	if id, err := res.LastInsertId(); !errors.Is(err, errNoKeyEscapes) {
		t.Errorf("after a change of the parameter: LastInsertId = %d, %v; want an error", id, err)
	}

	// The text itself changes the parameter after its INSERT.
	if res, err = c.ExecContext(ctx, into+` VALUES ('a\'b', NULL); SET SYSTEM PARAMETERS 'no_backslash_escapes=yes'`); err != nil {
		t.Fatal(err)
	}
	if id, err := res.LastInsertId(); !errors.Is(err, errNoKeyBatch) {
		t.Errorf("several statements: LastInsertId = %d, %v; want an error", id, err)
	}
}

// The driver cannot read the columns of the table for a user with only the
// INSERT privilege, and returns the last id of the session.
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
	cfg := integrationConfig(t)
	table := auto
	if err := dba.QueryRow("SELECT COUNT(*) FROM " + cfg.user + "." + auto).Scan(new(int)); err == nil {
		table = cfg.user + "." + auto // since 11.2 another user has to name the owner
	}
	cfg.user, cfg.password = user, "" // CREATE USER above sets no password
	db := sql.OpenDB(&connector{cfg: cfg})
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	var current string
	if err := db.QueryRow("SELECT CURRENT_USER").Scan(&current); err != nil || !strings.EqualFold(current, user) {
		t.Fatalf("connected as %q, %v; want %s", current, err, user)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM " + table).Scan(new(int)); err == nil {
		t.Fatal("the user can read the table")
	}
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

	// Once the user may read the table, the driver sees that a statement gives the id.
	if _, err := dba.Exec("GRANT SELECT ON " + auto + " TO " + user); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { // runs before the REVOKE INSERT and the DROP USER above
		if _, err := dba.Exec("REVOKE SELECT ON " + auto + " FROM " + user); err != nil {
			t.Errorf("REVOKE: %v", err)
		}
	})
	res, err := db.Exec("INSERT INTO " + table + " (id, v) VALUES (1000, 1)")
	if err != nil {
		t.Fatal(err)
	}
	if id, err := res.LastInsertId(); id != 0 || err != nil {
		t.Errorf("after GRANT SELECT: LastInsertId = %d, %v; want 0", id, err)
	}
}

// An autocommitted INSERT ends the other results that are open on its
// connection, and a prepared INSERT can be used many times.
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

// If the connection is lost after an autocommitted INSERT and before the lookup
// of its key, the row is stored, Exec succeeds, and LastInsertId returns an
// error instead of the 0 of a new session.
func TestLastInsertIdConnectionLostIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("integration test")
	}
	db := openIntegrationDB(t)
	auto, _ := newInsertTables(t, db)
	for want := 1; want <= 3; want++ {
		c, err := db.Conn(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		_ = c.Raw(func(dc any) error {
			lost := dc.(*conn)
			lost.casInfo[0] = 1 // no probe before the INSERT
			lost.socket = &closeAtRequest{Conn: lost.socket, at: FuncCheckCas}
			res, err := lost.ExecContext(context.Background(), "INSERT INTO "+auto+" (v) VALUES (1)", nil)
			if err != nil {
				t.Fatalf("Exec: %v", err)
			}
			if id, err := res.LastInsertId(); !errors.Is(err, errKeySessionLost) {
				t.Errorf("LastInsertId = %d, %v; want an error", id, err)
			}
			return nil
		})
		_ = c.Close()
		if n := countRows(t, db, auto); n != want {
			t.Errorf("%d rows in the table, want %d", n, want)
		}
	}
}
