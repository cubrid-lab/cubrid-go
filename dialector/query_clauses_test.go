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
	} {
		got, err := find(t, gorm.Config{}, lock(l))
		if got != "" || err == nil || !strings.Contains(err.Error(), fmt.Sprintf("cubrid: unsupported locking clause %q", name)) {
			t.Errorf("%s: sent %q, error %v", name, got, err)
		}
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
