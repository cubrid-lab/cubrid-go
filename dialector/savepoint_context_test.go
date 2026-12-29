package dialector

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// txServer stands in for the driver and the server behind a real sql.DB, so
// database/sql applies its own rules for contexts and transactions.
type txServer struct {
	mu   sync.Mutex
	sent []string
	// exec answers a statement. Without it, each statement succeeds.
	exec func(ctx context.Context, query string) error
	// begin is the error of BEGIN.
	begin error
	// rollback answers ROLLBACK. Without it, ROLLBACK succeeds.
	rollback func() error
}

func (s *txServer) record(query string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, query)
}

func (s *txServer) log() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return savepointID.ReplaceAllString(strings.Join(s.sent, "; "), "sp")
}

func (s *txServer) Connect(context.Context) (driver.Conn, error) { return txConn{s}, nil }
func (s *txServer) Driver() driver.Driver                        { return nil }

type txConn struct{ server *txServer }

func (c txConn) Prepare(query string) (driver.Stmt, error) { return txStmt{c, query}, nil }
func (c txConn) Close() error                              { return nil }
func (c txConn) Begin() (driver.Tx, error)                 { c.server.record("BEGIN"); return c, c.server.begin }
func (c txConn) Commit() error                             { c.server.record("COMMIT"); return nil }
func (c txConn) Rollback() error {
	c.server.record("ROLLBACK")
	if c.server.rollback != nil {
		return c.server.rollback()
	}
	return nil
}
func (c txConn) ExecContext(ctx context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.server.record(query)
	if c.server.exec != nil {
		if err := c.server.exec(ctx, query); err != nil {
			return nil, err
		}
	}
	return driver.RowsAffected(1), nil
}

type txStmt struct {
	conn  txConn
	query string
}

func (s txStmt) Close() error  { return nil }
func (s txStmt) NumInput() int { return 0 }
func (s txStmt) Exec([]driver.Value) (driver.Result, error) {
	return s.conn.ExecContext(context.Background(), s.query, nil)
}
func (s txStmt) Query([]driver.Value) (driver.Rows, error) { return nil, errors.New("not used") }

func (s *txServer) open(t *testing.T, config gorm.Config) *gorm.DB {
	t.Helper()
	sqlDB := sql.OpenDB(s)
	t.Cleanup(func() { _ = sqlDB.Close() })
	config.Logger = logger.Discard
	db, err := gorm.Open(OpenDB(sqlDB), &config)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

// optionalPart runs a transaction that goes on when its nested one fails, as an
// application does for a part that it can leave out. The context of the nested
// transaction ends between its two statements if end is set.
func optionalPart(db *gorm.DB, end bool) (nested, after, outer error) {
	outer = db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("UPDATE t SET a = 1").Error; err != nil {
			return err
		}
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		nested = tx.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("UPDATE t SET b = 1").Error; err != nil {
				return err
			}
			if end {
				cancel()
			}
			return errors.Join(tx.Exec("UPDATE t SET b = 2").Error, errors.New("left out"))
		})
		after = tx.Exec("UPDATE t SET c = 1").Error
		return nil
	})
	return nested, after, outer
}

// database/sql sends nothing with a context that has ended. The rollback to the
// savepoint must be sent all the same, or the outer transaction commits the
// first half of the nested one.
func TestEndedNestedContextStillRollsBack(t *testing.T) {
	for name, config := range map[string]gorm.Config{"plain": {}, "PrepareStmt": {PrepareStmt: true}} {
		server := &txServer{}
		nested, after, outer := optionalPart(server.open(t, config), true)
		if !errors.Is(nested, context.Canceled) || after != nil || outer != nil {
			t.Errorf("%s: nested error %v, next statement %v, outer error %v", name, nested, after, outer)
		}
		want := "BEGIN; UPDATE t SET a = 1; SAVEPOINT sp; UPDATE t SET b = 1; ROLLBACK TO SAVEPOINT sp; UPDATE t SET c = 1; COMMIT"
		if got := server.log(); got != want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, want)
		}
	}
}

