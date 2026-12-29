//go:build integration

// The live tests of this module need a CUBRID server. CUBRID_GO_TEST_DSN names
// it, as for the driver. Nothing here skips: a missing server is a failure. CI
// starts them from TestDialectorIntegration in the driver module.
package dialector

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

// openLive connects to the test server. Every table that a model names gets a
// prefix that only this test uses, such as go_test_1f0c9a7e2b4d6c88_.
func openLive(t *testing.T) *gorm.DB {
	t.Helper()
	dsn := os.Getenv("CUBRID_GO_TEST_DSN")
	if dsn == "" {
		dsn = "cubrid://dba:@localhost:33000/testdb?autocommit=true"
	}
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	db, err := gorm.Open(Open(dsn), &gorm.Config{
		Logger:         logger.Default.LogMode(logger.Silent),
		NamingStrategy: schema.NamingStrategy{TablePrefix: "go_test_" + hex.EncodeToString(suffix[:]) + "_"},
	})
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = sqlDB.Close() })
	return db
}

// createLiveTable creates the table of model and drops it after the test. It
// uses plain DDL, so that these tests do not depend on the migrator.
func createLiveTable(t *testing.T, db *gorm.DB, model interface{}, columns string) {
	t.Helper()
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(model); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("CREATE TABLE " + stmt.Table + " (" + columns + ")").Error; err != nil {
		t.Fatalf("CREATE TABLE %s: %v", stmt.Table, err)
	}
	t.Cleanup(func() {
		if err := db.Exec("DROP TABLE " + stmt.Table).Error; err != nil {
			t.Errorf("DROP TABLE %s: %v", stmt.Table, err)
		}
	})
}

type liveRow struct {
	ID   int `gorm:"primaryKey;autoIncrement"`
	Kind string
	Name string
}

// Limit and Order decide how many and which rows an UPDATE or DELETE changes. A
// form that CUBRID cannot run changes none.
func TestLimitedUpdateAndDeleteIntegration(t *testing.T) {
	db := openLive(t)
	createLiveTable(t, db, &liveRow{}, "id INT AUTO_INCREMENT PRIMARY KEY, kind VARCHAR(16), name VARCHAR(16)")
	rows := []liveRow{{Kind: "k", Name: "a"}, {Kind: "k", Name: "b"}, {Kind: "k", Name: "c"}}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	all := func() *gorm.DB { return db.Model(&liveRow{}).Where("kind = ?", "k") }
	check := func(step string, tx *gorm.DB, affected int64, want string) {
		t.Helper()
		if tx.Error != nil || tx.RowsAffected != affected {
			t.Errorf("%s: error %v, %d rows affected, want %d", step, tx.Error, tx.RowsAffected, affected)
		}
		var names []string
		if err := db.Model(&liveRow{}).Order("id").Pluck("name", &names).Error; err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(names); got != want {
			t.Fatalf("%s: rows %s, want %s", step, got, want)
		}
	}
	refused := func(step string, tx *gorm.DB, want string) {
		t.Helper()
		if tx.Error == nil {
			t.Errorf("%s: no error", step)
		}
		check(step, &gorm.DB{}, 0, want)
	}

	check("update, order and limit", all().Order("id DESC").Limit(1).Update("name", "z"), 1, "[a b z]")
	check("update, limit larger than the table", all().Limit(9).Update("name", gorm.Expr("name || ?", "1")), 3, "[a1 b1 z1]")
	check("update, order without limit", all().Order("id").Update("kind", "k"), 3, "[a1 b1 z1]")
	// First leaves its ORDER BY and LIMIT 1 on the chained update.
	check("update chained to First", db.First(&liveRow{}, rows[1].ID).Update("name", "b2"), 1, "[a1 b2 z1]")
	refused("update, offset", all().Offset(1).Update("name", "x"), "[a1 b2 z1]")
	refused("delete, order and limit", all().Order("id").Limit(1).Delete(&liveRow{}), "[a1 b2 z1]")
	refused("delete, offset", all().Limit(1).Offset(1).Delete(&liveRow{}), "[a1 b2 z1]")

	tx := all().Where("name <> ?", "z1").Limit(1).Delete(&liveRow{})
	var left int64
	if err := db.Model(&liveRow{}).Count(&left).Error; tx.Error != nil || tx.RowsAffected != 1 || err != nil || left != 2 {
		t.Fatalf("delete, limit: error %v, %d rows affected; %d rows left, error %v", tx.Error, tx.RowsAffected, left, err)
	}
}

