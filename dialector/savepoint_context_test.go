package dialector

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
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
func (c txConn) Begin() (driver.Tx, error)                 { c.server.record("BEGIN"); return c, nil }
func (c txConn) Commit() error                             { c.server.record("COMMIT"); return nil }
func (c txConn) Rollback() error                           { c.server.record("ROLLBACK"); return nil }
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
	savepointRollbackLimit = 10 * time.Millisecond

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
