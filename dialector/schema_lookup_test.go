package dialector

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// catalogServer stands in for a server with a catalog. It answers a count with
// 1 if objects has the view and the values of the parameters, as in
// "db_index app items idx_name", and records everything that it is asked.
type catalogServer struct {
	version string
	objects map[string]bool
	columns []string // of each table: name and type
	tables  []string // the answer to a query for the names in db_class
	fail    error
	queries []string
	args    [][]string
	ddl     []string
}

func (s *catalogServer) Connect(context.Context) (driver.Conn, error) { return catalogConn{s}, nil }
func (s *catalogServer) Driver() driver.Driver                        { return nil }

type catalogConn struct{ server *catalogServer }

func (catalogConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("not used") }
func (catalogConn) Close() error                        { return nil }
func (catalogConn) Begin() (driver.Tx, error)           { return nil, errors.New("not used") }
func (c catalogConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.server.ddl = append(c.server.ddl, query)
	return driver.RowsAffected(0), nil
}

var catalogView = regexp.MustCompile(`^SELECT COUNT\(\*\) FROM (db_\w+) WHERE`)

func (c catalogConn) QueryContext(_ context.Context, query string, named []driver.NamedValue) (driver.Rows, error) {
	s := c.server
	if query == "SELECT VERSION()" {
		return &catalogRows{columns: []string{"version"}, row: []driver.Value{s.version}}, nil
	}
	var args []string
	for _, arg := range named {
		args = append(args, fmt.Sprint(arg.Value))
	}
	s.queries, s.args = append(s.queries, query), append(s.args, args)
	if s.fail != nil {
		return nil, s.fail
	}
	if strings.HasPrefix(query, "SELECT class_name FROM db_class ") {
		return &nameRows{names: s.tables}, nil
	}
	view := catalogView.FindStringSubmatch(query)
	if view == nil {
		return &catalogRows{columns: s.columns}, nil
	}
	count := int64(0)
	if s.objects[view[1]+" "+strings.Join(args, " ")] {
		count = 1
	}
	return &catalogRows{columns: []string{"count"}, row: []driver.Value{count}}, nil
}

type catalogRows struct {
	columns []string
	row     []driver.Value
}

func (r *catalogRows) Columns() (names []string) {
	for _, column := range r.columns {
		names = append(names, strings.Fields(column)[0])
	}
	return names
}
func (r *catalogRows) Close() error { return nil }
func (r *catalogRows) Next(dest []driver.Value) error {
	if r.row == nil {
		return io.EOF
	}
	copy(dest, r.row)
	r.row = nil
	return nil
}
func (r *catalogRows) ColumnTypeDatabaseTypeName(i int) string {
	return strings.TrimPrefix(r.columns[i], strings.Fields(r.columns[i])[0]+" ")
}

// nameRows is a result with one name in each row.
type nameRows struct{ names []string }

func (r *nameRows) Columns() []string { return []string{"class_name"} }
func (r *nameRows) Close() error      { return nil }
func (r *nameRows) Next(dest []driver.Value) error {
	if len(r.names) == 0 {
		return io.EOF
	}
	dest[0], r.names = r.names[0], r.names[1:]
	return nil
}

// errorLog records what GORM would log as an error and as a warning.
type errorLog struct {
	logger.Interface
	lines    []string
	warnings []string
}

func (l *errorLog) LogMode(logger.LogLevel) logger.Interface { return l }
func (l *errorLog) Error(_ context.Context, format string, args ...interface{}) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}
func (l *errorLog) Warn(_ context.Context, format string, args ...interface{}) {
	l.warnings = append(l.warnings, fmt.Sprintf(format, args...))
}

func (s *catalogServer) open(t *testing.T) (*gorm.DB, *errorLog) {
	t.Helper()
	logged := &errorLog{Interface: logger.Discard}
	sqlDB := sql.OpenDB(s)
	t.Cleanup(func() { _ = sqlDB.Close() })
	db, err := gorm.Open(OpenDB(sqlDB), &gorm.Config{Logger: logged, SkipDefaultTransaction: true})
	if err != nil {
		t.Fatal(err)
	}
	return db, logged
}

type lookupOwner struct{ ID int }

// lookupPlain has only names in lower case.
type lookupPlain struct {
	ID            int
	LookupOwnerID int
	LookupOwner   lookupOwner
}

type lookupTeam struct {
	ID      int
	Members []lookupMember
}

