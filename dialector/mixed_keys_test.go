package dialector

import (
	"reflect"
	"testing"

	"gorm.io/gorm"
)

type mixedKeyRow struct {
	ID    int
	Name  string
	Added string `gorm:"default:SYSDATE()"`
}

// One statement inserts all rows of a slice, so it names the key for all of
// them when one has a key. The others ask for a generated one with NULL.
func TestCreateWithAndWithoutKeys(t *testing.T) {
	const columns = `INSERT INTO "mixed_key_rows" ("name",`
	for name, tc := range map[string]struct {
		rows []mixedKeyRow
		sql  string
		args []interface{}
		ids  []int // the server generates 41 and the numbers after it
	}{
		"mixed": {
			[]mixedKeyRow{{ID: 7, Name: "a"}, {Name: "b"}, {ID: 9, Name: "c"}, {Name: "d"}},
			columns + `"id") VALUES (?,?),(?,NULL),(?,?),(?,NULL)`,
			[]interface{}{"a", 7, "b", "c", 9, "d"}, []int{7, 41, 9, 42},
		},
		"mixed, and a default of the server": {
			[]mixedKeyRow{{Name: "a", Added: "x"}, {ID: 7, Name: "b"}},
			columns + `"added","id") VALUES (?,?,NULL),(?,DEFAULT,?)`,
			[]interface{}{"a", "x", "b", 7}, []int{41, 7},
		},
		"no keys": {
			[]mixedKeyRow{{Name: "a"}, {Name: "b"}},
			`INSERT INTO "mixed_key_rows" ("name") VALUES (?),(?)`, []interface{}{"a", "b"}, []int{41, 42},
		},
		"all keys": {
			[]mixedKeyRow{{ID: 7, Name: "a"}, {ID: 8, Name: "b"}},
			columns + `"id") VALUES (?,?),(?,?)`, []interface{}{"a", 7, "b", 8}, []int{7, 8},
		},
	} {
		pool := &recordingPool{replies: []execReply{{insertID: 41, affected: int64(len(tc.rows))}}}
		if err := openPool(t, pool, gorm.Config{}).Create(&tc.rows).Error; err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(pool.sent) != 1 || pool.sent[0] != tc.sql || !reflect.DeepEqual(pool.args[0], tc.args) {
			t.Errorf("%s: sent\n %q with %v\nwant\n %q with %v", name, pool.sent, pool.args, tc.sql, tc.args)
		}
		var ids []int
		for _, row := range tc.rows {
			ids = append(ids, row.ID)
		}
		if !reflect.DeepEqual(ids, tc.ids) {
			t.Errorf("%s: keys %v, want %v", name, ids, tc.ids)
		}
	}
}
