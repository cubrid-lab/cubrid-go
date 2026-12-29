package dialector

import (
	"errors"
	"fmt"

	cubrid "github.com/cubrid-lab/cubrid-go"
	"gorm.io/gorm"
)

var _ gorm.ErrorTranslator = (*Dialector)(nil)

// translatedErrors maps error codes of the database server, with their names in
// the CUBRID source (src/base/error_code.h), to the errors of GORM.
var translatedErrors = map[int]error{
	-670: gorm.ErrDuplicatedKey,      // ER_BTREE_UNIQUE_FAILED: unique or primary key
	-886: gorm.ErrDuplicatedKey,      // ER_UNIQUE_VIOLATION_WITHKEY
	-922: gorm.ErrForeignKeyViolated, // ER_FK_INVALID: no parent row for the foreign key value
	-924: gorm.ErrForeignKeyViolated, // ER_FK_RESTRICT: a child row restricts the update or delete
}

// Translate returns gorm.ErrDuplicatedKey or gorm.ErrForeignKeyViolated for a
// violated unique or foreign key. GORM calls it if gorm.Config.TranslateError
// is set. The error of the driver stays wrapped, so errors.As still finds it.
// Any other error is returned as it is.
//
// The driver uses IntegrityError only for errors of the database server. An
// error of the broker with the same number is another error.
func (d *Dialector) Translate(err error) error {
	var violation *cubrid.IntegrityError
	if !errors.As(err, &violation) {
		return err
	}
	translated, known := translatedErrors[violation.Code]
	// GORM passes the error of an association through here more than once.
	if !known || errors.Is(err, translated) {
		return err
	}
	return fmt.Errorf("%w: %w", translated, err)
}
