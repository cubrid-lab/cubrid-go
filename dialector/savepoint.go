package dialector

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"time"

	"gorm.io/gorm"
)

var _ gorm.SavePointerDialectorInterface = (*Dialector)(nil)

// savepointName allows only plain identifiers, because the name of a savepoint
// is part of the SQL text and cannot be bound. GORM's own names, such as
// sp1234, match.
var savepointName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// savepointRollbackLimit is how long a rollback to a savepoint may go on after
// the context of the nested transaction has ended, and how long RollbackTo waits
// for a rollback of the whole transaction. It is a variable only so that tests
// can lower it.
var savepointRollbackLimit = 30 * time.Second

// SavePoint creates a savepoint. GORM calls it for a nested transaction.
func (d *Dialector) SavePoint(tx *gorm.DB, name string) error {
	return execSavepoint(tx, "SAVEPOINT ", name)
}

// RollbackTo undoes the work since the savepoint. The transaction stays open.
//
// The end of tx's context is often the reason for the rollback, so it does not
// stop the rollback. If the rollback fails, the work is still in the
// transaction, and GORM drops the error of a nested one. So RollbackTo then
// rolls back the whole transaction, and a later Commit returns an error. That is
// so even if this rollback fails or gets no answer in time; the error then says
// that it is not confirmed.
func (d *Dialector) RollbackTo(tx *gorm.DB, name string) error {
	if err := checkSavepointName(name); err != nil {
		return err
	}
	transaction, inTransaction := tx.Statement.ConnPool.(gorm.TxCommitter)
	if noPool := isNilPool(tx.Statement.ConnPool); noPool || !inTransaction {
		// Without a transaction, the error in tx can be the one of Begin.
		if tx.Error != nil {
			return tx.Error
		}
		if noPool {
			return gorm.ErrInvalidTransaction
		}
	}
	ctx, cancel := outlive(tx.Statement.Context, savepointRollbackLimit)
	defer cancel()
	session := tx.WithContext(ctx)
	session.Error = nil // GORM sends nothing for a handle that has an error
	err := execSavepoint(session, "ROLLBACK TO SAVEPOINT ", name)
	if err == nil || !inTransaction || errors.Is(err, sql.ErrTxDone) {
		return err // after sql.ErrTxDone, there is nothing left to roll back
	}
	if rollbackErr := rollbackWithin(transaction, savepointRollbackLimit); rollbackErr != nil {
		return fmt.Errorf("cubrid: cannot roll back to savepoint %s: %w; the rollback of the whole transaction is not confirmed: %w", name, err, rollbackErr)
	}
	return fmt.Errorf("cubrid: cannot roll back to savepoint %s, so the whole transaction is rolled back: %w", name, err)
}

// rollbackWithin rolls back transaction and waits up to limit for the result.
// Rollback takes no context, so it cannot be stopped: without an answer, it goes
// on in its goroutine and holds the connection until the driver returns.
// database/sql marks the transaction as ended before it calls the driver, so a
// Commit on a *sql.Tx is refused in the meantime; a pool of the application must do that itself.
func rollbackWithin(transaction gorm.TxCommitter, limit time.Duration) error {
	result := make(chan error, 1) // with room for a result that nobody waits for
	go func() { result <- transaction.Rollback() }()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case err := <-result:
		return err
	case <-timer.C:
		return fmt.Errorf("no answer within %v", limit)
	}
}

// isNilPool reports whether pool is what a failed Begin leaves in a handle: nil
// or a nil *sql.Tx, with PrepareStmt inside one or more PreparedStmtTX.
func isNilPool(pool gorm.ConnPool) bool {
	for {
		prepared, ok := pool.(*gorm.PreparedStmtTX)
		if !ok || prepared == nil {
			break
		}
		pool = prepared.Tx
	}
	value := reflect.ValueOf(pool)
	return !value.IsValid() || value.Kind() == reflect.Ptr && value.IsNil()
}

// outlive returns a context with the values of parent that ends limit after
// parent has ended.
func outlive(parent context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	stop := context.AfterFunc(parent, func() {
		timer := time.NewTimer(limit)
		defer timer.Stop()
		select {
		case <-timer.C:
			cancel()
		case <-ctx.Done():
		}
	})
	return ctx, func() { stop(); cancel() }
}

func execSavepoint(tx *gorm.DB, command, name string) error {
	if err := checkSavepointName(name); err != nil {
		return err
	}
	return tx.Exec(command + name).Error
}

func checkSavepointName(name string) error {
	if !savepointName.MatchString(name) {
		return fmt.Errorf("cubrid: invalid savepoint name %q: use letters, digits and underscores", name)
	}
	return nil
}