type liveSoftRow struct {
	ID        int
	DeletedAt gorm.DeletedAt
}

// A soft delete is an UPDATE, so both the order and the limit apply to it.
func TestLimitedSoftDeleteIntegration(t *testing.T) {
	db := openLive(t)
	createLiveTable(t, db, &liveSoftRow{}, "id INT PRIMARY KEY, deleted_at DATETIME")
	if err := db.Create(&[]liveSoftRow{{ID: 1}, {ID: 2}, {ID: 3}}).Error; err != nil {
		t.Fatal(err)
	}
	tx := db.Where("id > ?", 0).Order("id DESC").Limit(2).Delete(&liveSoftRow{})
	if tx.Error != nil || tx.RowsAffected != 2 {
		t.Fatalf("delete: error %v, %d rows affected", tx.Error, tx.RowsAffected)
	}
	var left []int
	if err := db.Model(&liveSoftRow{}).Pluck("id", &left).Error; err != nil || fmt.Sprint(left) != "[1]" {
		t.Fatalf("rows left %v, error %v, want [1]", left, err)
	}
}

type liveArchivedRow struct {
	ID       int
	Archived archivedFlag `gorm:"type:int"`
}

// Here the value of the model turns a delete that the check took for a soft
// delete into a DELETE. It keeps its ORDER BY, so the server must refuse it.
func TestServerRefusesOrderedDeleteIntegration(t *testing.T) {
	db := openLive(t)
	createLiveTable(t, db, &liveArchivedRow{}, "id INT PRIMARY KEY, archived INT")
	for id := 1; id <= 3; id++ {
		if err := db.Model(&liveArchivedRow{}).Create(map[string]interface{}{"id": id, "archived": 0}).Error; err != nil {
			t.Fatal(err)
		}
	}
	err := db.Where("id > ?", 0).Order("id DESC").Limit(1).Delete(&liveArchivedRow{Archived: true}).Error
	var left int64
	if countErr := db.Model(&liveArchivedRow{}).Count(&left).Error; err == nil || countErr != nil || left != 3 {
		t.Fatalf("delete: error %v; %d rows left, error %v, want an error and 3 rows", err, left, countErr)
	}
}

type liveUpsert struct {
	ID   int `gorm:"primaryKey;autoIncrement"`
	Code string
	Name string
}

// DoNothing, DoUpdates, UpdateAll and Save write the expected rows, and a
// duplicate does not leave an ID in the struct that no row has.
func TestUpsertIntegration(t *testing.T) {
	db := openLive(t)
	createLiveTable(t, db, &liveUpsert{}, "id INT AUTO_INCREMENT PRIMARY KEY, code VARCHAR(16) UNIQUE, name VARCHAR(16)")
	check := func(step string, tx *gorm.DB, affected int64, want string) {
		t.Helper()
		if tx.Error != nil || tx.RowsAffected != affected {
			t.Errorf("%s: error %v, %d rows affected, want %d", step, tx.Error, tx.RowsAffected, affected)
		}
		var rows []liveUpsert
		if err := db.Order("code").Find(&rows).Error; err != nil {
			t.Fatal(err)
		}
		got := ""
		for _, r := range rows {
			got += r.Code + "=" + r.Name + ";"
		}
		if got != want {
			t.Fatalf("%s: rows %q, want %q", step, got, want)
		}
	}
	first := liveUpsert{Code: "a", Name: "one"}
	check("Create", db.Create(&first), 1, "a=one;")

	duplicate := liveUpsert{Code: "a", Name: "two"}
	check("DoNothing", db.Clauses(clause.OnConflict{DoNothing: true}).Create(&duplicate), 0, "a=one;")
	if duplicate.ID != 0 {
		t.Errorf("DoNothing left the ID %d", duplicate.ID)
	}

	batch := []liveUpsert{{Code: "a", Name: "three"}, {Code: "b", Name: "bee"}}
	updateName := clause.OnConflict{DoUpdates: clause.AssignmentColumns([]string{"name"})}
	check("DoUpdates", db.Clauses(updateName).Create(&batch), 3, "a=three;b=bee;")
	var id int
	if err := db.Model(&liveUpsert{}).Where("code = ?", "b").Pluck("id", &id).Error; err != nil {
		t.Fatal(err)
	}
	if batch[0].ID != 0 || batch[1].ID != id {
		t.Errorf("DoUpdates left the IDs %d and %d, want 0 and %d", batch[0].ID, batch[1].ID, id)
	}

	rows := []liveUpsert{{ID: id, Code: "b", Name: "all"}, {Code: "c", Name: "sea"}}
	check("UpdateAll", db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&rows), 3, "a=three;b=all;c=sea;")

	first.Name = "saved"
	check("Save", db.Save(&first), 1, "a=saved;b=all;c=sea;")
	check("Save of a new key", db.Save(&liveUpsert{ID: 1000, Code: "d", Name: "new"}), 1, "a=saved;b=all;c=sea;d=new;")

	target := clause.OnConflict{Columns: []clause.Column{{Name: "code"}}, DoNothing: true}
	if err := db.Clauses(target).Create(&liveUpsert{Code: "e"}).Error; err == nil {
		t.Error("a target other than the primary key returned no error")
	}
	check("refused target", &gorm.DB{}, 0, "a=saved;b=all;c=sea;d=new;")
}