type lookupMember struct {
	ID           int
	LookupTeamID int
}

type lookupItem struct {
	ID            int
	Code          string `gorm:"index:Idx_Code"`
	Label         string `gorm:"column:ItemLabel;unique"`
	LookupOwnerID int
	LookupOwner   lookupOwner
}

func (lookupItem) TableName() string { return "Items" }

type appItem struct {
	ID       int
	Code     string `gorm:"index:Idx_Code"`
	ParentID *int
	Parent   *appItem
}

func (appItem) TableName() string { return "app.Items" }

const itemKey = "fk_Items_lookup_owner"

// The lookups ask CUBRID's own catalog. CUBRID keeps names in lower case, and
// since 11.2 two users can have tables of the same name, so a name without an
// owner is one of the current user.
func TestSchemaLookups(t *testing.T) {
	both := []string{
		"db_class items", "db_attribute items itemlabel", "db_index items idx_code",
		"db_index items fk_items_lookup_owner", "db_index items uni_items_item_label", "db_index lookup_members fk_lookup_teams_members",
	}
	owned := []string{"db_class items app", "db_attribute items code app", "db_index items idx_code app", "db_index items fk_app_items_parent app"}
	objects := map[string]bool{}
	for _, object := range append(both, owned...) {
		objects[object] = true
	}
	other := func(db *gorm.DB) gorm.Migrator { return db.Table("app.Items").Migrator() }
	for name, tc := range map[string]struct {
		ask  func(db *gorm.DB) bool
		want bool
		args []string
	}{
		"table of a model":             {func(db *gorm.DB) bool { return db.Migrator().HasTable(&lookupItem{}) }, true, []string{"items"}},
		"table by name":                {func(db *gorm.DB) bool { return db.Migrator().HasTable("ITEMS") }, true, []string{"items"}},
		"missing table":                {func(db *gorm.DB) bool { return db.Migrator().HasTable("others") }, false, []string{"others"}},
		"column by field":              {func(db *gorm.DB) bool { return db.Migrator().HasColumn(&lookupItem{}, "Label") }, true, []string{"items", "itemlabel"}},
		"column by name":               {func(db *gorm.DB) bool { return db.Migrator().HasColumn("Items", "ItemLabel") }, true, []string{"items", "itemlabel"}},
		"missing column":               {func(db *gorm.DB) bool { return db.Migrator().HasColumn(&lookupItem{}, "x") }, false, []string{"items", "x"}},
		"index":                        {func(db *gorm.DB) bool { return db.Migrator().HasIndex(&lookupItem{}, "Idx_Code") }, true, []string{"items", "idx_code"}},
		"index by field":               {func(db *gorm.DB) bool { return db.Migrator().HasIndex(&lookupItem{}, "Code") }, true, []string{"items", "idx_code"}},
		"foreign key":                  {func(db *gorm.DB) bool { return db.Migrator().HasConstraint(&lookupItem{}, itemKey) }, true, []string{"items", "fk_items_lookup_owner"}},
		"foreign key by field":         {func(db *gorm.DB) bool { return db.Migrator().HasConstraint(&lookupItem{}, "LookupOwner") }, true, []string{"items", "fk_items_lookup_owner"}},
		"foreign key by table":         {func(db *gorm.DB) bool { return db.Migrator().HasConstraint("Items", itemKey) }, true, []string{"items", "fk_items_lookup_owner"}},
		"unique constraint":            {func(db *gorm.DB) bool { return db.Migrator().HasConstraint(&lookupItem{}, "Label") }, true, []string{"items", "uni_items_item_label"}},
		"foreign key of another table": {func(db *gorm.DB) bool { return db.Migrator().HasConstraint(&lookupTeam{}, "Members") }, true, []string{"lookup_members", "fk_lookup_teams_members"}},
		"missing constraint":           {func(db *gorm.DB) bool { return db.Migrator().HasConstraint(&lookupItem{}, "fk_x") }, false, []string{"items", "fk_x"}},
		"owner: table":                 {func(db *gorm.DB) bool { return db.Migrator().HasTable(&appItem{}) }, true, []string{"items", "app"}},
		"owner: table by name":         {func(db *gorm.DB) bool { return db.Migrator().HasTable("app.items") }, true, []string{"items", "app"}},
		"owner: other owner":           {func(db *gorm.DB) bool { return db.Migrator().HasTable("b.items") }, false, []string{"items", "b"}},
		"owner: column":                {func(db *gorm.DB) bool { return db.Migrator().HasColumn(&appItem{}, "Code") }, true, []string{"items", "code", "app"}},
		"owner: index":                 {func(db *gorm.DB) bool { return db.Migrator().HasIndex(&appItem{}, "Code") }, true, []string{"items", "idx_code", "app"}},
		"owner: foreign key":           {func(db *gorm.DB) bool { return db.Migrator().HasConstraint(&appItem{}, "Parent") }, true, []string{"items", "fk_app_items_parent", "app"}},
		"owner: unknown key":           {func(db *gorm.DB) bool { return db.Migrator().HasConstraint(&appItem{}, "x") }, false, []string{"items", "x", "app"}},
		"owner: db.Table":              {func(db *gorm.DB) bool { return other(db).HasTable(&lookupItem{}) }, true, []string{"items", "app"}},
		"owner: db.Table column":       {func(db *gorm.DB) bool { return other(db).HasColumn(&lookupItem{}, "Code") }, true, []string{"items", "code", "app"}},
	} {
		for _, version := range []string{"11.4.7.1995-f39ab8c", "11.2.9.0866", "12.0.0.0001", "unknown"} {
			server := &catalogServer{version: version, objects: objects}
			db, logged := server.open(t)
			if got := tc.ask(db); got != tc.want || len(logged.lines) != 0 {
				t.Errorf("%s on %s: %v, want %v, logged %q", name, version, got, tc.want, logged.lines)
			}
			if len(server.queries) != 1 || !reflect.DeepEqual(server.args[0], tc.args) {
				t.Errorf("%s on %s: queries %q with %q, want one with %q", name, version, server.queries, server.args, tc.args)
				continue
			}
			condition := " AND owner_name = CURRENT_USER"
			if strings.HasPrefix(name, "owner: ") {
				condition = " AND owner_name = UPPER(?)"
			}
			if !strings.HasSuffix(server.queries[0], condition) {
				t.Errorf("%s on %s: query %s", name, version, server.queries[0])
			}
		}
	}
}

