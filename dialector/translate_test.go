package dialector

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	cubrid "github.com/cubrid-lab/cubrid-go"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func integrityError(code int) error {
	return &cubrid.IntegrityError{CubridError: cubrid.CubridError{Code: code, Message: "제약 조건 위반"}}
}

func translate(t *testing.T, err error) error {
	t.Helper()
	var dialector gorm.Dialector = &Dialector{}
	translator, ok := dialector.(gorm.ErrorTranslator)
	if !ok {
		t.Fatal("the dialector does not implement gorm.ErrorTranslator")
	}
	return translator.Translate(err)
}

// The code decides, not the message, which the server may localize. The error
// of the driver stays reachable.
func TestTranslateConstraintErrors(t *testing.T) {
	for code, want := range map[int]error{
		-670: gorm.ErrDuplicatedKey,
		-886: gorm.ErrDuplicatedKey,
		-922: gorm.ErrForeignKeyViolated,
		-924: gorm.ErrForeignKeyViolated,
	} {
		original := integrityError(code)
		for name, err := range map[string]error{
			"plain": original, "wrapped": fmt.Errorf("save: %w", original), "joined": errors.Join(io.EOF, original),
		} {
			got := translate(t, err)
			var driverErr *cubrid.IntegrityError
			if !errors.Is(got, want) || !errors.Is(got, original) || !errors.As(got, &driverErr) || driverErr.Code != code {
				t.Errorf("%d, %s: %v", code, name, got)
			}
			// GORM translates the error of an association save once more when it
			// reaches the outer statement.
			if again := translate(t, got); again.Error() != got.Error() {
				t.Errorf("%d, %s: translated twice: %v", code, name, again)
			}
		}
	}
}

func TestTranslateLeavesOtherErrors(t *testing.T) {
	for name, err := range map[string]error{
		"nil":       nil,
		"no driver": io.EOF,
		"NOT NULL":  integrityError(-631),
		// The broker numbers its own errors, so its -670 is another error.
		"broker error": &cubrid.CubridError{Code: -670, Message: "broker"},
		"syntax error": &cubrid.ProgrammingError{CubridError: cubrid.CubridError{Code: -493}},
	} {
		if got := translate(t, err); got != err {
			t.Errorf("%s: %v became %v", name, err, got)
		}
	}
}

// failingPool answers each write with err.
type failingPool struct {
	recordingPool
	err error
}

func (p *failingPool) ExecContext(context.Context, string, ...interface{}) (sql.Result, error) {
	return nil, p.err
}

// Only gorm.Config.TranslateError turns the translation on.
func TestTranslateErrorOption(t *testing.T) {
	type row struct{ ID int }
	for _, on := range []bool{true, false} {
		db, err := gorm.Open(&Dialector{conn: &failingPool{err: integrityError(-670)}},
			&gorm.Config{TranslateError: on, SkipDefaultTransaction: true, Logger: logger.Discard})
		if err != nil {
			t.Fatal(err)
		}
		err = db.Create(&row{ID: 1}).Error
		if err == nil || errors.Is(err, gorm.ErrDuplicatedKey) != on || !strings.Contains(err.Error(), "[-670]") {
			t.Errorf("TranslateError %v: %v", on, err)
		}
	}
}
