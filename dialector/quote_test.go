package dialector

import (
	"testing"

	"gorm.io/gorm"
)

type quotedItem struct {
	ID   int
	Code string
}

func (quotedItem) TableName() string { return "app.Items" }

// A dot stands between an owner and a table, or between a table and a column.
func TestNamesWithADot(t *testing.T) {
	db := openPool(t, &recordingPool{}, gorm.Config{DryRun: true})
	for name, tc := range map[string]struct {
		tx   *gorm.DB
		want string
	}{
		"owner":  {db.Table("app.items").Find(&[]map[string]interface{}{}), `SELECT * FROM "app"."items"`},
		"model":  {db.Create(&quotedItem{Code: "a"}), `INSERT INTO "app"."Items" ("code") VALUES (?)`},
		"column": {db.Table("items").Where(map[string]interface{}{"items.code": 1}).Find(&[]map[string]interface{}{}), `SELECT * FROM "items" WHERE "items"."code" = ?`},
		"quote":  {db.Table(`it"ems`).Find(&[]map[string]interface{}{}), `SELECT * FROM "it""ems"`},
	} {
		if got := tc.tx.Statement.SQL.String(); got != tc.want {
			t.Errorf("%s: %s, want %s", name, got, tc.want)
		}
	}
}
