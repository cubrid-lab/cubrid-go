//go:build integration

package dialector

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	cubrid "github.com/cubrid-lab/cubrid-go"
	"gorm.io/gorm"
)

// A nested transaction that fails undoes only its own rows. The outer one goes
// on, with another nested one, and commits.
func TestNestedTransactionIntegration(t *testing.T) {
	db := openLive(t)
	createLiveTable(t, db, &liveRow{}, "id INT AUTO_INCREMENT PRIMARY KEY, kind VARCHAR(16), name VARCHAR(16)")
	inner := errors.New("inner")
	insert := func(tx *gorm.DB, name string) error { return tx.Create(&liveRow{Name: name}).Error }
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := insert(tx, "outer"); err != nil {
			return err
		}
		if err := tx.Transaction(func(nested *gorm.DB) error {
			if err := insert(nested, "undone"); err != nil {
				return err
			}
			return inner
		}); !errors.Is(err, inner) {
			return fmt.Errorf("nested transaction: %w", err)
		}
		return tx.Transaction(func(nested *gorm.DB) error { return insert(nested, "second") })
	})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	if err := openLiveLike(t, db).Model(&liveRow{}).Order("id").Pluck("name", &names).Error; err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(names); got != "[outer second]" {
		t.Errorf("committed rows %s, want [outer second]", got)
	}
}

// The context of a nested transaction ends. Between two statements, only the
// nested work is undone. While a statement waits for a lock, the driver gives up
// the connection, so the outer transaction cannot commit.
func TestEndedNestedContextIntegration(t *testing.T) {
	db := openLive(t)
	createLiveTable(t, db, &liveRow{}, "id INT AUTO_INCREMENT PRIMARY KEY, kind VARCHAR(16), name VARCHAR(16)")
	locked := liveRow{Name: "locked"}
	if err := db.Create(&locked).Error; err != nil {
		t.Fatal(err)
	}
	blocker := db.Begin()
	defer blocker.Rollback()
	if err := blocker.Model(&locked).Update("kind", "k").Error; err != nil {
		t.Fatal(err)
	}

	run := func(waitForLock bool) (nested, outer error) {
		outer = db.Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(&liveRow{Name: "outer"}).Error; err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			nested = tx.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				if err := tx.Create(&liveRow{Name: "nested"}).Error; err != nil {
					return err
				}
				if !waitForLock {
					<-ctx.Done()
				}
				return tx.Model(&locked).Update("kind", "n").Error
			})
			return nil
		})
		return nested, outer
	}
	check := func(step, want string) {
		t.Helper()
		var names []string
		if err := openLiveLike(t, db).Model(&liveRow{}).Order("id").Pluck("name", &names).Error; err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(names); got != want {
			t.Errorf("%s: committed rows %s, want %s", step, got, want)
		}
	}

	nested, outer := run(false)
	if !errors.Is(nested, context.DeadlineExceeded) || outer != nil {
		t.Errorf("between statements: nested error %v, outer error %v", nested, outer)
	}
	check("between statements", "[locked outer]")

	nested, outer = run(true)
	if nested == nil || outer == nil {
		t.Errorf("during a statement: nested error %v, outer error %v", nested, outer)
	}
	check("during a statement", "[locked outer]")
}

// If the server refuses the rollback to a savepoint, nothing is committed.
func TestRefusedRollbackToIntegration(t *testing.T) {
	db := openLive(t)
	createLiveTable(t, db, &liveRow{}, "id INT AUTO_INCREMENT PRIMARY KEY, kind VARCHAR(16), name VARCHAR(16)")
	tx := db.Begin()
	if err := tx.Create(&liveRow{Name: "a"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := tx.RollbackTo("never_set").Error; err == nil {
		t.Error("the rollback to an unknown savepoint returned no error")
	}
	if err := tx.Commit().Error; err == nil {
		t.Error("the commit returned no error")
	}
	var count int64
	if err := db.Model(&liveRow{}).Count(&count).Error; err != nil || count != 0 {
		t.Errorf("%d rows, error %v, want none", count, err)
	}
}

// openLiveLike opens a second pool that sees the tables of db, so that a read
// shows what was committed.
func openLiveLike(t *testing.T, db *gorm.DB) *gorm.DB {
	t.Helper()
	other := openLive(t)
	other.NamingStrategy = db.NamingStrategy
	return other
}

type liveParent struct{ ID int }

type liveChild struct {
	ID           int
	LiveParentID int
	Code         string
}

// The server's code for a violated key becomes the error of GORM.
func TestTranslateErrorIntegration(t *testing.T) {
	db := openLive(t)
	createLiveTable(t, db, &liveParent{}, "id INT PRIMARY KEY")
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(&liveParent{}); err != nil {
		t.Fatal(err)
	}
	createLiveTable(t, db, &liveChild{}, "id INT PRIMARY KEY, live_parent_id INT, code VARCHAR(16) UNIQUE, "+
		"FOREIGN KEY (live_parent_id) REFERENCES "+stmt.Table+" (id)")
	if err := db.Create(&liveParent{ID: 1}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&liveChild{ID: 1, LiveParentID: 1, Code: "a"}).Error; err != nil {
		t.Fatal(err)
	}

	for name, tc := range map[string]struct {
		write func(*gorm.DB) error
		want  error
	}{
		"primary key":   {func(db *gorm.DB) error { return db.Create(&liveChild{ID: 1, LiveParentID: 1, Code: "b"}).Error }, gorm.ErrDuplicatedKey},
		"unique column": {func(db *gorm.DB) error { return db.Create(&liveChild{ID: 2, LiveParentID: 1, Code: "a"}).Error }, gorm.ErrDuplicatedKey},
		"no parent":     {func(db *gorm.DB) error { return db.Create(&liveChild{ID: 2, LiveParentID: 9, Code: "b"}).Error }, gorm.ErrForeignKeyViolated},
		"parent in use": {func(db *gorm.DB) error { return db.Delete(&liveParent{ID: 1}).Error }, gorm.ErrForeignKeyViolated},
		"another error": {func(db *gorm.DB) error { return db.Exec("SELECT FROM").Error }, nil},
	} {
		for _, on := range []bool{true, false} {
			db.TranslateError = on
			err := tc.write(db)
			var violation *cubrid.IntegrityError
			if err == nil || errors.As(err, &violation) != (tc.want != nil) {
				t.Errorf("%s: error %v", name, err)
			}
			for _, translated := range []error{gorm.ErrDuplicatedKey, gorm.ErrForeignKeyViolated} {
				if want := on && translated == tc.want; errors.Is(err, translated) != want {
					t.Errorf("%s, TranslateError %v: %v is %q: %v, want %v", name, on, err, translated, !want, want)
				}
			}
		}
	}
}
