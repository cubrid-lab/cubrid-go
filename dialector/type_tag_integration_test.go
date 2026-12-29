//go:build integration

package dialector

import (
	"fmt"
	"strings"
	"testing"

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

// AutoMigrate creates the columns that the type tags ask for, their values come
// back unchanged, and a second run accepts the table.
func TestTypeTagIntegration(t *testing.T) {
	db := openLive(t)
	if err := db.AutoMigrate(&liveTagged{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Migrator().DropTable(&liveTagged{}); err != nil {
			t.Error(err)
		}
	})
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
