package dialector

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// GORM's default lists leave ORDER BY and LIMIT out of UPDATE and DELETE, so a
// statement limited to one row would change every matching row.
var (
	updateClauses = []string{"UPDATE", "SET", "WHERE", "ORDER BY", "LIMIT"}
	// The server refuses DELETE ... ORDER BY. The clause is in this list so that
	// an ordered, limited delete can never run without its order;
	// checkLimitedDelete takes an order without a limit out again.
	deleteClauses = []string{"DELETE", "FROM", "WHERE", "ORDER BY", "LIMIT"}
)

// registerLimitChecks refuses limited writes that CUBRID cannot run. Each check
// runs before the Before hooks, so a refused write changes nothing, and again
// after them, because a hook can add a limit, but before GORM writes the
// associations.
func registerLimitChecks(db *gorm.DB) error {
	update, remove := db.Callback().Update(), db.Callback().Delete()
	return errors.Join(
		update.Before("gorm:before_update").Register("cubrid:check_limited_update", checkLimitedUpdate),
		update.Before("gorm:save_before_associations").Register("cubrid:check_limited_update_after_hooks", checkLimitedUpdate),
		remove.Before("gorm:before_delete").Register("cubrid:check_limited_delete", checkLimitedDelete),
		remove.Before("gorm:delete_before_associations").Register("cubrid:check_limited_delete_after_hooks", checkLimitedDelete),
	)
}

// checkLimitedUpdate refuses an update with an offset: CUBRID has no OFFSET in
// UPDATE.
func checkLimitedUpdate(db *gorm.DB) {
	limit, _ := db.Statement.Clauses["LIMIT"].Expression.(clause.Limit)
	if db.Error == nil && limit.Offset > 0 {
		_ = db.AddError(errors.New("cubrid: UPDATE does not support OFFSET; select the keys first and update by key"))
	}
}

// checkLimitedDelete refuses three deletes that CUBRID cannot run as asked:
//   - with an offset: CUBRID has no OFFSET in DELETE, nor in the UPDATE that a
//     soft delete sends.
//   - with an order and a limit: CUBRID has no DELETE ... ORDER BY, so the
//     server would pick the rows. A soft delete is an UPDATE, which accepts
//     both. Without a limit the order changes nothing and is left out.
//   - with selected associations and a limit: GORM deletes those of every given
//     parent before it deletes the parents.
func checkLimitedDelete(db *gorm.DB) {
	if db.Error != nil {
		return
	}
	stmt := db.Statement
	limit, _ := stmt.Clauses["LIMIT"].Expression.(clause.Limit)
	if limit.Offset > 0 {
		_ = db.AddError(errors.New("cubrid: DELETE does not support OFFSET; select the keys first and delete by key"))
		return
	}
	if limit.Limit == nil || *limit.Limit < 0 {
		delete(stmt.Clauses, "ORDER BY")
		return
	}
	if _, ordered := stmt.Clauses["ORDER BY"]; ordered && !isSoftDelete(db) {
		_ = db.AddError(errors.New("cubrid: DELETE does not support ORDER BY with LIMIT; select the keys first and delete by key"))
		return
	}
	if stmt.Schema == nil {
		return
	}
	selected, _ := stmt.SelectAndOmitColumns(true, false)
	for name := range stmt.Schema.Relationships.Relations {
		if selected[name] {
			_ = db.AddError(fmt.Errorf("cubrid: cannot delete association %q together with LIMIT; select the keys first and delete by key", name))
			return
		}
	}
}

// isSoftDelete reports whether GORM will send this delete as an UPDATE. The
// delete clauses of a field type can replace the statement, as gorm.DeletedAt
// does, or only add a condition, which leaves it a DELETE. To tell them apart,
// they are applied to a copy of the statement with an empty model, and the SQL
// they build decides. Nothing is sent and the caller's model does not change.
// A field type that decides by the value of the model can still be taken for a
// soft delete and send a DELETE. That one keeps its ORDER BY, so the server
// refuses it.
func isSoftDelete(db *gorm.DB) bool {
	parsed := db.Statement.Schema
	if parsed == nil || len(parsed.DeleteClauses) == 0 || db.Statement.Unscoped {
		return false
	}
	// Session copies the statement when it is asked to skip hooks.
	stmt := db.Session(&gorm.Session{SkipHooks: true, DryRun: true}).Statement
	model := reflect.New(parsed.ModelType)
	stmt.Model, stmt.Dest, stmt.ReflectValue = model.Interface(), model.Interface(), model.Elem()
	for _, c := range parsed.DeleteClauses {
		stmt.AddClause(c)
	}
	// The field can put a comment or a hint in front.
	built := strings.TrimSpace(stmt.SQL.String())
	for strings.HasPrefix(built, "/*") {
		_, rest, _ := strings.Cut(built, "*/")
		built = strings.TrimSpace(rest)
	}
	return strings.HasPrefix(built, "UPDATE")
}
