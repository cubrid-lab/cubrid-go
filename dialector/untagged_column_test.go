package dialector

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

type untaggedRow struct {
	ID    int
	Name  string `gorm:"size:200"`
	Plain string
	Bio   string `gorm:"size:1073741823"`
	Code  string `gorm:"size:10;not null"`
	Count int64
	Ratio float32
	Made  time.Time
	Photo []byte
	Extra jsonColumn
}

// jsonColumn names its column type in the way that GORM's datatypes package does.
type jsonColumn string

func (jsonColumn) GormDataType() string                          { return "json" }
func (jsonColumn) GormDBDataType(*gorm.DB, *schema.Field) string { return "JSON" }

// CUBRID has no ALTER COLUMN ... TYPE, so AutoMigrate must not send it for a
// field without a type tag either. It would fail and leave out the models after
// it. AutoMigrate says which column is not what the model says.
func TestAutoMigrateKeepsUntaggedColumns(t *testing.T) {
	same := []existingColumn{
		{name: "id", typeName: "BIGINT", notNull: true},
		{name: "name", typeName: "VARCHAR", length: 200},
		{name: "plain", typeName: "VARCHAR", length: 256},
		{name: "bio", typeName: "VARCHAR", length: 1073741823}, // how the driver reports a STRING
		{name: "code", typeName: "VARCHAR", length: 10, notNull: true},
		{name: "count", typeName: "BIGINT"},
		{name: "ratio", typeName: "FLOAT"},
		{name: "made", typeName: "DATETIME"},
		{name: "photo", typeName: "BLOB"},
		{name: "extra", typeName: "UNKNOWN"}, // how the driver reports a JSON
	}
	with := func(changed ...existingColumn) []existingColumn {
		columns := append([]existingColumn(nil), same...)
		for _, change := range changed {
			for i := range columns {
				if columns[i].name == change.name {
					columns[i] = change
				}
			}
		}
		return columns
	}
	for name, tc := range map[string]struct {
		columns []existingColumn
		ddl     []string
		want    []string
	}{
		"the same": {same, nil, nil},
		"another length": {with(
			existingColumn{name: "name", typeName: "VARCHAR", length: 100},
			existingColumn{name: "plain", typeName: "VARCHAR", length: 100},
			existingColumn{name: "bio", typeName: "VARCHAR", length: 4000},
		), nil, []string{
			`"untagged_rows"."name" is VARCHAR(100), but the model says VARCHAR(200);`,
			`"untagged_rows"."plain" is VARCHAR(100), but the model says VARCHAR(256);`,
			`"untagged_rows"."bio" is VARCHAR(4000), but the model says STRING;`,
		}},
		"another type": {with(
			existingColumn{name: "id", typeName: "INTEGER", notNull: true},
			existingColumn{name: "count", typeName: "INTEGER"},
			existingColumn{name: "ratio", typeName: "DOUBLE"},
			existingColumn{name: "made", typeName: "TIMESTAMP"},
			existingColumn{name: "photo", typeName: "BIT VARYING", length: 800},
		), nil, []string{
			`"untagged_rows"."id" is INTEGER, but the model says BIGINT AUTO_INCREMENT;`,
			`"untagged_rows"."count" is INTEGER, but the model says BIGINT;`,
			`"untagged_rows"."ratio" is DOUBLE, but the model says FLOAT;`,
			`"untagged_rows"."made" is TIMESTAMP, but the model says DATETIME;`,
			`"untagged_rows"."photo" is BIT VARYING(800), but the model says BLOB;`,
		}},
		"NOT NULL": {with(
			existingColumn{name: "plain", typeName: "VARCHAR", length: 256, notNull: true},
			existingColumn{name: "code", typeName: "VARCHAR", length: 10},
		), nil, []string{
			`"untagged_rows"."plain" is VARCHAR(256) NOT NULL, but the model says VARCHAR(256);`,
			`"untagged_rows"."code" is VARCHAR(10) without NOT NULL, but the model says VARCHAR(10) NOT NULL;`,
		}},
		// The columns after one that differs are still added.
		"a missing column": {with(existingColumn{name: "name", typeName: "VARCHAR", length: 100})[:9],
			[]string{`ALTER TABLE "untagged_rows" ADD "extra" JSON`},
			[]string{`"untagged_rows"."name" is VARCHAR(100), but the model says VARCHAR(200);`}},
	} {
		db, table, logged := openExisting(t, tc.columns...)
		if err := db.AutoMigrate(&untaggedRow{}); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(table.ddl, tc.ddl) {
			t.Errorf("%s: sent %q, want %q", name, table.ddl, tc.ddl)
		}
		if len(logged.lines) != len(tc.want) {
			t.Errorf("%s: warnings %q, want %d", name, logged.lines, len(tc.want))
			continue
		}
		for i, want := range tc.want {
			if !strings.Contains(logged.lines[i], want) {
				t.Errorf("%s: warning %q, want %q", name, logged.lines[i], want)
			}
		}
	}
}

type wordsInTag struct {
	ID     int
	Code   string  `gorm:"type:varchar(10) NOT NULL"`
	Alone  int64   `gorm:"type:BIGINT PRIMARY KEY"`
	Kind   string  `gorm:"type:enum('not null','b')"`
	Text   string  `gorm:"type:varchar(20) default 'not null'"`
	Weight float64 `gorm:"type:FLOAT(20)"`
	Data   string
	Old    string `gorm:"size:10;-:migration"`
}

// A type tag can make a column NOT NULL itself, but not with a word in quotes.
// FLOAT(20) is a DOUBLE, a type that the driver does not know is not compared,
// and a field can be kept out of the migration.
func TestAutoMigrateReadsTheTypeTag(t *testing.T) {
	columns := []existingColumn{
		{name: "id", typeName: "BIGINT", notNull: true},
		{name: "code", typeName: "VARCHAR", length: 10, notNull: true},
		{name: "alone", typeName: "BIGINT", notNull: true},
		{name: "kind", typeName: "ENUM"},
		{name: "text", typeName: "VARCHAR", length: 20},
		{name: "weight", typeName: "DOUBLE"},
		{name: "data", typeName: "UNKNOWN"},
		{name: "old", typeName: "VARCHAR", length: 99},
	}
	db, table, logged := openExisting(t, columns...)
	if err := db.AutoMigrate(&wordsInTag{}); err != nil || len(table.ddl) != 0 || len(logged.lines) != 0 {
		t.Errorf("error %v, sent %q, warnings %q", err, table.ddl, logged.lines)
	}

	columns[1].notNull = false
	db, _, logged = openExisting(t, columns...)
	want := `"words_in_tags"."code" is VARCHAR(10) without NOT NULL, but the model says varchar(10) NOT NULL;`
	if err := db.AutoMigrate(&wordsInTag{}); err != nil || len(logged.lines) != 1 || !strings.Contains(logged.lines[0], want) {
		t.Errorf("error %v, warnings %q, want %q", err, logged.lines, want)
	}
}
