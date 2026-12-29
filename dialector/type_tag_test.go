package dialector

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/schema"
)

// taggedRow has one column for each way a type tag can be written.
type taggedRow struct {
	ID       int64   `gorm:"type:NUMERIC(18,0);primaryKey;autoIncrement"`
	Body     string  `gorm:"type:varchar(100000)"`
	Price    string  `gorm:"type:numeric(10,2);not null;default:0"`
	Weight   float64 `gorm:"type:DOUBLE;default:1.5"`
	Photo    []byte  `gorm:"type:BIT VARYING"`
	Labels   string  `gorm:"type:SET(VARCHAR(50))"`
	Quantity float64 `gorm:"type:NUMERIC;size:12;precision:10;scale:2"`
}

func createTableSQL(t *testing.T, model interface{}) string {
	t.Helper()
	pool := &recordingPool{}
	db := openPool(t, pool, gorm.Config{})
	if err := db.Migrator().CreateTable(model); err != nil {
		t.Fatal(err)
	}
	return strings.Join(pool.sent, "\n")
}

// The type in the tag is sent as it is written. Size, precision and scale tags
// belong to the types that GORM chooses, as in GORM's own dialects.
func TestCreateTableSendsTaggedTypes(t *testing.T) {
	want := `CREATE TABLE "tagged_rows" (` +
		`"id" NUMERIC(18,0) AUTO_INCREMENT,` +
		`"body" varchar(100000),` +
		`"price" numeric(10,2) NOT NULL DEFAULT '0',` +
		`"weight" DOUBLE DEFAULT 1.5,` +
		`"photo" BIT VARYING,` +
		`"labels" SET(VARCHAR(50)),` +
		`"quantity" NUMERIC,` +
		`PRIMARY KEY ("id"))`
	if got := createTableSQL(t, &taggedRow{}); got != want {
		t.Errorf("\n got %s\nwant %s", got, want)
	}
}

// jsonText names a type through GORM's GormDataType, without a tag.
type jsonText string

func (jsonText) GormDataType() string { return "json" }

