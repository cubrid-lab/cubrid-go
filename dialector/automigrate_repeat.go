package dialector

import (
	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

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