// Before 11.2, a name belongs to one table, whoever owns it, and db_attribute
// and db_index do not say who that is.
func TestSchemaLookupsBefore112(t *testing.T) {
	for _, version := range []string{"11.0.17.0384", "10.2.19.8991"} {
		for name, model := range map[string]interface{}{"plain": &lookupItem{}, "with an owner": &appItem{}} {
			server := &catalogServer{version: version, objects: map[string]bool{
				"db_class items": true, "db_attribute items code": true, "db_index items idx_code": true, "db_index items fk_x": true,
			}}
			db, _ := server.open(t)
			m := db.Migrator()
			if !m.HasTable(model) || !m.HasColumn(model, "Code") || !m.HasIndex(model, "Code") || !m.HasConstraint(model, "fk_x") {
				t.Errorf("%s on %s: an object was not found: %q with %q", name, version, server.queries, server.args)
			}
			if sent := strings.Join(server.queries, "\n"); strings.Contains(sent, "owner_name") {
				t.Errorf("%s on %s: sent %s", name, version, sent)
			}
		}
	}
}

// The lookups can only answer yes or no, so a failed one must leave a trace.
// It must not stop the next lookup or statement on the same handle.
func TestFailedSchemaLookupIsLogged(t *testing.T) {
	refused := errors.New("refused by the server")
	for name, ask := range map[string]func(m gorm.Migrator) bool{
		"HasTable":        func(m gorm.Migrator) bool { return m.HasTable(&lookupItem{}) },
		"HasColumn":       func(m gorm.Migrator) bool { return m.HasColumn(&lookupItem{}, "Code") },
		"HasIndex":        func(m gorm.Migrator) bool { return m.HasIndex(&lookupItem{}, "Code") },
		"HasConstraint":   func(m gorm.Migrator) bool { return m.HasConstraint(&lookupItem{}, itemKey) },
		"CurrentDatabase": func(m gorm.Migrator) bool { return m.CurrentDatabase() != "" },
	} {
		server := &catalogServer{version: "11.4", fail: refused, objects: map[string]bool{"db_class items": true}}
		db, logged := server.open(t)
		m := db.Migrator()
		if ask(m) {
			t.Errorf("%s: true, want false", name)
		}
		if len(logged.lines) != 1 || !strings.Contains(logged.lines[0], "cubrid: "+name) || !strings.Contains(logged.lines[0], refused.Error()) {
			t.Errorf("%s: logged %q", name, logged.lines)
		}
		server.fail = nil
		if !m.HasTable(&lookupItem{}) {
			t.Errorf("%s: the next lookup did not use the server's answer", name)
		}
		if err := m.DropTable("x"); err != nil {
			t.Errorf("%s: the next statement: %v", name, err)
		}
	}
	db, logged := (&catalogServer{version: "11.4"}).open(t)
	if db.Migrator().HasTable(7) || len(logged.lines) != 1 {
		t.Errorf("a value that is no model: logged %q", logged.lines)
	}
}

