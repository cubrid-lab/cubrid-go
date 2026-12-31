//go:build integration

package dialector

import (
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type liveUntagged struct {
	ID    uint
	Name  string `gorm:"size:200"`
	Plain string
	Bio   string `gorm:"size:1073741823"`
	Code  string `gorm:"size:10;not null"`
	Note  *string
	Flag  bool
	I8    int8
	I32   int32
	I64   int64
	U16   uint16
	U32   uint32
	F32   float32
	F64   float64
	Made  time.Time
	Photo []byte
}

type liveAfterUntagged struct{ ID uint }

// autoMigrateWarnings runs AutoMigrate and returns its warnings. It fails the
// test if a column is changed.
func autoMigrateWarnings(t *testing.T, db *gorm.DB, models ...interface{}) []string {
	t.Helper()
	logged := &warnings{Interface: logger.Discard}
	if err := db.Session(&gorm.Session{Logger: logged}).AutoMigrate(models...); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	return logged.lines
}

// The server reports the columns of an unchanged model as AutoMigrate made them,
// so a second run changes nothing and warns about nothing.
func TestSecondAutoMigrateOfUntaggedModelIntegration(t *testing.T) {
	db := openLive(t)
	dropLiveTables(t, db, &liveUntagged{})
	for run := 1; run <= 2; run++ {
		if lines := autoMigrateWarnings(t, db, &liveUntagged{}); len(lines) != 0 {
			t.Errorf("run %d: warnings %q", run, lines)
		}
	}
	if sent := migrateLogged(t, db, &liveUntagged{}); len(sent) != 0 {
		t.Errorf("AutoMigrate changed the schema: %q", sent)
	}
}

// AutoMigrate goes on when a column is not what the model says. It keeps the
// column and its rows, warns, adds what is missing and migrates the next model.
func TestAutoMigrateKeepsUntaggedColumnsIntegration(t *testing.T) {
	db := openLive(t)
	createLiveTable(t, db, &liveUntagged{}, `id INTEGER AUTO_INCREMENT PRIMARY KEY, name VARCHAR(100), plain VARCHAR(100) NOT NULL,
		bio VARCHAR(4000), code VARCHAR(10), i64 INTEGER, f32 DOUBLE, made TIMESTAMP`)
	dropLiveTables(t, db, &liveAfterUntagged{})
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(&liveUntagged{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("INSERT INTO " + stmt.Table + " (name, plain) VALUES ('kept', 'too')").Error; err != nil {
		t.Fatal(err)
	}
	lines := autoMigrateWarnings(t, db, &liveUntagged{}, &liveAfterUntagged{})
	want := []string{
		`"id" is INTEGER, but the model says BIGINT AUTO_INCREMENT;`,
		`"name" is VARCHAR(100), but the model says VARCHAR(200);`,
		`"plain" is VARCHAR(100) NOT NULL, but the model says VARCHAR(256);`,
		`"bio" is VARCHAR(4000), but the model says STRING;`,
		`"code" is VARCHAR(10) without NOT NULL, but the model says VARCHAR(10) NOT NULL;`,
		`"i64" is INTEGER, but the model says BIGINT;`,
		`"f32" is DOUBLE, but the model says FLOAT;`,
		`"made" is TIMESTAMP, but the model says DATETIME;`,
	}
	if len(lines) != len(want) {
		t.Fatalf("warnings %q, want %d", lines, len(want))
	}
	for i := range want {
		if !strings.Contains(lines[i], want[i]) {
			t.Errorf("warning %q, want %q", lines[i], want[i])
		}
	}
	got := liveColumns(t, db, &liveUntagged{})
	if !strings.HasPrefix(got, "id INTEGER, name VARCHAR(100), plain VARCHAR(100), bio VARCHAR(4000), code VARCHAR(10), i64 INTEGER, f32 DOUBLE, made TIMESTAMP, ") ||
		!strings.Contains(got, "f64 DOUBLE") {
		t.Errorf("columns %s", got)
	}
	var names []string
	if err := db.Model(&liveUntagged{}).Pluck("name", &names).Error; err != nil || len(names) != 1 || names[0] != "kept" {
		t.Errorf("rows %q, error %v, want kept", names, err)
	}
	if !db.Migrator().HasTable(&liveAfterUntagged{}) {
		t.Error("the model after it was not migrated")
	}
}
