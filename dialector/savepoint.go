package dialector

import (
	"fmt"
	"regexp"

	"gorm.io/gorm"
)

var _ gorm.SavePointerDialectorInterface = (*Dialector)(nil)

// savepointName allows only plain identifiers, because the name of a savepoint
// is part of the SQL text and cannot be bound. GORM's own names, such as
// sp1234, match.
var savepointName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// SavePoint creates a savepoint. GORM calls it for a nested transaction.
func (d *Dialector) SavePoint(tx *gorm.DB, name string) error {
	return execSavepoint(tx, "SAVEPOINT ", name)
}

// RollbackTo undoes the work since the savepoint. The transaction stays open.
func (d *Dialector) RollbackTo(tx *gorm.DB, name string) error {
	return execSavepoint(tx, "ROLLBACK TO SAVEPOINT ", name)
}

func execSavepoint(tx *gorm.DB, command, name string) error {
	if !savepointName.MatchString(name) {
		return fmt.Errorf("cubrid: invalid savepoint name %q: use letters, digits and underscores", name)
	}
	return tx.Exec(command + name).Error
}
