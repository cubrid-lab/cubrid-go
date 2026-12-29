//go:build integration

package dialector

import (
	"errors"
	"fmt"
	"testing"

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
