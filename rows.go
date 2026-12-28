package cubrid

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"time"
)

// rows implements driver.Rows and iterates over a CUBRID result set.
//
// closeHandle controls whether Close() sends FC=6 (CloseReqHandle).
// When rows are returned by stmt.Query(), closeHandle is false because
// the handle belongs to the stmt and will be closed by stmt.Close(), or by
// these rows if the stmt was closed while they could still fetch (see stmt).
// When rows are the sole owner of a handle (e.g. from a one-shot execSQL),
// closeHandle should be true.
type rows struct {
	// tracked marks rows counted in conn.openRows.
	tracked      bool
	conn         *conn
	queryHandle  int
	columns      []ColumnMetaData
	query        string // the statement's SQL; see ColumnTypeNullable
	stmtType     int
	totalCount   int
	fetchedCount int
	bufferedRows [][]interface{}
	bufferOffset int
	exhausted    bool
	fetchSize    int
	closed       bool
	closeHandle  bool // whether Close() should send FC=6
	// generation is the physical-session generation of queryHandle; the
	// server cursor exists only on that session.
	generation uint64
	// stmt is the prepared statement whose handle these rows fetch with,
	// while they may still FETCH. It is counted in stmt.openRows and cleared
	// by detachStmt.
	stmt *stmt
	// ctx is the context the query ran with. database/sql keeps watching it
	// for the life of the rows, so each FETCH honors it too.
	ctx context.Context
}

// Columns returns the column names.
func (r *rows) Columns() []string {
	names := make([]string, len(r.columns))
	for i, col := range r.columns {
		names[i] = col.Name
	}
	return names
}

// Close marks the rows as exhausted.
// FC=6 (CloseReqHandle) is only sent when closeHandle is true — that is,
// when this rows value is the sole owner of the server-side handle.
// Normally the handle is owned by the parent stmt and closed by stmt.Close().
//
// If the rows were the last ones fetching with a stmt that has been closed
// meanwhile, Close sends that stmt's deferred CLOSE_REQ.
//
// If the caller stops before the last row of a query with several statements,
// Close also commits the text, and returns the error if that fails; see
// conn.queryTextLocked.
func (r *rows) Close() error {
	if r.closed {
		return nil
	}
	r.closed = true
	if r.tracked {
		r.conn.openRows.Add(-1)
	}
	if r.stmt != nil {
		r.detachStmt()
	}
	// CLOSE_REQ may reconnect; hold the conn mutex like every other request
	// path, so the request and its reply are not split by another request on
	// this connection and a reconnect cannot replace the socket under one.
	r.conn.mu.Lock()
	defer r.conn.mu.Unlock()
	if r.closeHandle && r.queryHandle > 0 {
		r.conn.closeQueryHandle(r.queryHandle, r.generation)
		r.queryHandle = 0
	}
	return r.conn.commitTextIfReadLocked(0)
}

// detachStmt stops counting these rows as a user of their stmt's handle,
// once they are closed or will not FETCH again. If the stmt was closed and
// these were its last such rows, it releases the stmt's handle; a handle
// from an earlier physical session is dropped without sending anything.
func (r *rows) detachStmt() {
	r.conn.mu.Lock()
	defer r.conn.mu.Unlock()
	s := r.stmt
	r.stmt = nil
	s.openRows--
	if s.closed && s.openRows == 0 {
		s.releaseHandleLocked()
	}
}

// Next advances to the next row, fetching more from the server when needed.
//
// After an error other than io.EOF, database/sql closes the rows itself and
// drops the error of Close. So if that Close would commit a query with several
// statements (see conn.queryTextLocked), Next does it and returns both errors.
func (r *rows) Next(dest []driver.Value) error {
	err := r.next(dest)
	if err == nil || err == io.EOF || !r.commitsOnClose() {
		return err
	}
	if closeErr := r.Close(); closeErr != nil {
		return errors.Join(err, closeErr)
	}
	return err
}

// commitsOnClose reports whether Close would send a COMMIT; see
// conn.commitTextIfReadLocked.
func (r *rows) commitsOnClose() bool {
	c := r.conn
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.textUncommitted && c.autoCommit && c.openRows.Load() <= 1
}