// GORM drops the error of a rollback to a savepoint. The work of the nested
// transaction is then still there, so the outer one must not commit it.
func TestFailedSavepointRollbackEndsTheTransaction(t *testing.T) {
	defer func(limit time.Duration) { savepointRollbackLimit = limit }(savepointRollbackLimit)
	savepointRollbackLimit = 100 * time.Millisecond

	isRollback := func(query string) bool { return strings.HasPrefix(query, "ROLLBACK TO") }
	lost := false
	for name, tc := range map[string]struct {
		end  bool // the context of the nested transaction
		exec func(ctx context.Context, query string) error
	}{
		"refused by the server": {false, func(_ context.Context, query string) error {
			if isRollback(query) {
				return errors.New("refused by the server")
			}
			return nil
		}},
		"no answer": {true, func(ctx context.Context, query string) error {
			if isRollback(query) {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(10 * time.Second):
				}
			}
			return nil
		}},
		"connection lost": {false, func(_ context.Context, query string) error {
			if lost {
				return driver.ErrBadConn
			}
			if lost = strings.HasSuffix(query, "b = 2"); lost {
				return errors.New("connection lost")
			}
			return nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			server := &txServer{exec: tc.exec}
			start := time.Now()
			nested, after, outer := optionalPart(server.open(t, gorm.Config{}), tc.end)
			if nested == nil || !errors.Is(after, sql.ErrTxDone) || !errors.Is(outer, sql.ErrTxDone) {
				t.Errorf("nested error %v, next statement %v, outer error %v", nested, after, outer)
			}
			if got := server.log(); strings.Contains(got, "COMMIT") || strings.Contains(got, "SET c") || !strings.HasSuffix(got, "; ROLLBACK") {
				t.Errorf("sent %s, want no COMMIT and ROLLBACK at the end", got)
			}
			if took := time.Since(start); took > 5*time.Second {
				t.Errorf("took %v", took)
			}
		})
	}
}

// The error of an explicit RollbackTo says what happened to the transaction.
func TestExplicitRollbackToReportsTheEndOfTheTransaction(t *testing.T) {
	refused := errors.New("refused by the server")
	server := &txServer{exec: func(_ context.Context, query string) error {
		if strings.HasPrefix(query, "ROLLBACK TO") {
			return refused
		}
		return nil
	}}
	tx := server.open(t, gorm.Config{}).Begin()
	err := tx.RollbackTo("unknown").Error
	if !errors.Is(err, refused) || !strings.Contains(err.Error(), "whole transaction") {
		t.Errorf("error %v", err)
	}
	if err := tx.Session(&gorm.Session{NewDB: true}).Commit().Error; !errors.Is(err, sql.ErrTxDone) {
		t.Errorf("commit: %v, want %v", err, sql.ErrTxDone)
	}
}

// ROLLBACK takes no context, so a server that does not answer it could hold the
// caller forever. The error must come in time and must not say that the
// transaction is rolled back when nobody knows that. Nothing may be committed.
func TestUnconfirmedRollbackOfTheTransaction(t *testing.T) {
	defer func(limit time.Duration) { savepointRollbackLimit = limit }(savepointRollbackLimit)
	savepointRollbackLimit = 100 * time.Millisecond

	refused, failed := errors.New("refused by the server"), errors.New("rollback failed")
	refuse := func(_ context.Context, query string) error {
		if strings.HasPrefix(query, "ROLLBACK TO") {
			return refused
		}
		return nil
	}
	for _, prepare := range []bool{false, true} {
		for name, blocked := range map[string]bool{"no answer": true, "failed": false} {
			for _, nested := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, nested %v, PrepareStmt %v", name, nested, prepare), func(t *testing.T) {
					answer := make(chan struct{})
					release := sync.OnceFunc(func() { close(answer) })
					defer release()
					defer time.AfterFunc(5*time.Second, release).Stop() // ends a test that hangs
					server := &txServer{exec: refuse, rollback: func() error {
						if blocked {
							<-answer
							return nil
						}
						return failed
					}}
					db := server.open(t, gorm.Config{PrepareStmt: prepare})
					start := time.Now()
					if nested {
						_, after, outer := optionalPart(db, true)
						if !errors.Is(after, sql.ErrTxDone) || !errors.Is(outer, sql.ErrTxDone) {
							t.Errorf("next statement %v, outer error %v, want %v", after, outer, sql.ErrTxDone)
						}
					} else {
						tx := db.Begin()
						err := tx.RollbackTo("unknown").Error
						if !errors.Is(err, refused) || errors.Is(err, failed) == blocked {
							t.Errorf("error %v", err)
						}
						if !strings.Contains(err.Error(), "the rollback of the whole transaction is not confirmed") {
							t.Errorf("error %v, want one that says that the rollback is not confirmed", err)
						}
						if err := tx.Session(&gorm.Session{NewDB: true}).Commit().Error; !errors.Is(err, sql.ErrTxDone) {
							t.Errorf("commit: %v, want %v", err, sql.ErrTxDone)
						}
					}
					if took := time.Since(start); took > 4*time.Second {
						t.Errorf("took %v", took)
					}
					if got := server.log(); strings.Contains(got, "COMMIT") || !strings.HasSuffix(got, "; ROLLBACK") {
						t.Errorf("sent %s, want no COMMIT and ROLLBACK at the end", got)
					}
					// The connection is held until the driver answers, and no longer.
					pool, err := db.DB()
					if err != nil {
						t.Fatal(err)
					}
					if inUse := pool.Stats().InUse == 1; inUse != blocked {
						t.Errorf("connection in use before the answer: %v, want %v", inUse, blocked)
					}
					release()
					for end := time.Now().Add(5 * time.Second); pool.Stats().InUse != 0; time.Sleep(time.Millisecond) {
						if time.Now().After(end) {
							t.Fatal("the connection is still in use after the answer")
						}
					}
				})
			}
		}
	}
}

