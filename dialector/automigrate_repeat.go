package dialector

import (
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// AutoMigrate sends DDL for what the database does not have. The two parts of a
// model in this file always looked missing, so each run sent them again.

// columnWithDefaultOf is an existing column that reports the default of its
// field. The driver cannot tell the default of a column. GORM takes that for a
// column without one, and would change it with ALTER COLUMN ... TYPE, which
// CUBRID does not have.
type columnWithDefaultOf struct {
	columnType
	field *schema.Field
}

// columnType lets columnWithDefaultOf embed a gorm.ColumnType, which has a method
// of that name.
type columnType = gorm.ColumnType

func (c columnWithDefaultOf) DefaultValue() (value string, ok bool) {
	if !c.field.HasDefaultValue || c.field.DefaultValueInterface == nil && strings.EqualFold(c.field.DefaultValue, "NULL") {
		return "", false // GORM reads the tag default:null as no default
	}
	return c.field.DefaultValue, true
}

// CreateConstraint adds the foreign key or the unique constraint to the table.
// It only logs a warning for a CHECK constraint: CUBRID accepts the statement
// but stores nothing, so the constraint would be missing again on the next run.
func (m *Migrator) CreateConstraint(dst interface{}, name string) error {
	return m.RunWithValue(dst, func(stmt *gorm.Statement) error {
		constraint, _ := m.GuessConstraintInterfaceAndTable(stmt, name)
		if check, ok := constraint.(*schema.CheckConstraint); ok {
			m.DB.Logger.Warn(m.DB.Statement.Context,
				"cubrid: constraint %q on %q is not added: CUBRID does not store or enforce CHECK constraints",
				check.Name, stmt.Table)
			return nil
		}
		return m.Migrator.CreateConstraint(dst, name)
	})
}