func (r *rows) next(dest []driver.Value) error {
	if r.closed {
		return io.EOF
	}

	// Serve from the local buffer first.
	if r.bufferOffset < len(r.bufferedRows) {
		return r.fillDest(dest, r.bufferedRows[r.bufferOffset])
	}

	// Buffer exhausted; fetch more rows from the server if available.
	if r.exhausted {
		if returnsCallValue(r.stmtType) && r.fetchedCount < r.totalCount {
			// The server announced a value that can no longer be read. An
			// empty result would pass for a CALL without a value.
			return errCallValueClosed
		}
		return io.EOF
	}

	res, err := r.fetch()
	if errors.Is(err, errStaleHandle) {
		// The connection reconnected since this result set was opened, so
		// its server cursor is gone. Nothing was sent; the rows already
		// returned cannot be retried, so report it instead of ErrBadConn.
		return &OperationalError{CubridError{Code: -1, Message: "result set was " +
			"opened on an earlier physical session; its server cursor no longer exists"}}
	}
	if err != nil {
		return err
	}

	if res.TupleCount == 0 {
		r.markExhausted()
		return io.EOF
	}

	r.bufferedRows = res.Rows
	r.bufferOffset = 0
	r.fetchedCount += res.TupleCount

	if r.fetchedCount >= r.totalCount {
		r.markExhausted()
	}

	return r.fillDest(dest, r.bufferedRows[r.bufferOffset])
}

// markExhausted records that every row has been fetched. The rows will not
// FETCH again, so they no longer need their stmt's handle.
func (r *rows) markExhausted() {
	r.exhausted = true
	if r.stmt != nil {
		r.detachStmt()
	}
}

