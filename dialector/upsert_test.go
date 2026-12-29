package dialector

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type upsertTag struct {
	ID   uint
	Name string
}

// CUBRID has no ON CONFLICT; "do nothing" becomes a self-assignment of the key.
func TestOnConflictDoNothing(t *testing.T) {
	stmt := openPool(t, &recordingPool{}, gorm.Config{DryRun: true}).Clauses(clause.OnConflict{DoNothing: true}).
		Create(&[]upsertTag{{Name: "a"}, {Name: "b"}}).Statement
	want := `INSERT INTO "upsert_tags" ("name") VALUES (?),(?) ON DUPLICATE KEY UPDATE "id"="id"`
	if got := stmt.SQL.String(); got != want || stmt.Error != nil {
		t.Fatalf("got %s, error %v", got, stmt.Error)
	}
}

// CUBRID has no VALUES(column) function, so the inserted value is bound again.
func TestOnConflictUpdateAll(t *testing.T) {
	stmt := openPool(t, &recordingPool{}, gorm.Config{DryRun: true}).Clauses(clause.OnConflict{UpdateAll: true}).
		Create(&upsertTag{ID: 1, Name: "x"}).Statement
	want := `INSERT INTO "upsert_tags" ("name","id") VALUES (?,?) ON DUPLICATE KEY UPDATE "name"=?`
	if got := stmt.SQL.String(); got != want || stmt.Error != nil {
		t.Fatalf("got %s, error %v", got, stmt.Error)
	}
	if len(stmt.Vars) != 3 || stmt.Vars[2] != "x" {
		t.Fatalf("bound values %v", stmt.Vars)
	}
}

// An assignment that does not depend on the inserted row is sent as written.
func TestOnConflictAssignments(t *testing.T) {
	stmt := openPool(t, &recordingPool{}, gorm.Config{DryRun: true}).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "id"}},
		DoUpdates: clause.Assignments(map[string]interface{}{"name": gorm.Expr("name || ?", "!")}),
	}).Create(&upsertTag{ID: 1, Name: "x"}).Statement
	want := `INSERT INTO "upsert_tags" ("name","id") VALUES (?,?) ON DUPLICATE KEY UPDATE "name"=name || ?`
	if got := stmt.SQL.String(); got != want || stmt.Error != nil {
		t.Fatalf("got %s, error %v", got, stmt.Error)
	}
}

// Forms that CUBRID cannot express fail before anything is sent, also for a map,
// which is sent as one statement.
func TestOnConflictUnsupportedForms(t *testing.T) {
	name := clause.AssignmentColumns([]string{"name"})
	maps := []map[string]interface{}{{"id": 1, "name": "a"}, {"id": 2, "name": "b"}}
	for form, tc := range map[string]struct {
		conflict clause.OnConflict
		rows     interface{}
	}{
		"maps with different values": {clause.OnConflict{DoUpdates: name}, maps},
		"target other than the key":  {clause.OnConflict{Columns: []clause.Column{{Name: "name"}}, DoNothing: true}, nil},
		"constraint name":            {clause.OnConflict{OnConstraint: "uq", DoNothing: true}, nil},
		"no columns to update":       {clause.OnConflict{}, nil},
		"column that is not inserted": {clause.OnConflict{
			DoUpdates: clause.AssignmentColumns([]string{"other"})}, nil},
		"conditional update": {clause.OnConflict{DoUpdates: name,
			Where: clause.Where{Exprs: []clause.Expression{clause.Eq{Column: "name", Value: "a"}}}}, nil},
		"conditional target": {clause.OnConflict{DoUpdates: name,
			TargetWhere: clause.Where{Exprs: []clause.Expression{clause.Eq{Column: "name", Value: "a"}}}}, nil},
		"excluded inside an expression": {clause.OnConflict{
			DoUpdates: clause.Assignments(map[string]interface{}{"name": gorm.Expr("excluded.name || '!'")})}, nil},
	} {
		pool := &recordingPool{}
		if tc.rows == nil {
			tc.rows = &upsertTag{ID: 1, Name: "a"}
		}
		err := openPool(t, pool, gorm.Config{}).Model(&upsertTag{}).Clauses(tc.conflict).Create(tc.rows).Error
		if err == nil || !strings.HasPrefix(err.Error(), "cubrid: unsupported ON CONFLICT: ") {
			t.Errorf("%s: expected an error of the dialector, got %v", form, err)
		}
		if len(pool.sent) != 0 {
			t.Errorf("%s: sent %q", form, pool.sent)
		}
	}
}

