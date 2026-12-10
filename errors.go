package cubrid

import "fmt"

// CubridError is the base error type returned by the CUBRID driver.
// errors.As with a *CubridError target also finds the CubridError embedded
// in IntegrityError, ProgrammingError and OperationalError.
type CubridError struct {
	Code    int
	Message string
	// Indicator says who reported a server error: -1 when the CAS (broker)
	// reported it, -2 when the database server did; any other negative value
	// in the reply is kept as received. It is 0 for an error the driver
	// produces itself. A CAS error code is not a database server error code,
	// even when the numbers are equal.
	Indicator int
}

func (e *CubridError) Error() string {
	return fmt.Sprintf("cubrid: [%d] %s", e.Code, e.Message)
}

// IntegrityError is raised for constraint violations
// (unique key, foreign key, NOT NULL).
type IntegrityError struct{ CubridError }

// Unwrap returns the embedded *CubridError, for errors.As.
func (e *IntegrityError) Unwrap() error { return &e.CubridError }

// ProgrammingError is raised for SQL syntax errors or missing objects.
type ProgrammingError struct{ CubridError }

// Unwrap returns the embedded *CubridError, for errors.As.
func (e *ProgrammingError) Unwrap() error { return &e.CubridError }

// OperationalError is raised for network or server-side operational issues.
type OperationalError struct{ CubridError }

// Unwrap returns the embedded *CubridError, for errors.As.
func (e *OperationalError) Unwrap() error { return &e.CubridError }

// dbmsErrorIndicator is the value a CAS reply puts in place of the result
// code when the database server reported the error (the CAS uses -1).
const dbmsErrorIndicator = -2

// errorKind is the subtype newError returns for a database server error code.
type errorKind uint8

const (
	integrityKind errorKind = iota + 1
	programmingKind
)

// Database server error codes that newError classifies, with their names in
// the CUBRID source (src/base/error_code.h). Only codes reported with the
// database server indicator are classified: the CAS numbers its own errors
// independently.
var serverErrorKinds = map[int32]errorKind{
	-670:  integrityKind,   // ER_BTREE_UNIQUE_FAILED: unique or primary key
	-886:  integrityKind,   // ER_UNIQUE_VIOLATION_WITHKEY
	-922:  integrityKind,   // ER_FK_INVALID: no parent row for the foreign key value
	-924:  integrityKind,   // ER_FK_RESTRICT: a child row restricts the update or delete
	-631:  integrityKind,   // ER_NULL_CONSTRAINT_VIOLATION: NULL into a NOT NULL column
	-225:  integrityKind,   // ER_OBJ_MISSING_NON_NULL_ASSIGN: no value for a NOT NULL column
	-1063: integrityKind,   // ER_SM_ATTR_NOT_NULL: NOT NULL added over existing NULLs
	-493:  programmingKind, // ER_PT_SYNTAX (also reports an unknown table)
	-494:  programmingKind, // ER_PT_SEMANTIC
	-64:   programmingKind, // ER_LC_UNKNOWN_CLASSNAME
	-273:  programmingKind, // ER_SM_NO_INDEX
	-503:  programmingKind, // ER_TR_TRIGGER_NOT_FOUND
	-773:  programmingKind, // ER_QPROC_SERIAL_NOT_FOUND
	-894:  programmingKind, // ER_SP_NOT_EXIST
}

// newError returns the error for a CAS error reply: indicator is the value
// the reply has in place of the result code. The type is chosen from the
// indicator and the error code, never from the message, which the server may
// localize and which can quote user data.
func newError(indicator, code int32, message string) error {
	base := CubridError{Code: int(code), Message: message, Indicator: int(indicator)}
	if indicator == dbmsErrorIndicator {
		switch serverErrorKinds[code] {
		case integrityKind:
			return &IntegrityError{base}
		case programmingKind:
			return &ProgrammingError{base}
		}
	}
	return &base
}
