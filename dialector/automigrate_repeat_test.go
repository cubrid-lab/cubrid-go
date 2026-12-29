package dialector

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

type repeatDefaults struct {
	ID      int
	Active  bool      `gorm:"default:true"`
	Count   int32     `gorm:"default:7"`
	Total   uint      `gorm:"not null;default:0"`
	Ratio   float64   `gorm:"default:1.5"`
	Kind    string    `gorm:"size:20;default:'new'"`
	Plain   string    `gorm:"size:20;default:plain"`
	Nothing string    `gorm:"size:20;default:null"`
	Serial  string    `gorm:"size:20;default:(-)"`
	Made    time.Time `gorm:"default:CURRENT_TIMESTAMP"`
	Price   float64   `gorm:"type:numeric(10,2);default:0"`
}

var repeatDefaultColumns = []string{
	"id BIGINT", "active SMALLINT", "count INTEGER", "total BIGINT", "ratio DOUBLE", "kind VARCHAR", "plain VARCHAR",
	"nothing VARCHAR", "serial VARCHAR", "made DATETIME", "price NUMERIC",
}

type repeatCheck struct {
	ID    int
	Age   int `gorm:"check:age > 0"`
	Grade int `gorm:"check:grade_range,grade BETWEEN 1 AND 5"`
}

// The driver cannot tell the default of a column, and CUBRID does not store
// CHECK constraints. Neither may look like a difference to the model, because
// AutoMigrate would then send the same DDL on each run.
func TestSecondAutoMigrateIgnoresDefaultAndCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		model   interface{}
		table   string
		columns []string
		ddl     []string
		warns   []string // the constraints that a warning names
	}{
		"default": {&repeatDefaults{}, "repeat_defaults", repeatDefaultColumns, nil, nil},
		"check":   {&repeatCheck{}, "repeat_checks", []string{"id BIGINT", "age BIGINT", "grade BIGINT"}, nil, []string{"chk_repeat_checks_age", "grade_range"}},
		// What is really missing is still added.
		"default, without a column": {&repeatDefaults{}, "repeat_defaults", append([]string{"id BIGINT"}, repeatDefaultColumns[2:]...),
			[]string{`ALTER TABLE "repeat_defaults" ADD "active" SMALLINT DEFAULT true`}, nil},
	} {
		server := &catalogServer{version: "11.4", objects: map[string]bool{"db_class " + tc.table: true}, columns: tc.columns}
		db, logged := server.open(t)
		if err := db.AutoMigrate(tc.model); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(server.ddl, tc.ddl) || len(logged.lines) != 0 {
			t.Errorf("%s: logged %q, sent\n %s\nwant\n %s", name, logged.lines, strings.Join(server.ddl, "\n "), strings.Join(tc.ddl, "\n "))
		}
		warned := strings.Join(logged.warnings, "\n")
		for _, constraint := range tc.warns {
			if !strings.Contains(warned, `"`+constraint+`" on "`+tc.table+`" is not added`) {
				t.Errorf("%s: warnings %q, want one for %s", name, logged.warnings, constraint)
			}
		}
		if len(logged.warnings) != len(tc.warns) {
			t.Errorf("%s: warnings %q, want %d", name, logged.warnings, len(tc.warns))
		}
	}
}

// GetTables asks CUBRID's catalog for the tables of the current user. db_class
// has the owner on all versions.
func TestGetTables(t *testing.T) {
	for _, version := range []string{"11.4.7.1995-f39ab8c", "10.2.19.8991"} {
		server := &catalogServer{version: version, tables: []string{"items", "owners"}}
		db, _ := server.open(t)
		for name, handle := range map[string]*gorm.DB{"plain": db, "DryRun": db.Session(&gorm.Session{DryRun: true})} {
			server.queries = nil
			tables, err := handle.Migrator().GetTables()
			if err != nil || !reflect.DeepEqual(tables, server.tables) {
				t.Errorf("%s on %s: %q, %v, want %q", name, version, tables, err, server.tables)
			}
			sent := strings.Join(server.queries, "\n")
			for _, want := range []string{"FROM db_class", "class_type = 'CLASS'", "is_system_class = 'NO'", "owner_name = CURRENT_USER"} {
				if !strings.Contains(sent, want) {
					t.Errorf("%s on %s: sent %q, without %s", name, version, sent, want)
				}
			}
		}
		server.fail = errors.New("refused by the server")
		if tables, err := db.Migrator().GetTables(); !errors.Is(err, server.fail) || len(tables) != 0 {
			t.Errorf("failed lookup on %s: %q, %v", version, tables, err)
		}
	}
}
