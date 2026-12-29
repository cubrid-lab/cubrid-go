//go:build integration

package dialector

import (
	"fmt"
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// The server accepts the SQL for an offset without a limit and for FOR UPDATE,
// and returns the expected rows.
func TestQueryClausesIntegration(t *testing.T) {
	db := openLive(t)
	createLiveTable(t, db, &liveRow{}, "id INT AUTO_INCREMENT PRIMARY KEY, kind VARCHAR(16), name VARCHAR(16)")
	for _, name := range []string{"a", "b", "c", "d"} {
		if err := db.Create(&liveRow{Name: name}).Error; err != nil {
			t.Fatal(err)
		}
	}
	rows := func() *gorm.DB { return db.Model(&liveRow{}).Order("id") }
	lock := func(l clause.Locking) *gorm.DB { return rows().Where("name = ?", "b").Clauses(l) }
	for name, tc := range map[string]struct {
		tx   *gorm.DB
		want string
	}{
		"offset":                {rows().Offset(3), "[d]"},
		"offset past the end":   {rows().Offset(9), "[]"},
		"limit and offset":      {rows().Limit(2).Offset(1), "[b c]"},
		"FOR UPDATE":            {lock(clause.Locking{Strength: "UPDATE"}), "[b]"},
		"FOR UPDATE OF a table": {lock(clause.Locking{Strength: "UPDATE", Table: clause.Table{Name: clause.CurrentTable}}), "[b]"},
	} {
		var names []string
		if err := tc.tx.Pluck("name", &names).Error; err != nil || fmt.Sprint(names) != tc.want {
			t.Errorf("%s: rows %v, error %v, want %s", name, names, err, tc.want)
		}
	}

	// The dialector refuses these. The outer query is refused by the server.
	for name, tx := range map[string]*gorm.DB{
		"FOR SHARE":              lock(clause.Locking{Strength: "SHARE"}),
		"FOR UPDATE NOWAIT":      lock(clause.Locking{Strength: "UPDATE", Options: "NOWAIT"}),
		"FOR UPDATE SKIP LOCKED": lock(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}),
	} {
		var names []string
		err := tx.Pluck("name", &names).Error
		if err == nil || !strings.Contains(err.Error(), "cubrid: unsupported locking clause") || len(names) != 0 {
			t.Errorf("%s: rows %v, error %v", name, names, err)
		}
	}
	var names []string
	outer := rows().Where("id IN (?)", db.Model(&liveRow{}).Select("id").Clauses(clause.Locking{Strength: "SHARE"}))
	if err := outer.Pluck("name", &names).Error; err == nil {
		t.Errorf("FOR SHARE in a subquery: rows %v and no error", names)
	}
}