// Structs are sent one row per statement, so rows with different values can be
// upserted, and a duplicate, which the server counts as 2 affected rows, gives
// back the generated ID that no row has.
func TestUpsertSendsOneRowPerStatement(t *testing.T) {
	const insert = `INSERT INTO "upsert_tags" ("name") VALUES (?) ON DUPLICATE KEY UPDATE `
	for name, tc := range map[string]struct {
		conflict clause.OnConflict
		update   string
		args     string
		affected int64
	}{
		"update": {clause.OnConflict{DoUpdates: clause.AssignmentColumns([]string{"name"})},
			`"name"=?`, "[[a a] [b b] [c c]]", 4},
		"do nothing": {clause.OnConflict{DoNothing: true},
			`"id"="id"`, "[[a] [b] [c]]", 2},
	} {
		pool := &recordingPool{replies: []execReply{{11, 1}, {12, 2}, {13, 1}}}
		rows := []upsertTag{{Name: "a"}, {Name: "b"}, {Name: "c"}}
		tx := openPool(t, pool, gorm.Config{}).Clauses(tc.conflict).Create(&rows)
		if tx.Error != nil || tx.RowsAffected != tc.affected {
			t.Errorf("%s: error %v, rows affected %d, want %d", name, tx.Error, tx.RowsAffected, tc.affected)
		}
		if got, want := fmt.Sprint(pool.sent), fmt.Sprint([]string{insert + tc.update, insert + tc.update, insert + tc.update}); got != want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, want)
		}
		if got := fmt.Sprint(pool.args); got != tc.args {
			t.Errorf("%s: bound values %s, want %s", name, got, tc.args)
		}
		if rows[0].ID != 11 || rows[1].ID != 0 || rows[2].ID != 13 {
			t.Errorf("%s: rows %+v, want the IDs 11, 0 and 13", name, rows)
		}
	}
}

// RowsAffected leaves out the row that failed, and the rows after it are not sent.
func TestUpsertRowsAffectedAfterFailure(t *testing.T) {
	for failAt, want := range map[int]int64{1: 0, 2: 1, 3: 2} {
		pool := &recordingPool{replies: []execReply{{11, 1}, {12, 1}, {13, 1}}, failAt: failAt}
		rows := []upsertTag{{Name: "a"}, {Name: "b"}, {Name: "c"}}
		tx := openPool(t, pool, gorm.Config{}).Clauses(clause.OnConflict{DoNothing: true}).Create(&rows)
		if tx.Error == nil || tx.RowsAffected != want || len(pool.sent) != failAt {
			t.Errorf("statement %d fails: error %v, rows affected %d, want %d, %d statements sent",
				failAt, tx.Error, tx.RowsAffected, want, len(pool.sent))
		}
	}
}

type upsertStamped struct {
	ID        uint
	UpdatedAt time.Time
}

// Save on a slice refreshes the time of every row, not only of the first.
func TestSaveSliceUpdatesEveryTimestamp(t *testing.T) {
	old := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	rows := []upsertStamped{{1, old}, {2, old}}
	pool := &recordingPool{}
	if err := openPool(t, pool, gorm.Config{}).Save(&rows).Error; err != nil || len(pool.sent) != 2 {
		t.Fatalf("error %v, sent %q", err, pool.sent)
	}
	for _, row := range rows {
		if row.UpdatedAt.Equal(old) {
			t.Errorf("row %d keeps the old time", row.ID)
		}
	}
}

type upsertPet struct {
	ID            uint
	Name          string
	UpsertOwnerID uint
}

type upsertOwner struct {
	ID   uint
	Pets []upsertPet
}

// GORM adds OnConflict by itself when it saves associations. The children of
// different parents have different foreign keys.
func TestAssociationsOfSeveralParents(t *testing.T) {
	pool := &recordingPool{}
	owners := []upsertOwner{{ID: 1, Pets: []upsertPet{{ID: 5, Name: "a"}}}, {ID: 2, Pets: []upsertPet{{ID: 6, Name: "b"}}}}
	if err := openPool(t, pool, gorm.Config{}).Create(&owners).Error; err != nil {
		t.Fatal(err)
	}
	const pet = `INSERT INTO "upsert_pets" ("name","upsert_owner_id","id") VALUES (?,?,?) ON DUPLICATE KEY UPDATE "upsert_owner_id"=?`
	if len(pool.sent) != 3 || pool.sent[1] != pet || pool.sent[2] != pet {
		t.Fatalf("sent %q", pool.sent)
	}
	if got := fmt.Sprint(pool.args[1:]); got != "[[a 1 5 1] [b 2 6 2]]" {
		t.Fatalf("bound values %s", got)
	}
}

// A plain Create is still one statement.
func TestCreateWithoutOnConflictIsOneStatement(t *testing.T) {
	pool := &recordingPool{replies: []execReply{{7, 2}}}
	rows := []upsertTag{{Name: "a"}, {Name: "b"}}
	tx := openPool(t, pool, gorm.Config{}).Create(&rows)
	if tx.Error != nil || tx.RowsAffected != 2 || len(pool.sent) != 1 || rows[0].ID != 7 || rows[1].ID != 8 {
		t.Fatalf("error %v, rows affected %d, sent %q, rows %+v", tx.Error, tx.RowsAffected, pool.sent, rows)
	}
}