// A lookup only reads, so it also runs on a handle that prints its changes, and
// on one that keeps an earlier error.
func TestSchemaLookupOnOtherHandles(t *testing.T) {
	server := &catalogServer{version: "11.4", objects: map[string]bool{"db_class items": true}}
	db, _ := server.open(t)
	if !db.Session(&gorm.Session{DryRun: true}).Migrator().HasTable("items") {
		t.Error("DryRun: false, want true")
	}
	failed := db.Session(&gorm.Session{})
	_ = failed.AddError(gorm.ErrInvalidData)
	if !failed.Migrator().HasTable("items") {
		t.Error("after an error: false, want true")
	}
	_ = failed.Migrator().CurrentDatabase() // GORM's own form of this lookup panics here
}

// The second AutoMigrate of a model that did not change sends no DDL.
func TestSecondAutoMigrateSendsNoDDL(t *testing.T) {
	objects := func(names ...string) map[string]bool {
		found := map[string]bool{}
		for _, name := range names {
			found[name] = true
		}
		return found
	}
	itemColumns := []string{"id BIGINT", "code VARCHAR", "itemlabel VARCHAR", "lookup_owner_id BIGINT"}
	appColumns := []string{"id BIGINT", "code VARCHAR", "parent_id BIGINT"}
	for name, tc := range map[string]struct {
		model   interface{}
		columns []string
		objects map[string]bool
		reads   string
		ddl     []string
	}{
		"foreign key": {&lookupPlain{}, []string{"id BIGINT", "lookup_owner_id BIGINT"},
			objects("db_class lookup_plains", "db_index lookup_plains fk_lookup_plains_lookup_owner"),
			`FROM "lookup_plains" LIMIT`, nil},
		"unchanged": {&lookupItem{}, itemColumns,
			objects("db_class items", "db_index items idx_code", "db_index items fk_items_lookup_owner"),
			`FROM "Items" LIMIT`, nil},
		"without the foreign key": {&lookupItem{}, itemColumns, objects("db_class items", "db_index items idx_code"), `FROM "Items" LIMIT`,
			[]string{`ALTER TABLE "Items" ADD CONSTRAINT "fk_Items_lookup_owner" FOREIGN KEY ("lookup_owner_id") REFERENCES "lookup_owners"("id")`}},
		"with an owner": {&appItem{}, appColumns,
			objects("db_class items app", "db_index items idx_code app", "db_index items fk_app_items_parent app"),
			`FROM "app"."Items" LIMIT`, nil},
		"with an owner, without the rest": {&appItem{}, appColumns[:2], objects("db_class items app"), `FROM "app"."Items" LIMIT`,
			[]string{
				`ALTER TABLE "app"."Items" ADD "parent_id" BIGINT`,
				`ALTER TABLE "app"."Items" ADD CONSTRAINT "fk_app_Items_parent" FOREIGN KEY ("parent_id") REFERENCES "app"."Items"("id")`,
				`CREATE INDEX "Idx_Code" ON "app"."Items"("code")`,
			}},
	} {
		server := &catalogServer{version: "11.4", objects: tc.objects, columns: tc.columns}
		db, logged := server.open(t)
		tc.objects["db_class lookup_owners"] = true // GORM migrates it too
		if err := db.AutoMigrate(tc.model); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !reflect.DeepEqual(server.ddl, tc.ddl) || len(logged.lines) != 0 {
			t.Errorf("%s: logged %q, sent\n %s\nwant\n %s", name, logged.lines, strings.Join(server.ddl, "\n "), strings.Join(tc.ddl, "\n "))
		}
		if !strings.Contains(strings.Join(server.queries, "\n"), tc.reads) {
			t.Errorf("%s: read the columns with %q, want %s", name, server.queries, tc.reads)
		}
	}
}
