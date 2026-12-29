package dialector

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
)

type queriedRow struct{ ID int }

// queryPool records each query and answers with an error, so no rows are needed.
type queryPool struct {
	recordingPool
	queries []string
}

var errQueryPool = errors.New("query pool has no rows")

func (p *queryPool) QueryContext(_ context.Context, query string, args ...interface{}) (*sql.Rows, error) {
	p.queries = append(p.queries, fmt.Sprint(query, args))
	return nil, errQueryPool
}

var sentRow = &sql.Row{}

func (p *queryPool) QueryRowContext(_ context.Context, query string, args ...interface{}) *sql.Row {
	p.queries = append(p.queries, fmt.Sprint(query, args))
	return sentRow
}

// find runs a query on a new pool and returns what was sent and the error.
func find(t *testing.T, config gorm.Config, refine func(*gorm.DB) *gorm.DB) (string, error) {
	t.Helper()
	pool := &queryPool{}
	config.SkipDefaultTransaction = true
	db, err := gorm.Open(&Dialector{conn: pool}, &config)
	if err != nil {
		t.Fatal(err)
	}
	db.Logger = db.Logger.LogMode(1)
	var rows []queriedRow
	err = refine(db).Find(&rows).Error
	if errors.Is(err, errQueryPool) {
		err = nil
	}
	return strings.Join(pool.queries, "\n"), err
}

// CUBRID has no OFFSET without a row count. The largest count that is sent
// keeps offset + count inside a BIGINT.
func TestOffsetWithoutLimit(t *testing.T) {
	for name, tc := range map[string]struct {
		refine func(*gorm.DB) *gorm.DB
		want   string
	}{
		"offset":          {func(db *gorm.DB) *gorm.DB { return db.Offset(3) }, " LIMIT 9223372036854775804 OFFSET ?[3]"},
		"canceled limit":  {func(db *gorm.DB) *gorm.DB { return db.Limit(5).Limit(-1).Offset(3) }, " LIMIT 9223372036854775804 OFFSET ?[3]"},
		"limit, offset":   {func(db *gorm.DB) *gorm.DB { return db.Limit(5).Offset(3) }, " LIMIT ? OFFSET ?[5 3]"},
		"limit":           {func(db *gorm.DB) *gorm.DB { return db.Limit(5) }, " LIMIT ?[5]"},
		"limit zero":      {func(db *gorm.DB) *gorm.DB { return db.Limit(0).Offset(3) }, " LIMIT ? OFFSET ?[0 3]"},
		"canceled offset": {func(db *gorm.DB) *gorm.DB { return db.Offset(3).Offset(-1) }, " []"},
		"subquery": {func(db *gorm.DB) *gorm.DB {
			return db.Table("(?) AS q", db.Session(&gorm.Session{NewDB: true}).Model(&queriedRow{}).Offset(2))
		}, `SELECT * FROM (SELECT * FROM "queried_rows" LIMIT 9223372036854775805 OFFSET ?) AS q[2]`},
	} {
		want := tc.want
		if !strings.HasPrefix(want, "SELECT") {
			want = `SELECT * FROM "queried_rows"` + want
		}
		if got, err := find(t, gorm.Config{}, tc.refine); got != want || err != nil {
			t.Errorf("%s:\n got %s, error %v\nwant %s", name, got, err, want)
		}
	}
}

