//go:build integration

package dialector

import (
	"context"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

// ddlLog collects the statements of a session that change the schema.
type ddlLog struct {
	logger.Interface
	sent *[]string
}

func (l ddlLog) LogMode(logger.LogLevel) logger.Interface { return l }
func (l ddlLog) Trace(_ context.Context, _ time.Time, fc func() (string, int64), _ error) {
	sql, _ := fc()
	for _, verb := range []string{"CREATE", "ALTER", "DROP"} {
		if strings.HasPrefix(sql, verb) {
			*l.sent = append(*l.sent, sql)
		}
	}
}

// migrateLogged runs AutoMigrate and returns the DDL that it sent.
func migrateLogged(t *testing.T, db *gorm.DB, models ...interface{}) []string {
	t.Helper()
	var sent []string
	if err := db.Session(&gorm.Session{Logger: ddlLog{logger.Discard, &sent}}).AutoMigrate(models...); err != nil {
		t.Fatalf("AutoMigrate: %v, after %q", err, sent)
	}
	return sent
}

// listedTables returns the tables that GetTables lists.
func listedTables(t *testing.T, m gorm.Migrator) map[string]bool {
	t.Helper()
	names, err := m.GetTables()
	if err != nil {
		t.Fatalf("GetTables: %v", err)
	}
	found := map[string]bool{}
	for _, name := range names {
		found[name] = true
	}
	return found
}

type liveLookupParent struct {
	ID       int
	Children []liveLookupChild
}

type liveLookupChild struct {
	ID                 int
	Code               string `gorm:"size:32;uniqueIndex"`
	Serial             string `gorm:"size:32;unique"`
	Label              string `gorm:"column:ChildLabel;size:64;index"`
	LiveLookupParentID int
	ElderID            *int
	Elder              *liveLookupChild
}

// A second AutoMigrate finds the columns, the indexes and the foreign keys that
// the first one made, and changes nothing.
func TestSecondAutoMigrateIntegration(t *testing.T) {
	db := openLive(t)
	drop := func(model interface{}) {
		if err := db.Migrator().DropTable(model); err != nil {
			t.Errorf("drop %T: %v", model, err)
		}
	}
	t.Cleanup(func() { drop(&liveLookupChild{}); drop(&liveLookupParent{}) })
	if sent := migrateLogged(t, db, &liveLookupParent{}, &liveLookupChild{}); len(sent) == 0 {
		t.Fatal("the first AutoMigrate sent no DDL")
	}
	for run := 2; run <= 3; run++ {
		if sent := migrateLogged(t, db, &liveLookupParent{}, &liveLookupChild{}); len(sent) != 0 {
			t.Errorf("AutoMigrate %d changed the schema: %q", run, sent)
		}
	}
	m := db.Migrator()
	for name, found := range map[string]bool{
		"HasTable":                       m.HasTable(&liveLookupChild{}),
		"HasColumn, name of the column":  m.HasColumn(&liveLookupChild{}, "ChildLabel"),
		"HasColumn, name of the field":   m.HasColumn(&liveLookupChild{}, "Label"),
		"HasIndex":                       m.HasIndex(&liveLookupChild{}, "Code"),
		"HasConstraint, own foreign key": m.HasConstraint(&liveLookupChild{}, "Elder"),
		"HasConstraint, has many":        m.HasConstraint(&liveLookupParent{}, "Children"),
		"HasConstraint, unique":          m.HasConstraint(&liveLookupChild{}, "Serial"),
	} {
		if !found {
			t.Errorf("%s: false, want true", name)
		}
	}
	if m.HasTable("no_such_table") || m.HasColumn(&liveLookupChild{}, "x") || m.HasIndex(&liveLookupChild{}, "x") || m.HasConstraint(&liveLookupChild{}, "x") {
		t.Error("a lookup found an object that does not exist")
	}
}

type liveKeyless struct {
	ID       int
	ParentID *int
	Parent   *liveKeyless
}

// A foreign key that the table does not have yet is added once.
func TestAutoMigrateAddsForeignKeyOnceIntegration(t *testing.T) {
	db := openLive(t)
	createLiveTable(t, db, &liveKeyless{}, "id BIGINT AUTO_INCREMENT PRIMARY KEY, parent_id BIGINT")
	if sent := migrateLogged(t, db, &liveKeyless{}); len(sent) != 1 || !strings.Contains(sent[0], "FOREIGN KEY") {
		t.Errorf("first AutoMigrate sent %q, want one foreign key", sent)
	}
	if sent := migrateLogged(t, db, &liveKeyless{}); len(sent) != 0 {
		t.Errorf("second AutoMigrate sent %q", sent)
	}
}

type liveOwned struct {
	ID       int
	Code     string `gorm:"size:32;index"`
	ParentID *int
	Parent   *liveOwned
}

// liveOwnedTable is the table of liveOwned, with its owner.
var liveOwnedTable string

func (liveOwned) TableName() string { return liveOwnedTable }

// Since 11.2 two users can have tables of the same name. A name without an owner
// means the table of the current user, and owner.table that of another one.
func TestSchemaLookupOwnerIntegration(t *testing.T) {
	db := openLive(t)
	createLiveTable(t, db, &liveRow{}, "id INT, kind VARCHAR(16)")
	own := db.NamingStrategy.TableName("liveRow")
	var owner, version string
	if err := db.Raw("SELECT owner_name FROM db_class WHERE class_name = ?", own).Scan(&owner).Error; err != nil {
		t.Fatal(err)
	}
	m := db.Migrator()
	if named := owner + "." + own; !m.HasTable(own) || !m.HasTable(named) || !m.HasColumn(named, "kind") || m.HasColumn(named, "code") {
		t.Errorf("the own table is not found as %s and %s", own, named)
	}

	if err := db.Raw("SELECT VERSION()").Scan(&version).Error; err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(version, "10.") || strings.HasPrefix(version, "11.0.") {
		t.Logf("CUBRID %s has one table of a name", version)
		return
	}
	exec := func(query string) {
		t.Helper()
		if err := db.Exec(query).Error; err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	prefix := db.NamingStrategy.(schema.NamingStrategy).TablePrefix
	user := strings.ToUpper(prefix + "u")
	exec("CREATE USER " + user)
	t.Cleanup(func() { exec("DROP USER " + user) })
	liveOwnedTable = user + "." + prefix + "owned"
	t.Cleanup(func() { exec("DROP TABLE IF EXISTS " + liveOwnedTable) })

	if sent := migrateLogged(t, db, &liveOwned{}); len(sent) == 0 || !strings.HasPrefix(sent[0], "CREATE TABLE") {
		t.Errorf("first AutoMigrate sent %q, want CREATE TABLE", sent)
	}
	if sent := migrateLogged(t, db, &liveOwned{}); len(sent) != 0 {
		t.Errorf("second AutoMigrate sent %q", sent)
	}
	if !m.HasTable(liveOwnedTable) || m.HasTable(prefix+"owned") || m.HasTable(user+"."+own) {
		t.Errorf("a table was found under the wrong owner, or not under %s", user)
	}
	if found := listedTables(t, m); !found[own] || found[prefix+"owned"] {
		t.Errorf("GetTables: %v, want %s and not the table of %s", found, own, user)
	}
}
