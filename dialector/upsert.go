package dialector

import (
	"errors"
	"fmt"
	"reflect"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// buildOnConflictClause renders GORM's OnConflict as CUBRID's
// ON DUPLICATE KEY UPDATE. GORM adds this clause itself when it saves
// associations and in Save(). Forms CUBRID cannot express set an error, so
// the statement is not sent.
func buildOnConflictClause(c clause.Clause, builder clause.Builder) {
	stmt, isStatement := builder.(*gorm.Statement)
	onConflict, isOnConflict := c.Expression.(clause.OnConflict)
	if !isStatement || !isOnConflict || c.Builder != nil {
		c.Build(builder)
		return
	}

	assignments, err := duplicateKeyAssignments(stmt, onConflict)
	if err != nil {
		_ = stmt.AddError(fmt.Errorf("cubrid: unsupported ON CONFLICT: %w", err))
		return
	}

	_, _ = builder.WriteString("ON DUPLICATE KEY UPDATE ")
	for i, assignment := range assignments {
		if i > 0 {
			_ = builder.WriteByte(',')
		}
		builder.WriteQuoted(assignment.Column)
		_ = builder.WriteByte('=')
		if column, ok := assignment.Value.(clause.Column); ok {
			builder.WriteQuoted(column)
		} else {
			builder.AddVar(builder, assignment.Value)
		}
	}
}

// duplicateKeyAssignments translates onConflict into the assignments of
// ON DUPLICATE KEY UPDATE.
func duplicateKeyAssignments(stmt *gorm.Statement, onConflict clause.OnConflict) ([]clause.Assignment, error) {
	if onConflict.OnConstraint != "" || len(onConflict.Where.Exprs) > 0 || len(onConflict.TargetWhere.Exprs) > 0 {
		return nil, errors.New("constraint names and conditions are not supported")
	}
	// CUBRID applies the update on a clash with any unique key, so a narrower
	// target cannot be honored. GORM itself names the primary key, which is
	// accepted.
	if len(onConflict.Columns) > 0 && !isPrimaryKey(stmt, onConflict.Columns) {
		return nil, errors.New("a conflict target other than the primary key is not supported")
	}

	values, _ := stmt.Clauses["VALUES"].Expression.(clause.Values)

	if onConflict.DoNothing {
		var name string
		if stmt.Schema != nil && len(stmt.Schema.PrimaryFieldDBNames) > 0 {
			name = stmt.Schema.PrimaryFieldDBNames[0]
		} else if len(values.Columns) > 0 {
			name = values.Columns[0].Name
		} else {
			return nil, errors.New("no column to express DO NOTHING with")
		}
		column := clause.Column{Name: name}
		return []clause.Assignment{{Column: column, Value: column}}, nil
	}

	if len(onConflict.DoUpdates) == 0 {
		return nil, errors.New("no columns to update")
	}
	assignments := make([]clause.Assignment, 0, len(onConflict.DoUpdates))
	for _, assignment := range onConflict.DoUpdates {
		switch value := assignment.Value.(type) {
		case clause.Column:
			if strings.EqualFold(value.Table, "excluded") {
				inserted, err := insertedValue(values, value.Name)
				if err != nil {
					return nil, err
				}
				assignment.Value = inserted
			}
		case clause.Expr:
			if strings.Contains(strings.ToLower(value.SQL), "excluded.") {
				return nil, errors.New("`excluded` cannot be used inside an expression")
			}
		}
		assignments = append(assignments, assignment)
	}
	return assignments, nil
}

// insertedValue returns the value being inserted into the named column. CUBRID
// has no VALUES(column) function, so the value is bound again, which is only
// possible when every inserted row has the same one.
func insertedValue(values clause.Values, name string) (interface{}, error) {
	for i, column := range values.Columns {
		if column.Name != name || len(values.Values) == 0 {
			continue
		}
		first := values.Values[0][i]
		for _, row := range values.Values[1:] {
			if !reflect.DeepEqual(first, row[i]) {
				return nil, fmt.Errorf(
					"column %q differs between rows; CUBRID cannot refer to the row being inserted, "+
						"so upsert these rows one at a time", name)
			}
		}
		return first, nil
	}
	return nil, fmt.Errorf("column %q is not among the inserted columns", name)
}

func isPrimaryKey(stmt *gorm.Statement, columns []clause.Column) bool {
	if stmt.Schema == nil || len(columns) != len(stmt.Schema.PrimaryFieldDBNames) {
		return false
	}
	for _, column := range columns {
		field := stmt.Schema.LookUpField(column.Name)
		if column.Name != clause.PrimaryKey && (field == nil || !field.PrimaryKey) {
			return false
		}
	}
	return true
}

// createRowByRow wraps GORM's create callback for upserts into structs, which
// are sent one row per statement:
//   - CUBRID cannot refer to the row being inserted, so rows that differ in an
//     updated column, such as children of different parents in an association
//     save, cannot share one ON DUPLICATE KEY UPDATE.
//   - A duplicate is visible only per statement: CUBRID reports 2 affected rows
//     for it. It uses up a generated ID that no row gets, which drivers up to
//     v0.3.0 return from LastInsertId; later ones return 0.
//
// Only GORM's default transaction keeps the rows together. With
// SkipDefaultTransaction, and in a transaction that the application began, the
// rows before a failing one stay unless the application rolls back.
func createRowByRow(create func(*gorm.DB)) func(*gorm.DB) {
	return func(db *gorm.DB) {
		stmt := db.Statement
		conflict, upsert := stmt.Clauses["ON CONFLICT"]
		if !upsert || db.Error != nil || db.DryRun || stmt.Schema == nil || stmt.SQL.Len() > 0 {
			create(db)
			return
		}
		switch stmt.Dest.(type) {
		case map[string]interface{}, *map[string]interface{}, []map[string]interface{}, *[]map[string]interface{}:
			create(db)
			return
		}

		rows := stmt.ReflectValue
		switch rows.Kind() {
		case reflect.Struct:
			createRow(db, create, conflict)
		case reflect.Slice, reflect.Array:
			if rows.Len() == 0 {
				create(db)
				return
			}
			var total int64
			// GORM consumes this setting while building a row's values.
			track, tracked := stmt.Settings.Load("gorm:update_track_time")
			for i := 0; i < rows.Len() && db.Error == nil; i++ {
				stmt.SQL.Reset()
				stmt.Vars = nil
				delete(stmt.Clauses, "VALUES")
				if tracked {
					stmt.Settings.Store("gorm:update_track_time", track)
				}
				// UpdateAll is expanded in place for the row it was built for.
				stmt.Clauses["ON CONFLICT"] = conflict
				stmt.ReflectValue = reflect.Indirect(rows.Index(i))
				createRow(db, create, conflict)
				total += db.RowsAffected
			}
			stmt.ReflectValue = rows
			db.RowsAffected = total
			if stmt.Result != nil {
				stmt.Result.RowsAffected = total
			}
		default:
			create(db)
		}
	}
}

// createRow creates the struct in stmt.ReflectValue and, for a duplicate,
// takes back the ID GORM filled in: it belongs to no row. If GORM is about to
// use that ID as a foreign key, the duplicate is an error.
func createRow(db *gorm.DB, create func(*gorm.DB), conflict clause.Clause) {
	stmt := db.Statement
	row := stmt.ReflectValue
	key := stmt.Schema.PrioritizedPrimaryField
	generated := false
	if key != nil && key.HasDefaultValue && row.Kind() == reflect.Struct {
		_, generated = key.ValueOf(stmt.Context, row)
	}

	// GORM leaves the count of the row before when this one fails.
	db.RowsAffected = 0
	create(db)

	const duplicate = 2
	if db.Error != nil || db.RowsAffected != duplicate {
		return
	}
	if generated {
		_ = db.AddError(key.Set(stmt.Context, row, reflect.Zero(key.FieldType).Interface()))
		_ = db.AddError(checkNotLinked(stmt, row))
	}
	if onConflict, ok := conflict.Expression.(clause.OnConflict); ok && onConflict.DoNothing {
		db.RowsAffected = 0
		if stmt.Result != nil {
			stmt.Result.RowsAffected = 0
		}
	}
}
