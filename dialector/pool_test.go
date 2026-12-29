package dialector

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// execReply is what the server answers to one statement.
type execReply struct{ insertID, affected int64 }

func (r execReply) LastInsertId() (int64, error) { return r.insertID, nil }
func (r execReply) RowsAffected() (int64, error) { return r.affected, nil }

// recordingPool stands in for a connection pool. It records each statement and
// answers with the next reply, or with one affected row when none is left.
type recordingPool struct {
	replies []execReply
	failAt  int // the statement that fails, counted from 1
	sent    []string
	args    [][]interface{}
}

func (p *recordingPool) ExecContext(_ context.Context, query string, args ...interface{}) (sql.Result, error) {
	p.sent = append(p.sent, query)
	p.args = append(p.args, args)
	if len(p.sent) == p.failAt {
		return nil, errors.New("refused by the server")
	}
	if len(p.replies) == 0 {
		return execReply{affected: 1}, nil
	}
	reply := p.replies[0]
	p.replies = p.replies[1:]
	return reply, nil
}

func (p *recordingPool) PrepareContext(context.Context, string) (*sql.Stmt, error) { return nil, nil }
func (p *recordingPool) QueryContext(context.Context, string, ...interface{}) (*sql.Rows, error) {
	return nil, nil
}
func (p *recordingPool) QueryRowContext(context.Context, string, ...interface{}) *sql.Row { return nil }

// openPool opens GORM on pool. No default transaction, because the pool has none.
func openPool(t *testing.T, pool *recordingPool, config gorm.Config) *gorm.DB {
	t.Helper()
	config.SkipDefaultTransaction = true
	config.Logger = logger.Default.LogMode(logger.Silent)
	db, err := gorm.Open(&Dialector{conn: pool}, &config)
	if err != nil {
		t.Fatal(err)
	}
	return db
}
