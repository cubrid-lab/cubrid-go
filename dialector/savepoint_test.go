package dialector

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"testing"

	"gorm.io/gorm"
)

// beginningPool is a recordingPool that can begin a transaction.
type beginningPool struct{ recordingPool }

func (p *beginningPool) BeginTx(context.Context, *sql.TxOptions) (gorm.ConnPool, error) {
	p.sent = append(p.sent, "BEGIN")
	return &transactionPool{p}, nil
}

type transactionPool struct{ *beginningPool }

func (p *transactionPool) Commit() error   { p.sent = append(p.sent, "COMMIT"); return nil }
func (p *transactionPool) Rollback() error { p.sent = append(p.sent, "ROLLBACK"); return nil }

func openTransactions(t *testing.T, config gorm.Config) (*gorm.DB, *beginningPool) {
	t.Helper()
	pool := &beginningPool{}
	config.SkipDefaultTransaction = true
	db, err := gorm.Open(&Dialector{conn: pool}, &config)
	if err != nil {
		t.Fatal(err)
	}
	return db, pool
}

// savepointID is the number that GORM puts in the name of its savepoints.
var savepointID = regexp.MustCompile(`sp\d+`)

func (p *beginningPool) log() string {
	return savepointID.ReplaceAllString(strings.Join(p.sent, "; "), "sp")
}

// A nested db.Transaction that fails undoes only its own work.
func TestNestedTransactionUsesSavepoint(t *testing.T) {
	inner := errors.New("inner")
	for name, tc := range map[string]struct {
		result error
		config gorm.Config
		want   string
	}{
		"nested fails":    {inner, gorm.Config{}, "BEGIN; UPDATE t SET a = 1; SAVEPOINT sp; UPDATE t SET b = 1; ROLLBACK TO SAVEPOINT sp; COMMIT"},
		"nested succeeds": {nil, gorm.Config{}, "BEGIN; UPDATE t SET a = 1; SAVEPOINT sp; UPDATE t SET b = 1; COMMIT"},
		"turned off":      {inner, gorm.Config{DisableNestedTransaction: true}, "BEGIN; UPDATE t SET a = 1; UPDATE t SET b = 1; COMMIT"},
	} {
		db, pool := openTransactions(t, tc.config)
		err := db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Exec("UPDATE t SET a = 1").Error; err != nil {
				return err
			}
			if err := tx.Transaction(func(nested *gorm.DB) error {
				if err := nested.Exec("UPDATE t SET b = 1").Error; err != nil {
					return err
				}
				return tc.result
			}); !errors.Is(err, tc.result) {
				return err
			}
			return nil
		})
		if err != nil || pool.log() != tc.want {
			t.Errorf("%s: error %v\n got %s\nwant %s", name, err, pool.log(), tc.want)
		}
	}
}

// The name is part of the SQL text, so only a plain identifier is sent.
func TestSavePointNames(t *testing.T) {
	for _, name := range []string{"before_import", "sp1", "_x"} {
		db, pool := openTransactions(t, gorm.Config{})
		tx := db.Begin()
		if err := errors.Join(tx.SavePoint(name).Error, tx.RollbackTo(name).Error); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		want := "BEGIN; SAVEPOINT " + name + "; ROLLBACK TO SAVEPOINT " + name
		if got := strings.Join(pool.sent, "; "); got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
	for _, name := range []string{"", "1a", "a b", "x; DROP TABLE t", "x\n", `"x"`, "저장점"} {
		db, pool := openTransactions(t, gorm.Config{})
		tx := db.Begin()
		saved, rolledBack := tx.Session(&gorm.Session{}).SavePoint(name).Error, tx.Session(&gorm.Session{}).RollbackTo(name).Error
		for _, err := range []error{saved, rolledBack} {
			if err == nil || !strings.Contains(err.Error(), "cubrid: invalid savepoint name") {
				t.Errorf("%q: error %v", name, err)
			}
		}
		if len(pool.sent) != 1 {
			t.Errorf("%q was sent: %q", name, pool.sent)
		}
	}
}