func TestDataTypeOfTaggedField(t *testing.T) {
	type model struct {
		Plain      int64    `gorm:"autoIncrement"`
		Widened    int      `gorm:"type:INTEGER;autoIncrement"`
		Spelled    int64    `gorm:"type:bigint auto_increment;autoIncrement"`
		Word       int64    `gorm:"type:INT"`
		WordAuto   int64    `gorm:"type:int;autoIncrement"`
		WordString string   `gorm:"type:STRING"`
		WordTime   string   `gorm:"type:TIME"`
		Named      jsonText `gorm:"default:null"`
		NamedTag   jsonText `gorm:"type:VARCHAR(4000)"`
	}
	parsed := parseModel(t, &model{})
	for name, want := range map[string]string{
		"Plain":      "BIGINT AUTO_INCREMENT",
		"Widened":    "INTEGER AUTO_INCREMENT",
		"Spelled":    "bigint auto_increment",
		"Word":       "BIGINT", // GORM reads int, string, time ... as its own type names
		"WordAuto":   "BIGINT AUTO_INCREMENT",
		"WordString": "VARCHAR(256)",
		"WordTime":   "DATETIME",
		"Named":      "VARCHAR(256)",
		"NamedTag":   "VARCHAR(4000)",
	} {
		if got := (&Dialector{}).DataTypeOf(parsed.FieldsByName[name]); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}

func parseModel(t *testing.T, model interface{}) *schema.Schema {
	t.Helper()
	stmt := &gorm.Statement{DB: openPool(t, &recordingPool{}, gorm.Config{})}
	if err := stmt.Parse(model); err != nil {
		t.Fatal(err)
	}
	return stmt.Schema
}

// existingTable stands in for a server on which the table of a model exists
// with the given columns. It answers each count with 1 and records the DDL.
type existingTable struct {
	columns []existingColumn
	ddl     []string
}

type existingColumn struct {
	name, typeName string
	length, scale  int64 // length is the precision of a NUMERIC
	notNull        bool
}

func (e *existingTable) Connect(context.Context) (driver.Conn, error) { return existingConn{e}, nil }
func (e *existingTable) Driver() driver.Driver                        { return nil }

type existingConn struct{ table *existingTable }

func (existingConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not used") }
func (existingConn) Close() error                        { return nil }
func (existingConn) Begin() (driver.Tx, error)           { return nil, errors.New("not used") }
func (c existingConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.table.ddl = append(c.table.ddl, query)
	return driver.RowsAffected(0), nil
}
func (c existingConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if strings.HasPrefix(query, "SELECT COUNT(*)") {
		return &existingRows{columns: []existingColumn{{name: "count", typeName: "BIGINT"}}, count: true}, nil
	}
	return &existingRows{columns: c.table.columns}, nil
}

type existingRows struct {
	columns []existingColumn
	count   bool
}

func (r *existingRows) Columns() (names []string) {
	for _, column := range r.columns {
		names = append(names, column.name)
	}
	return names
}
func (r *existingRows) Close() error { return nil }
func (r *existingRows) Next(dest []driver.Value) error {
	if !r.count {
		return io.EOF
	}
	r.count, dest[0] = false, int64(1)
	return nil
}
func (r *existingRows) ColumnTypeDatabaseTypeName(i int) string { return r.columns[i].typeName }
func (r *existingRows) ColumnTypeLength(i int) (int64, bool) {
	return r.columns[i].length, r.columns[i].length > 0 && r.columns[i].typeName != "NUMERIC"
}
func (r *existingRows) ColumnTypePrecisionScale(i int) (precision, scale int64, ok bool) {
	return r.columns[i].length, r.columns[i].scale, r.columns[i].typeName == "NUMERIC"
}
func (r *existingRows) ColumnTypeNullable(i int) (nullable, ok bool) {
	return !r.columns[i].notNull, true
}

// warnings records what GORM would log as a warning.
type warnings struct {
	logger.Interface
	lines []string
}

func (w *warnings) LogMode(logger.LogLevel) logger.Interface { return w }
func (w *warnings) Warn(_ context.Context, format string, args ...interface{}) {
	w.lines = append(w.lines, fmt.Sprintf(format, args...))
}

func openExisting(t *testing.T, columns ...existingColumn) (*gorm.DB, *existingTable, *warnings) {
	t.Helper()
	table, logged := &existingTable{columns: columns}, &warnings{Interface: logger.Discard}
	sqlDB := sql.OpenDB(table)
	t.Cleanup(func() { _ = sqlDB.Close() })
	db, err := gorm.Open(OpenDB(sqlDB), &gorm.Config{Logger: logged})
	if err != nil {
		t.Fatal(err)
	}
	return db, table, logged
}

type migratedRow struct {
	ID    int
	Body  string  `gorm:"type:varchar(100000)"`
	Price float64 `gorm:"type:numeric(10,2);default:0"`
	Code  string  `gorm:"type:varchar(256)"`
	Day   string  `gorm:"type:DATE"`
	Name  string
}

// Releases that ignored the tag created these columns as VARCHAR(256).
// AutoMigrate must neither fail on such a table nor change the stored data, and
// it must say which column is wrong.
func TestAutoMigrateKeepsColumnsCreatedWithoutTheirTag(t *testing.T) {
	db, table, logged := openExisting(t,
		existingColumn{name: "id", typeName: "BIGINT"},
		existingColumn{name: "body", typeName: "VARCHAR", length: 256},
		existingColumn{name: "price", typeName: "VARCHAR", length: 256},
		existingColumn{name: "code", typeName: "VARCHAR", length: 256},
		existingColumn{name: "day", typeName: "DATE"},
		existingColumn{name: "name", typeName: "VARCHAR", length: 256},
	)
	if err := db.AutoMigrate(&migratedRow{}); err != nil {
		t.Fatal(err)
	}
	if len(table.ddl) != 0 {
		t.Errorf("AutoMigrate changed the table: %q", table.ddl)
	}
	if len(logged.lines) != 2 ||
		!strings.Contains(logged.lines[0], `"migrated_rows"."body" is VARCHAR(256), but the model says varchar(100000)`) ||
		!strings.Contains(logged.lines[1], `"migrated_rows"."price" is VARCHAR(256), but the model says numeric(10,2)`) {
		t.Errorf("warnings: %q", logged.lines)
	}
}

// A column that the table does not have yet gets the tagged type.
func TestAutoMigrateAddsTaggedColumn(t *testing.T) {
	db, table, _ := openExisting(t, existingColumn{name: "id", typeName: "BIGINT"},
		existingColumn{name: "body", typeName: "VARCHAR", length: 100000}, existingColumn{name: "code", typeName: "VARCHAR", length: 256},
		existingColumn{name: "day", typeName: "DATE"}, existingColumn{name: "name", typeName: "VARCHAR", length: 256})
	if err := db.AutoMigrate(&migratedRow{}); err != nil {
		t.Fatal(err)
	}
	want := `ALTER TABLE "migrated_rows" ADD "price" numeric(10,2) DEFAULT 0`
	if len(table.ddl) != 1 || table.ddl[0] != want {
		t.Errorf("sent %q, want %q", table.ddl, want)
	}
}

type changedRow struct {
	ID      int64   `gorm:"type:INTEGER;primaryKey;autoIncrement"`
	Body    string  `gorm:"type:varchar(1000)"`
	Price   float64 `gorm:"type:NUMERIC( 12 , 4 )"`
	Weight  float64 `gorm:"type:double precision"`
	Code    string  `gorm:"type:char(8);not null"`
	Labels  string  `gorm:"type:SET(VARCHAR(50))"`
	SavedAt string  `gorm:"type:timestamp with time zone"`
}

// AutoMigrate does not apply a later change of a tag, so it must say that the
// column is not what the model says. A program could else write to a column that
// is narrower than it believes.
func TestAutoMigrateWarnsAboutChangedTags(t *testing.T) {
	for name, tc := range map[string]struct {
		columns []existingColumn
		want    []string
	}{
		"different": {[]existingColumn{
			{name: "id", typeName: "BIGINT"},
			{name: "body", typeName: "VARCHAR", length: 100},
			{name: "price", typeName: "NUMERIC", length: 10, scale: 2},
			{name: "weight", typeName: "FLOAT"},
			{name: "code", typeName: "CHAR", length: 8},
			{name: "labels", typeName: "VARCHAR", length: 256},
			{name: "saved_at", typeName: "VARCHAR", length: 256},
		}, []string{
			`"changed_rows"."id" is BIGINT, but the model says INTEGER AUTO_INCREMENT;`,
			`"changed_rows"."body" is VARCHAR(100), but the model says varchar(1000);`,
			`"changed_rows"."price" is NUMERIC(10,2), but the model says NUMERIC( 12 , 4 );`,
			`"changed_rows"."weight" is FLOAT, but the model says double precision;`,
			`"changed_rows"."code" is CHAR(8) without NOT NULL, but the model says char(8) NOT NULL;`,
			`"changed_rows"."labels" is VARCHAR(256), but the model says SET(VARCHAR(50));`,
			`"changed_rows"."saved_at" is VARCHAR(256), but the model says timestamp with time zone;`,
		}},
		"the same": {[]existingColumn{
			{name: "id", typeName: "INTEGER"},
			{name: "body", typeName: "VARCHAR", length: 1000},
			{name: "price", typeName: "NUMERIC", length: 12, scale: 4},
			{name: "weight", typeName: "DOUBLE"},
			{name: "code", typeName: "CHAR", length: 8, notNull: true},
			{name: "labels", typeName: "SET"},
			{name: "saved_at", typeName: "TIMESTAMPTZ"},
		}, nil},
	} {
		db, table, logged := openExisting(t, tc.columns...)
		if err := db.AutoMigrate(&changedRow{}); err != nil || len(table.ddl) != 0 {
			t.Errorf("%s: error %v, sent %q", name, err, table.ddl)
		}
		if len(logged.lines) != len(tc.want) {
			t.Fatalf("%s: warnings %q, want %d", name, logged.lines, len(tc.want))
		}
		for i, want := range tc.want {
			if !strings.Contains(logged.lines[i], want) {
				t.Errorf("%s: warning %q, want %q", name, logged.lines[i], want)
			}
		}
	}
}