// The limit counts from the end of the nested context. Until then, undoing much
// work may take as long as it needs.
func TestSavepointRollbackLimitStartsWithTheEndOfTheContext(t *testing.T) {
	defer func(limit time.Duration) { savepointRollbackLimit = limit }(savepointRollbackLimit)
	savepointRollbackLimit = time.Millisecond

	server := &txServer{exec: func(ctx context.Context, query string) error {
		if strings.HasPrefix(query, "ROLLBACK TO") {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(100 * time.Millisecond):
			}
		}
		return nil
	}}
	if _, after, outer := optionalPart(server.open(t, gorm.Config{}), false); after != nil || outer != nil {
		t.Errorf("next statement %v, outer error %v", after, outer)
	}
}

// GORM sends nothing for a handle that keeps an earlier error, but a rollback
// often follows an error.
func TestRollbackToAfterAnErrorIsSent(t *testing.T) {
	server := &txServer{}
	tx := server.open(t, gorm.Config{}).Begin()
	tx.SavePoint("a")
	_ = tx.AddError(gorm.ErrInvalidData)
	if err := tx.RollbackTo("a").Error; !errors.Is(err, gorm.ErrInvalidData) {
		t.Errorf("error %v, want the earlier one", err)
	}
	if got, want := server.log(), "BEGIN; SAVEPOINT a; ROLLBACK TO SAVEPOINT a"; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

// When Begin fails, GORM keeps its error in the handle, and a nil transaction.
// RollbackTo returns the error, as SavePoint does, and sends nothing.
func TestRollbackToAfterFailedBegin(t *testing.T) {
	refused := errors.New("connection refused")
	handles := map[string]func(tx *gorm.DB) *gorm.DB{
		"same":         func(tx *gorm.DB) *gorm.DB { return tx },
		"Session":      func(tx *gorm.DB) *gorm.DB { return tx.Session(&gorm.Session{}) },
		"NewDB":        func(tx *gorm.DB) *gorm.DB { return tx.Session(&gorm.Session{NewDB: true}) },
		"WithContext":  func(tx *gorm.DB) *gorm.DB { return tx.WithContext(context.Background()) },
		"Debug":        func(tx *gorm.DB) *gorm.DB { return tx.Debug() },
		"Table":        func(tx *gorm.DB) *gorm.DB { return tx.Table("t") },
		"PrepareStmt":  func(tx *gorm.DB) *gorm.DB { return tx.Session(&gorm.Session{PrepareStmt: true}) },
		"after errors": func(tx *gorm.DB) *gorm.DB { return tx.Exec("UPDATE t SET a = 1").SavePoint("sp1") },
	}
	begins := map[string]func(t *testing.T, config gorm.Config) (*gorm.DB, func() string){
		"database": func(t *testing.T, config gorm.Config) (*gorm.DB, func() string) {
			server := &txServer{begin: refused}
			return server.open(t, config).Begin(), server.log
		},
		"one connection": func(t *testing.T, config gorm.Config) (*gorm.DB, func() string) {
			server := &txServer{begin: refused}
			var tx *gorm.DB
			if err := server.open(t, config).Connection(func(db *gorm.DB) error { tx = db.Begin(); return nil }); err != nil {
				t.Fatal(err)
			}
			return tx, server.log
		},
		"own pool": func(t *testing.T, config gorm.Config) (*gorm.DB, func() string) {
			pool := &refusingPool{refused: refused}
			config.Logger, config.DisableAutomaticPing = logger.Discard, true
			db, err := gorm.Open(&Dialector{conn: pool}, &config)
			if err != nil {
				t.Fatal(err)
			}
			return db.Begin(), func() string { return "BEGIN" + strings.Join(pool.sent, "; ") }
		},
	}
	for beginName, begin := range begins {
		for _, prepare := range []bool{false, true} {
			for handleName, handle := range handles {
				tx, sent := begin(t, gorm.Config{PrepareStmt: prepare})
				if tx.Error == nil {
					t.Fatal("Begin returned no error")
				}
				if err := handle(tx).RollbackTo("sp1").Error; !errors.Is(err, refused) {
					t.Errorf("%s, PrepareStmt %v, %s: error %v, want %v", beginName, prepare, handleName, err, refused)
				}
				if got := sent(); got != "BEGIN" {
					t.Errorf("%s, PrepareStmt %v, %s: sent %s", beginName, prepare, handleName, got)
				}
			}
			// An application can clear the error. There is still no transaction.
			tx, _ := begin(t, gorm.Config{PrepareStmt: prepare})
			if beginName == "database" {
				tx = tx.Session(&gorm.Session{PrepareStmt: true})
			}
			tx.Error = nil
			if err := tx.RollbackTo("sp1").Error; !errors.Is(err, gorm.ErrInvalidTransaction) {
				t.Errorf("%s, PrepareStmt %v, cleared error: %v", beginName, prepare, err)
			}
		}
	}
}

// refusingPool is a pool of the application that cannot begin a transaction.
type refusingPool struct {
	recordingPool
	refused error
}

func (p *refusingPool) BeginTx(context.Context, *sql.TxOptions) (gorm.ConnPool, error) {
	return nil, p.refused
}

// After a commit, the work is stored. The error must not say that it is rolled back.
func TestRollbackToAfterTheEndOfTheTransaction(t *testing.T) {
	for name, end := range map[string]func(tx *gorm.DB) *gorm.DB{"COMMIT": (*gorm.DB).Commit, "ROLLBACK": (*gorm.DB).Rollback} {
		for _, prepare := range []bool{false, true} {
			server := &txServer{}
			tx := server.open(t, gorm.Config{PrepareStmt: prepare}).Begin()
			tx.SavePoint("a")
			if err := end(tx).Error; err != nil {
				t.Fatal(err)
			}
			if err := tx.RollbackTo("a").Error; err != sql.ErrTxDone {
				t.Errorf("%s, PrepareStmt %v: error %v, want %v", name, prepare, err, sql.ErrTxDone)
			}
			if got, want := server.log(), "BEGIN; SAVEPOINT a; "+name; got != want {
				t.Errorf("PrepareStmt %v: sent %s, want %s", prepare, got, want)
			}
		}
	}
}

// A nested transaction on the same handle leaves the error of its rollback in
// the handle. So a later statement returns that error, and not sql.ErrTxDone,
// but the commit has both.
func TestFailedSavepointRollbackOnTheSameHandle(t *testing.T) {
	refused := errors.New("refused by the server")
	server := &txServer{exec: func(_ context.Context, query string) error {
		if strings.HasPrefix(query, "ROLLBACK TO") {
			return refused
		}
		return nil
	}}
	var after error
	outer := server.open(t, gorm.Config{}).Transaction(func(tx *gorm.DB) error {
		_ = tx.Transaction(func(*gorm.DB) error { return errors.New("left out") })
		after = tx.Exec("UPDATE t SET c = 1").Error
		return nil
	})
	if !errors.Is(after, refused) || !strings.Contains(after.Error(), "whole transaction") {
		t.Errorf("next statement: %v", after)
	}
	if !errors.Is(outer, sql.ErrTxDone) || !strings.Contains(outer.Error(), "whole transaction") {
		t.Errorf("outer error: %v", outer)
	}
	if got, want := server.log(), "BEGIN; SAVEPOINT sp; ROLLBACK TO SAVEPOINT sp; ROLLBACK"; got != want {
		t.Errorf("sent %s, want %s", got, want)
	}
}