type livePet struct {
	ID          int `gorm:"primaryKey;autoIncrement"`
	LiveOwnerID int
	Name        string
}

type liveOwner struct {
	ID   int `gorm:"primaryKey;autoIncrement"`
	Name string
	Pets []livePet
}

// Saving several parents again upserts children whose foreign keys differ.
func TestAssociationSaveIntegration(t *testing.T) {
	db := openLive(t)
	createLiveTable(t, db, &liveOwner{}, "id INT AUTO_INCREMENT PRIMARY KEY, name VARCHAR(16)")
	createLiveTable(t, db, &livePet{}, "id INT AUTO_INCREMENT PRIMARY KEY, live_owner_id INT, name VARCHAR(16)")
	owners := []liveOwner{
		{Name: "first", Pets: []livePet{{Name: "a"}, {Name: "b"}}},
		{Name: "second", Pets: []livePet{{Name: "c"}}},
	}
	if err := db.Create(&owners).Error; err != nil {
		t.Fatalf("Create: %v", err)
	}
	owners[0].Pets[0].Name = "renamed"
	if err := db.Session(&gorm.Session{FullSaveAssociations: true}).Save(&owners).Error; err != nil {
		t.Fatalf("Save: %v", err)
	}
	var pets []livePet
	if err := db.Order("id").Find(&pets).Error; err != nil {
		t.Fatal(err)
	}
	a, b := owners[0].ID, owners[1].ID
	want := fmt.Sprint([]livePet{{1, a, "renamed"}, {2, a, "b"}, {3, b, "c"}})
	if got := fmt.Sprint(pets); got != want || a == b {
		t.Fatalf("pets %s, want %s", got, want)
	}
}

type liveCountry struct {
	ID   int `gorm:"primaryKey;autoIncrement"`
	Code string
}

type liveCity struct {
	ID        int `gorm:"primaryKey;autoIncrement"`
	Name      string
	CountryID int
	Country   *liveCountry
}

// A related record that clashes on a unique key has no known primary key. It is
// an error to link it, so no row gets the foreign key 0.
func TestDuplicateRelatedRowIntegration(t *testing.T) {
	db := openLive(t)
	createLiveTable(t, db, &liveCountry{}, "id INT AUTO_INCREMENT PRIMARY KEY, code VARCHAR(16) UNIQUE")
	createLiveTable(t, db, &liveCity{}, "id INT AUTO_INCREMENT PRIMARY KEY, name VARCHAR(16), country_id INT")
	country := liveCountry{Code: "kr"}
	if err := db.Create(&liveCity{Name: "a", Country: &country}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&liveCity{Name: "b", Country: &liveCountry{Code: "kr"}}).Error; err == nil {
		t.Error("linking a duplicate returned no error")
	}
	if err := db.Create(&liveCity{Name: "c", Country: &country}).Error; err != nil {
		t.Errorf("linking the existing row: %v", err)
	}
	var cities []liveCity
	if err := db.Order("name").Find(&cities).Error; err != nil {
		t.Fatal(err)
	}
	if len(cities) != 2 || cities[0].Name != "a" || cities[1].Name != "c" ||
		country.ID == 0 || cities[0].CountryID != country.ID || cities[1].CountryID != country.ID {
		t.Fatalf("cities %+v, want a and c with the country %d", cities, country.ID)
	}
}
