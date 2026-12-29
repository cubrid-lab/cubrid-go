package dialector

import (
	"fmt"
	"math"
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

// buildLockingClause renders FOR UPDATE [OF table], the only row lock that a
// CUBRID query can ask for. Any other lock sets an error, so the query is not
// sent. The clause is written anyway: GORM drops the error of a subquery, and
// then the server must refuse the SQL instead of running it without the lock.
func buildLockingClause(c clause.Clause, builder clause.Builder) {
	stmt, isStatement := builder.(*gorm.Statement)
	locking, isLocking := c.Expression.(clause.Locking)
	if isStatement && isLocking && c.Builder == nil &&
		(!strings.EqualFold(locking.Strength, clause.LockingStrengthUpdate) || locking.Options != "") {
		_ = stmt.AddError(fmt.Errorf("cubrid: unsupported locking clause %q: only FOR UPDATE [OF table] is supported",
			strings.TrimSpace("FOR "+locking.Strength+" "+locking.Options)))
	}
	c.Build(builder)
}