// fetch sends FETCH for the next block of rows and parses the reply. It
// holds the conn mutex, as every other request path does: FETCH may reconnect,
// which replaces the socket, the CAS_INFO and the session generation, and
// another request must not be sent before this reply has been read. A
// malformed reply retires the connection under the same lock.
//
// Rows.Next has no context, but database/sql closes the rows when the
// query's context ends, and it cannot do so while Next waits. So FETCH is
// bounded by the query's context: if it has already ended, nothing is sent;
// if it ends while the reply is outstanding, fetch returns its error. FETCH
// is also bounded by the DSN readTimeout (when set), so rows from a query
// without a deadline cannot wait forever on a CAS that stopped answering. Either way the reply may still arrive, so roundTrip retires the connection.
func (r *rows) fetch() (*FetchResult, error) {
	c := r.conn
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx := r.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx := ctx
	if c.readTimeout > 0 {
		var cancel context.CancelFunc
		reqCtx, cancel = context.WithTimeout(ctx, c.readTimeout)
		defer cancel()
	}
	// readTimeoutErr reports that the readTimeout, not the query's context,
	// ended the FETCH. It stays an *OperationalError: callers (and code
	// written before this bound existed) assert err.(*OperationalError),
	// which a fmt.Errorf wrapper would no longer match.
	readTimeoutErr := func(err error) error {
		var oe *OperationalError
		if errors.As(err, &oe) {
			return &OperationalError{CubridError{Code: oe.Code, Indicator: oe.Indicator,
				Message: fmt.Sprintf("no FETCH reply within the DSN readTimeout (%v): %s", c.readTimeout, oe.Message)}}
		}
		return &OperationalError{CubridError{Code: -1,
			Message: fmt.Sprintf("no FETCH reply within the DSN readTimeout (%v): %v", c.readTimeout, err)}}
	}
	if err := c.applyContextDeadline(reqCtx); err != nil {
		// A readTimeout so short that it expired before anything was sent is
		// still a readTimeout expiry, whatever the query's context says.
		if ctx.Err() == nil && reqCtx.Err() != nil {
			return nil, readTimeoutErr(err)
		}
		return nil, err
	}
	defer c.endRequest()
	stopWatch := c.watchContextCancel(reqCtx)
	defer stopWatch()

	fetchReq := WriteFetch(r.queryHandle, r.fetchedCount, r.fetchSize, c.casInfo)
	resp, err := c.sendAndRecvHandle(r.generation, fetchReq)
	if err != nil {
		// The socket deadline can fire just before the context reports
		// that its deadline has passed, so check the time as well.
		ended := func(ctx context.Context) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if d, ok := ctx.Deadline(); ok && !time.Now().Before(d) {
				return context.DeadlineExceeded
			}
			return nil
		}
		if ctxErr := ended(ctx); ctxErr != nil {
			return nil, ctxErr
		}
		if ended(reqCtx) != nil {
			return nil, readTimeoutErr(err)
		}
		return nil, err
	}
	res, err := ParseFetch(resp, r.columns, r.stmtType)
	if err != nil {
		return nil, c.replyErr(err)
	}
	if res.TupleCount == 0 || r.fetchedCount+res.TupleCount >= r.totalCount {
		// These were the last rows, which nothing on the server serves any more.
		if err := c.commitTextIfReadLocked(1); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// fillDest copies one server row into the dest slice and advances the offset.
func (r *rows) fillDest(dest []driver.Value, row []interface{}) error {
	r.bufferOffset++
	for i, v := range row {
		if i >= len(dest) {
			break
		}
		if v == nil {
			dest[i] = nil
			continue
		}
		// driver.Value accepts: nil, int64, float64, bool, []byte, string, time.Time
		switch val := v.(type) {
		case int64:
			dest[i] = val
		case float64:
			dest[i] = val
		case bool:
			dest[i] = val
		case string:
			dest[i] = val
		case []byte:
			dest[i] = val
		case undecodableValue:
			// As below: only this row is affected.
			return fmt.Errorf("cubrid: column %q: %s", r.columns[i].Name, string(val))
		case unsupportedValue:
			// The row is consumed; the connection stays usable.
			return fmt.Errorf("cubrid: column %q: %s values are not supported yet", r.columns[i].Name, string(val))
		default:
			// Use fmt to produce a string representation for unsupported types.
			dest[i] = v
		}
	}
	return nil
}

// ColumnTypeDatabaseTypeName returns the CUBRID type name for column i.
func (r *rows) ColumnTypeDatabaseTypeName(i int) string {
	if i < 0 || i >= len(r.columns) {
		return ""
	}
	return typeName(r.columns[i].ColumnType)
}

// typeName returns the CUBRID name of a CAS column type.
func typeName(colType int) string {
	switch colType {
	case TypeChar:
		return "CHAR"
	case TypeString:
		return "VARCHAR"
	case TypeNChar:
		return "NCHAR"
	case TypeVarNChar:
		return "NVARCHAR"
	case TypeShort:
		return "SMALLINT"
	case TypeInt:
		return "INTEGER"
	case TypeBigInt:
		return "BIGINT"
	case TypeFloat:
		return "FLOAT"
	case TypeDouble:
		return "DOUBLE"
	case TypeMonetary:
		return "MONETARY"
	case TypeNumeric:
		return "NUMERIC"
	case TypeDate:
		return "DATE"
	case TypeTime:
		return "TIME"
	case TypeTimestamp:
		return "TIMESTAMP"
	case TypeDatetime:
		return "DATETIME"
	case TypeTimestampTZ:
		return "TIMESTAMPTZ"
	case TypeTimestampLTZ:
		return "TIMESTAMPLTZ"
	case TypeDatetimeTZ:
		return "DATETIMETZ"
	case TypeDatetimeLTZ:
		return "DATETIMELTZ"
	case TypeBit:
		return "BIT"
	case TypeVarBit:
		return "BIT VARYING"
	case TypeBlob:
		return "BLOB"
	case TypeClob:
		return "CLOB"
	case TypeEnum:
		return "ENUM"
	case TypeSet:
		return "SET"
	case TypeMultiset:
		return "MULTISET"
	case TypeSequence:
		return "SEQUENCE"
	case TypeNull:
		return "NULL"
	default:
		return "UNKNOWN"
	}
}

// undecodableValue stands for a row value the driver must not hand to the
// caller as data. rows.Next reports the reason as an error.
type undecodableValue string