// CUBRID has only FOR UPDATE [OF table]. Another lock is an error and is not
// sent: without the lock, the query would not protect what the caller expects.
func TestLockingClause(t *testing.T) {
	lock := func(l clause.Locking) func(*gorm.DB) *gorm.DB {
		return func(db *gorm.DB) *gorm.DB { return db.Clauses(l) }
	}
	for want, l := range map[string]clause.Locking{
		" FOR UPDATE[]":                   {Strength: "UPDATE"},
		` FOR UPDATE OF "queried_rows"[]`: {Strength: "UPDATE", Table: clause.Table{Name: clause.CurrentTable}},
		// GORM writes the strength as it is, so a table can be part of it.
		` FOR UPDATE OF queried_rows[]`:                 {Strength: "UPDATE OF queried_rows"},
		` FOR update of "queried_rows" , [my], dba.t[]`: {Strength: `update of "queried_rows" , [my], dba.t`},
	} {
		if got, err := find(t, gorm.Config{}, lock(l)); got != `SELECT * FROM "queried_rows"`+want || err != nil {
			t.Errorf("got %s, error %v, want %s", got, err, want)
		}
	}
	for name, l := range map[string]clause.Locking{
		"FOR SHARE":              {Strength: "SHARE"},
		"FOR UPDATE NOWAIT":      {Strength: "UPDATE", Options: "NOWAIT"},
		"FOR UPDATE SKIP LOCKED": {Strength: "UPDATE", Options: "SKIP LOCKED"},
		"FOR NO KEY UPDATE":      {Strength: "NO KEY UPDATE"},
		"FOR UPDATE OF t NOWAIT": {Strength: "UPDATE OF t NOWAIT"},
		"FOR UPDATE OF":          {Strength: "UPDATE OF"},
		"FOR UPDATED":            {Strength: "UPDATED"},
	} {
		got, err := find(t, gorm.Config{}, lock(l))
		if got != "" || err == nil || !strings.Contains(err.Error(), fmt.Sprintf("cubrid: unsupported locking clause %q", name)) {
			t.Errorf("%s: sent %q, error %v", name, got, err)
		}
	}
}

// Row has no error of its own to return, and GORM returns a nil *sql.Row if a
// query fails before it is sent. Scan must return the error, not panic.
func TestRowReturnsErrorFromBeforeTheQuery(t *testing.T) {
	pool := &queryPool{}
	db, err := gorm.Open(&Dialector{conn: pool}, &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	rows := func() *gorm.DB { return db.Model(&queriedRow{}).Select("id") }
	refused := rows().Clauses(clause.Locking{Strength: "SHARE"})
	failed := rows()
	_ = failed.AddError(gorm.ErrInvalidData)

	var id int
	if err := refused.Row().Scan(&id); err == nil || !strings.Contains(err.Error(), `unsupported locking clause "FOR SHARE"`) {
		t.Errorf("refused lock: %v", err)
	}
	if err := failed.Row().Err(); !errors.Is(err, gorm.ErrInvalidData) {
		t.Errorf("earlier error: %v", err)
	}
	if sent, err := rows().Clauses(clause.Locking{Strength: "SHARE"}).Rows(); sent != nil || err == nil {
		t.Errorf("Rows: %v, error %v", sent, err)
	}
	if len(pool.queries) != 0 {
		t.Errorf("sent %q", pool.queries)
	}
	if row := rows().Row(); row != sentRow || len(pool.queries) != 1 {
		t.Errorf("a query that is sent: row %v, sent %q", row, pool.queries)
	}
}

// GORM builds a subquery on its own handle and drops the error of that handle.
// The lock must stay in the SQL, so that the server refuses the outer query.
func TestUnsupportedLockInSubqueryIsNotDropped(t *testing.T) {
	got, err := find(t, gorm.Config{}, func(db *gorm.DB) *gorm.DB {
		sub := db.Session(&gorm.Session{NewDB: true}).Model(&queriedRow{}).Select("id").Clauses(clause.Locking{Strength: "SHARE"})
		return db.Where("id IN (?)", sub)
	})
	if err == nil && !strings.Contains(got, "FOR SHARE") {
		t.Errorf("sent %q, error %v", got, err)
	}
}

// A builder that the application sets in gorm.Config, or on one clause, wins.
func TestApplicationClauseBuilderWins(t *testing.T) {
	mine := func(_ clause.Clause, builder clause.Builder) { _, _ = builder.WriteString("/* mine */") }
	refine := func(db *gorm.DB) *gorm.DB { return db.Offset(1).Clauses(clause.Locking{Strength: "SHARE"}) }
	config := gorm.Config{ClauseBuilders: map[string]clause.ClauseBuilder{"LIMIT": mine, "FOR": mine}}
	want := `SELECT * FROM "queried_rows" /* mine */ /* mine */[]`
	if got, err := find(t, config, refine); got != want || err != nil {
		t.Errorf("got %s, error %v, want %s", got, err, want)
	}

	for name := range (&Dialector{}).ClauseBuilders() {
		called := false
		config := gorm.Config{ClauseBuilders: map[string]clause.ClauseBuilder{
			name: func(clause.Clause, clause.Builder) { called = true }}}
		openPool(t, &recordingPool{}, config).ClauseBuilders[name](clause.Clause{}, nil)
		if !called {
			t.Errorf("the dialector replaced the application's %s builder", name)
		}
	}
}
