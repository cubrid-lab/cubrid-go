//go:build integration

package dialector

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	cubrid "github.com/cubrid-lab/cubrid-go"
	"gorm.io/gorm"
)

type liveTagged struct {
	ID     int64   `gorm:"type:INTEGER;primaryKey;autoIncrement"`
	Body   string  `gorm:"type:varchar(100000)"`
	Price  float64 `gorm:"type:numeric(10,2);default:0"`
	Weight float64 `gorm:"type:DOUBLE;default:1.5"`
	Photo  []byte  `gorm:"type:BIT VARYING"`
}

// liveColumns describes the columns that the server reports for model.
func liveColumns(t *testing.T, db *gorm.DB, model interface{}) string {
	t.Helper()
	columns, err := db.Migrator().ColumnTypes(model)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, column := range columns {
		text := column.Name() + " " + column.DatabaseTypeName()
		if length, ok := column.Length(); ok && column.DatabaseTypeName() == "VARCHAR" {
			text += fmt.Sprintf("(%d)", length)
		}
		if precision, scale, ok := column.DecimalSize(); ok {
			text += fmt.Sprintf("(%d,%d)", precision, scale)
		}
		got = append(got, text)
	}
	return strings.Join(got, ", ")
}

// dropLiveTables drops the tables of models after the test, in this order, with
// plain DDL. A model is an instance or the name of a table.
func dropLiveTables(t *testing.T, db *gorm.DB, models ...interface{}) {
	t.Helper()
	var tables []string
	for _, model := range models {
		if name, ok := model.(string); ok {
			tables = append(tables, name)
			continue
		}
		stmt := &gorm.Statement{DB: db}
		if err := stmt.Parse(model); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, stmt.Table)
	}
	t.Cleanup(func() {
		for _, table := range tables {
			if err := db.Exec("DROP TABLE IF EXISTS " + table).Error; err != nil {
				t.Errorf("DROP TABLE %s: %v", table, err)
			}
		}
	})
}

