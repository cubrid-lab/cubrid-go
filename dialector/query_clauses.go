package dialector

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// buildLimitClause renders GORM's Limit and Offset. An offset without a limit
// is a syntax error on CUBRID, so it gets a row count that is larger than any
// table. Everything else is rendered as GORM does.
func buildLimitClause(c clause.Clause, builder clause.Builder) {
	if limit, ok := c.Expression.(clause.Limit); ok && c.Builder == nil &&
		limit.Offset > 0 && (limit.Limit == nil || *limit.Limit < 0) {
		c.Expression = offsetOnly(limit.Offset)
	}
	c.Build(builder)
}

// offsetOnly is an offset without a limit.
type offsetOnly int

// Build writes the largest row count for which offset + count is still a
// BIGINT, the largest integer type of CUBRID.
func (offset offsetOnly) Build(builder clause.Builder) {
	count := math.MaxInt64 - int64(offset)
	_, _ = builder.WriteString("LIMIT " + strconv.FormatInt(count, 10) + " OFFSET ")
	builder.AddVar(builder, int(offset))
}

// updateLock matches the strengths of the locks that CUBRID has: UPDATE, and
// UPDATE OF with a list of tables, each quoted or not and with or without its
// schema. A word after the list, such as NOWAIT, does not match.
var updateLock = regexp.MustCompile("(?i)^\\s*UPDATE(\\s+OF\\s+" + lockedTable + "(\\s*,\\s*" + lockedTable + ")*)?\\s*$")

const lockedTable = "(\"[^\"]*\"|`[^`]*`|\\[[^\\]]*\\]|[^\\s,\"`\\[])+"

// buildLockingClause renders FOR UPDATE [OF table], the only row lock that a
// CUBRID query can ask for. Any other lock sets an error, so the query is not
// sent. The clause is written anyway: GORM drops the error of a subquery, and
// then the server must refuse the SQL instead of running it without the lock.
func buildLockingClause(c clause.Clause, builder clause.Builder) {
	stmt, isStatement := builder.(*gorm.Statement)
	locking, isLocking := c.Expression.(clause.Locking)
	if isStatement && isLocking && c.Builder == nil &&
		(!updateLock.MatchString(locking.Strength) || locking.Options != "") {
		_ = stmt.AddError(fmt.Errorf("cubrid: unsupported locking clause %q: only FOR UPDATE [OF table] is supported",
			strings.TrimSpace("FOR "+locking.Strength+" "+locking.Options)))
	}
	c.Build(builder)
}

// registerRowError makes db.Row return the error of a query that fails before
// it is sent, for example because of a lock that CUBRID does not have. GORM
// returns a nil *sql.Row there, and its Scan panics.
func registerRowError(db *gorm.DB) error {
	return db.Callback().Row().After("gorm:row").Register("cubrid:row_error", func(db *gorm.DB) {
		// "rows" is false for Row and true for Rows, which returns the error itself.
		rows, ok := db.Get("rows")
		if _, sent := db.Statement.Dest.(*sql.Row); ok && rows == false && !sent && db.Error != nil {
			db.Statement.Dest = errorRow(db.Error)
		}
	})
}

// errorRow returns a row whose Scan and Err return err. Only database/sql can
// put an error into a row, so it comes from a pool that cannot connect.
func errorRow(err error) *sql.Row {
	pool := sql.OpenDB(failingConnector{err})
	defer func() { _ = pool.Close() }()
	return pool.QueryRow("")
}

type failingConnector struct{ err error }

func (c failingConnector) Connect(context.Context) (driver.Conn, error) { return nil, c.err }
func (c failingConnector) Driver() driver.Driver                        { return nil }
