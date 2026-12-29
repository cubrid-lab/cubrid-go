//go:build integration

package dialector

import (
	"strings"
	"testing"
	"time"
)

type liveDefaults struct {
	ID     int
	Active bool      `gorm:"default:true"`
	Count  int32     `gorm:"default:7"`
	Total  int       `gorm:"not null;default:3"`
	Ratio  float64   `gorm:"default:1.5"`
	Kind   string    `gorm:"size:20;default:'new'"`
	Made   time.Time `gorm:"default:CURRENT_DATETIME"`
	Age    int       `gorm:"check:age > 0"`
}

// A second AutoMigrate of a model with default and check tags sends no DDL. The
// defaults of the first one work. The CHECK constraint does not, which is why
// AutoMigrate need not add it again.
func TestSecondAutoMigrateWithDefaultAndCheckIntegration(t *testing.T) {
	db := openLive(t)
	t.Cleanup(func() {
		if err := db.Migrator().DropTable(&liveDefaults{}); err != nil {
			t.Error(err)
		}
	})
	if sent := migrateLogged(t, db, &liveDefaults{}); len(sent) != 1 || !strings.Contains(sent[0], "CHECK") {
		t.Fatalf("the first AutoMigrate sent %q, want one CREATE TABLE with a CHECK constraint", sent)
	}
	for run := 2; run <= 3; run++ {
		if sent := migrateLogged(t, db, &liveDefaults{}); len(sent) != 0 {
			t.Errorf("AutoMigrate %d changed the schema: %q", run, sent)
		}
	}
	if db.Migrator().HasConstraint(&liveDefaults{}, "Age") {
		t.Error("the server stores the CHECK constraint, so AutoMigrate should add it")
	}
	row := liveDefaults{Age: -1}
	if err := db.Create(&row).Error; err != nil {
		t.Fatalf("insert a row that the CHECK constraint forbids: %v", err)
	}
	var got liveDefaults
	if err := db.First(&got, row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if !got.Active || got.Count != 7 || got.Total != 3 || got.Ratio != 1.5 || got.Kind != "new" || got.Made.IsZero() || got.Age != -1 {
		t.Errorf("defaults: read %+v", got)
	}
}

// GetTables has the tables of the current user, and neither views nor system
// tables.
func TestGetTablesIntegration(t *testing.T) {
	db := openLive(t)
	createLiveTable(t, db, &liveRow{}, "id INT")
	own := db.NamingStrategy.TableName("liveRow")
	view := own + "_v"
	if err := db.Exec("CREATE VIEW " + view + " AS SELECT id FROM " + own).Error; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Exec("DROP VIEW " + view).Error; err != nil {
			t.Error(err)
		}
	})
	if found := listedTables(t, db.Migrator()); !found[own] || found[view] || found["db_class"] || found["_db_class"] {
		t.Errorf("GetTables: %v, want %s, no view and no system table", found, own)
	}
}