// AutoMigrate creates the columns that the type tags ask for, their values come
// back unchanged, and a second run accepts the table.
func TestTypeTagIntegration(t *testing.T) {
	db := openLive(t)
	dropLiveTables(t, db, &liveTagged{})
	if err := db.AutoMigrate(&liveTagged{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	want := "id INTEGER, body VARCHAR(100000), price NUMERIC(10,2), weight DOUBLE, photo BIT VARYING"
	if got := liveColumns(t, db, &liveTagged{}); got != want {
		t.Errorf("columns\n got %s\nwant %s", got, want)
	}
	row := liveTagged{Body: strings.Repeat("x", 5000), Price: 12.34, Photo: []byte{1, 2, 3}}
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&liveTagged{}); err != nil {
		t.Fatalf("second AutoMigrate: %v", err)
	}
	var got liveTagged
	if err := db.First(&got, row.ID).Error; err != nil {
		t.Fatal(err)
	}
	if got.ID == 0 || got.Body != row.Body || got.Price != 12.34 || got.Weight != 1.5 || string(got.Photo) != "\x01\x02\x03" {
		t.Errorf("read id %d, %d characters, price %v, weight %v, photo %v",
			got.ID, len(got.Body), got.Price, got.Weight, got.Photo)
	}
}

type liveDocument struct {
	ID   int
	Data string `gorm:"type:JSON"`
}

// A string field with a JSON column returns the document, and the column refuses
// text that is not JSON.
func TestJSONTagIntegration(t *testing.T) {
	db := openLive(t)
	dropLiveTables(t, db, &liveDocument{})
	for i := 1; i <= 2; i++ {
		if err := db.AutoMigrate(&liveDocument{}); err != nil {
			t.Fatalf("AutoMigrate, run %d: %v", i, err)
		}
	}
	row := liveDocument{Data: `{"a":1}`}
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	var got liveDocument
	if err := db.First(&got, row.ID).Error; err != nil || got != row {
		t.Errorf("read %+v, error %v, want %+v", got, err, row)
	}
	if err := db.Create(&liveDocument{Data: "no JSON"}).Error; err == nil {
		t.Error("the column accepted text that is not JSON")
	}
}

type liveMistyped struct {
	ID   int    `gorm:"primaryKey;autoIncrement"`
	Body string `gorm:"type:varchar(1000)"`
}

// Earlier releases ignored the tag and created the column as VARCHAR(256).
// AutoMigrate leaves the column and its rows as they are, and the documented
// ALTER TABLE changes it.
func TestAutoMigrateKeepsMistypedColumnIntegration(t *testing.T) {
	db := openLive(t)
	createLiveTable(t, db, &liveMistyped{}, "id BIGINT AUTO_INCREMENT PRIMARY KEY, body VARCHAR(256)")
	if err := db.Create(&liveMistyped{Body: "kept"}).Error; err != nil {
		t.Fatal(err)
	}
	check := func(step, columns string) {
		t.Helper()
		if err := db.AutoMigrate(&liveMistyped{}); err != nil {
			t.Fatalf("%s: AutoMigrate: %v", step, err)
		}
		if got := liveColumns(t, db, &liveMistyped{}); got != columns {
			t.Errorf("%s: columns %s, want %s", step, got, columns)
		}
		var bodies []string
		if err := db.Model(&liveMistyped{}).Pluck("body", &bodies).Error; err != nil || fmt.Sprint(bodies) != "[kept]" {
			t.Errorf("%s: rows %v, error %v, want [kept]", step, bodies, err)
		}
	}
	check("existing table", "id BIGINT, body VARCHAR(256)")

	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(&liveMistyped{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Exec("ALTER TABLE " + stmt.Table + " MODIFY COLUMN body VARCHAR(1000)").Error; err != nil {
		t.Fatal(err)
	}
	check("changed by hand", "id BIGINT, body VARCHAR(1000)")
}

type liveKeyOwner struct {
	ID     string `gorm:"type:char(36);primaryKey"`
	Items  []liveKeyItem
	Labels []liveKeyLabel `gorm:"many2many:live_key_owner_labels"`
}

type liveKeyItem struct {
	ID             int
	LiveKeyOwnerID string
	Parent         *liveKeyItem
	ParentID       *int
}

type liveKeyLabel struct {
	ID   int64 `gorm:"type:INTEGER;primaryKey;autoIncrement"`
	Name string
}

// CUBRID accepts the foreign keys to keys with a type tag, and enforces them.
func TestForeignKeyToTaggedKeyIntegration(t *testing.T) {
	db := openLive(t)
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(&liveKeyOwner{}); err != nil {
		t.Fatal(err)
	}
	labels := stmt.Schema.Relationships.Relations["Labels"].JoinTable.Table
	dropLiveTables(t, db, labels, &liveKeyItem{}, &liveKeyLabel{}, &liveKeyOwner{})
	if err := db.AutoMigrate(&liveKeyOwner{}, &liveKeyItem{}, &liveKeyLabel{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	if got, want := liveColumns(t, db, &liveKeyItem{}), "id BIGINT, live_key_owner_id CHAR, parent_id BIGINT"; got != want {
		t.Errorf("columns %s, want %s", got, want)
	}

	id := "00000000-0000-4000-8000-000000000001"
	owner := liveKeyOwner{ID: id, Items: []liveKeyItem{{}}, Labels: []liveKeyLabel{{Name: "a"}}}
	if err := db.Create(&owner).Error; err != nil {
		t.Fatal(err)
	}
	var read liveKeyOwner
	if err := db.Preload("Items").Preload("Labels").First(&read, "id = ?", id).Error; err != nil {
		t.Fatal(err)
	}
	if len(read.Items) != 1 || read.Items[0].LiveKeyOwnerID != id || len(read.Labels) != 1 || read.Labels[0] != owner.Labels[0] {
		t.Errorf("read %+v, want %+v", read, owner)
	}
	var violation *cubrid.IntegrityError
	err := db.Create(&liveKeyItem{LiveKeyOwnerID: "00000000-0000-4000-8000-000000000002"}).Error
	if !errors.As(err, &violation) {
		t.Errorf("an item of a missing owner: %v, want an IntegrityError", err)
	}
}

type liveOldOwner struct {
	ID string `gorm:"type:char(36);primaryKey"`
}

type liveOldItem struct {
	ID             int
	LiveOldOwnerID string
	LiveOldOwner   liveOldOwner
}

type liveKeptOwner struct {
	ID string `gorm:"type:varchar(256);primaryKey"`
}

type liveKeptItem struct {
	ID              int
	LiveKeptOwnerID string
	LiveKeptOwner   liveKeptOwner
}

// Earlier releases created a tagged key as VARCHAR(256). A new table cannot
// refer to it with the tagged type. As the guide says, the old type in the tag
// of the key is the way out.
func TestNewForeignKeyToOldKeyIntegration(t *testing.T) {
	db := openLive(t)
	createLiveTable(t, db, &liveOldOwner{}, "id VARCHAR(256) PRIMARY KEY")
	createLiveTable(t, db, &liveKeptOwner{}, "id VARCHAR(256) PRIMARY KEY")
	dropLiveTables(t, db, &liveOldItem{}, &liveKeptItem{})
	if err := db.AutoMigrate(&liveOldItem{}); err == nil {
		t.Error("a CHAR(36) foreign key to a VARCHAR(256) key returned no error")
	}
	if err := db.AutoMigrate(&liveKeptItem{}); err != nil {
		t.Errorf("with the old type in the tag: %v", err)
	}
}

type liveWordyOwner struct {
	ID string `gorm:"type:varchar(20) NOT NULL DEFAULT 'none' COMMENT 'the key';primaryKey"`
}

type liveWordyPet struct {
	ID               int
	LiveWordyOwnerID *string
	LiveWordyOwner   *liveWordyOwner
}

// NOT NULL and the like in the type tag of a key do not reach the foreign key:
// an owner can have two pets, and a pet can have no owner.
func TestForeignKeyToKeyWithRulesInTheTagIntegration(t *testing.T) {
	db := openLive(t)
	dropLiveTables(t, db, &liveWordyPet{}, &liveWordyOwner{})
	if err := db.AutoMigrate(&liveWordyOwner{}, &liveWordyPet{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	owner := &liveWordyOwner{ID: "a"}
	if err := db.Create(owner).Error; err != nil {
		t.Fatal(err)
	}
	for _, id := range []*string{&owner.ID, &owner.ID, nil} {
		if err := db.Create(&liveWordyPet{LiveWordyOwnerID: id}).Error; err != nil {
			t.Errorf("a pet of %v: %v", id, err)
		}
	}
	var owned int64
	if err := db.Model(&liveWordyPet{}).Where("live_wordy_owner_id = ?", "a").Count(&owned).Error; err != nil || owned != 2 {
		t.Errorf("owned pets %d, error %v, want 2", owned, err)
	}
}

type liveRolledBack struct {
	ID   int
	Name string
}

// CUBRID does not commit DDL by itself: a rollback removes the new table, and
// also a row that was written before it.
func TestAutoMigrateRollbackIntegration(t *testing.T) {
	db := openLive(t)
	createLiveTable(t, db, &liveMistyped{}, "id BIGINT AUTO_INCREMENT PRIMARY KEY, body VARCHAR(1000)")
	dropLiveTables(t, db, &liveRolledBack{})
	undo := errors.New("undo")
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&liveMistyped{Body: "before"}).Error; err != nil {
			return err
		}
		if err := tx.AutoMigrate(&liveRolledBack{}); err != nil {
			return err
		}
		if err := tx.Create(&liveRolledBack{Name: "after"}).Error; err != nil {
			return err
		}
		return undo
	})
	if err != undo {
		t.Fatal(err)
	}
	if db.Migrator().HasTable(&liveRolledBack{}) {
		t.Error("the new table is still there after the rollback")
	}
	var rows int64
	if err := db.Model(&liveMistyped{}).Count(&rows).Error; err != nil || rows != 0 {
		t.Errorf("rows %d, error %v, want 0", rows, err)
	}
}

func TestForeignKeyToUntaggedUint32GeneratedKeyIntegration(t *testing.T) {
	db := openLive(t)
	dropLiveTables(t, db, &uint32GeneratedChild{}, &uint32GeneratedParent{})
	if err := db.AutoMigrate(&uint32GeneratedParent{}, &uint32GeneratedChild{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	if got, want := liveColumns(t, db, &uint32GeneratedParent{}), "id INTEGER"; got != want {
		t.Errorf("parent columns %s, want %s", got, want)
	}
	if got, want := liveColumns(t, db, &uint32GeneratedChild{}), "id BIGINT, parent_id INTEGER, unrelated BIGINT"; got != want {
		t.Errorf("child columns %s, want %s", got, want)
	}
	parent := &uint32GeneratedParent{}
	if err := db.Create(parent).Error; err != nil {
		t.Fatal(err)
	}
	if parent.ID == 0 {
		t.Fatal("parent ID was not generated")
	}
	child := &uint32GeneratedChild{ParentID: parent.ID, Unrelated: 1 << 31}
	if err := db.Create(child).Error; err != nil {
		t.Fatal(err)
	}
	var read uint32GeneratedChild
	if err := db.First(&read, child.ID).Error; err != nil {
		t.Fatal(err)
	}
	if read.ParentID != parent.ID || read.Unrelated != child.Unrelated {
		t.Errorf("read child %+v, want %+v", read, child)
	}
	if err := db.AutoMigrate(&uint32GeneratedParent{}, &uint32GeneratedChild{}); err != nil {
		t.Fatalf("repeat AutoMigrate: %v", err)
	}
	var after uint32GeneratedChild
	if err := db.First(&after, child.ID).Error; err != nil {
		t.Fatal(err)
	}
	if after.ParentID != read.ParentID || after.Unrelated != read.Unrelated {
		t.Errorf("repeat AutoMigrate changed child: before %+v, after %+v", read, after)
	}
	var violation *cubrid.IntegrityError
	if err := db.Create(&uint32GeneratedChild{ParentID: parent.ID + 1}).Error; !errors.As(err, &violation) {
		t.Errorf("child of a missing parent: %v, want an IntegrityError", err)
	}
}
