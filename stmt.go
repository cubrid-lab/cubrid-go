package cubrid

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"time"
)

var _ driver.StmtExecContext = (*stmt)(nil)
var _ driver.StmtQueryContext = (*stmt)(nil)

// stmt is a server-side prepared statement obtained via conn.Prepare().
// It holds the query handle returned by FC=2 (PREPARE) and reuses it across
// Exec and Query calls via FC=3 (EXECUTE), with the arguments bound as typed
// values next to the SQL, so the statement is compiled once.
type stmt struct {
	conn        *conn
	query       string // original SQL (kept for Explain / debugging)
	queryHandle int    // server-side handle from FC=2
	stmtType    int    // statement type (SELECT, INSERT, …)
	bindCount   int    // number of ? placeholders
	columns     []ColumnMetaData
	closed      bool
	// generation is the conn's physical-session generation at PREPARE. The
	// handle is valid only on that session; see conn.sendAndRecvHandle.
	generation uint64
	// openRows counts the rows from Query that may still FETCH with
	// queryHandle. While it is positive, Close defers CLOSE_REQ to the last
	// of those rows to close, and Exec and Query do not EXECUTE queryHandle
	// again, because the CAS would replace the cursor those rows fetch from
	// with the new result; they give the new execution its own handle
	// instead (#86): PREPARE_AND_EXECUTE without arguments, or PREPARE and
	// EXECUTE with them. closed, queryHandle, generation, stmtType,
	// bindCount, columns and openRows are guarded by conn.mu.
	openRows int
	// settings is conn.settings at PREPARE, and escapes is how the server read
	// the backslashes in query then, if known; see conn.readsEscapesLocked.
	settings uint64
	escapes  escapeMode
}

// Close releases the server-side prepared-statement handle (FC=6). A handle
// from an earlier physical session is dropped without sending CLOSE_REQ.
//
// database/sql closes a statement prepared on a Tx or a *sql.Conn at once,
// even while rows from it are open, and those rows fetch with the
// statement's handle. Releasing it then would let the CAS hand the same
// number to the next PREPARE, and the rows would fetch that statement's
// result. So while such rows are open, Close only marks the statement
// closed, and the last of them to close releases the handle, as database/sql
// does itself for a statement prepared on a *sql.DB.
func (s *stmt) Close() error {
	s.conn.mu.Lock()
	defer s.conn.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if s.openRows == 0 {
		s.releaseHandleLocked()
	}
	return nil
}

// releaseHandleLocked sends CLOSE_REQ for the statement's handle, or drops a
// handle from an earlier session. The caller holds conn.mu.
func (s *stmt) releaseHandleLocked() {
	if s.queryHandle > 0 {
		s.conn.closeQueryHandle(s.queryHandle, s.generation)
		s.queryHandle = 0
	}
}

// NumInput returns the number of ? placeholders the server found during Prepare.
// database/sql uses this to validate argument counts before calling Exec/Query.
func (s *stmt) NumInput() int {
	s.conn.mu.Lock()
	defer s.conn.mu.Unlock()
	return s.bindCount
}

// Exec executes the statement with the given arguments, bound as typed
// values on the prepared handle (EXECUTE, FC=3); the SQL is never rewritten.
func (s *stmt) Exec(args []driver.Value) (driver.Result, error) {
	s.conn.mu.Lock()
	defer s.conn.mu.Unlock()

	if s.closed || s.conn.closed {
		return nil, driver.ErrBadConn
	}
	return s.execLocked(context.Background(), args)
}

// ExecContext implements driver.StmtExecContext. It is Exec bounded by ctx:
// canceling ctx, or reaching its deadline, while a reply is outstanding
// returns ctx's error, and the interrupted connection is retired (IsValid
// reports false), as for conn.ExecContext.
func (s *stmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	s.conn.mu.Lock()
	defer s.conn.mu.Unlock()

	if s.closed || s.conn.closed {
		return nil, driver.ErrBadConn
	}
	c := s.conn
	if err := c.applyContextDeadline(ctx); err != nil {
		return nil, err
	}
	defer c.endRequest()
	stopWatch := c.watchContextCancel(ctx)
	defer stopWatch()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	values, err := namedValuesToValues(args)
	if err != nil {
		return nil, err
	}
	return s.execLocked(ctx, values)
}

// execLocked runs Exec. The caller holds conn.mu. If the main request fails
// while ctx is done, it returns ctx's error; once the reply has arrived, the
// request completed and its result is returned even if ctx ended meanwhile,
// and a handle opened for this execution alone is still closed.
func (s *stmt) execLocked(ctx context.Context, args []driver.Value) (driver.Result, error) {
	var resultInfos []ResultInfo
	var session uint64 // on which the statement ran
	var prepared *stmt // s, if its own handle ran

	switch {
	case s.openRows > 0 && len(args) == 0:
		// Rows still fetch with the prepared handle, and executing it
		// again would replace their server cursor (see openRows), so this
		// execution gets its own handle from PREPARE_AND_EXECUTE.
		paeRes, err := s.conn.execSQL(s.query)
		if err != nil {
			return nil, ctxErrOr(ctx, err)
		}
		session = s.conn.generation
		if paeRes.QueryHandle > 0 {
			s.conn.closeQueryHandle(paeRes.QueryHandle, session)
		}
		resultInfos = paeRes.ResultInfos
	case s.openRows > 0:
		// As above, but PREPARE_AND_EXECUTE cannot carry bound values, so
		// the statement is prepared again as a handle of its own.
		h, res, err := s.conn.prepareAndExecuteBoundLocked(s.query, args)
		if err != nil {
			return nil, ctxErrOr(ctx, err)
		}
		session = h.generation
		s.conn.closeQueryHandle(h.handle, session)
		resultInfos = res.ResultInfos
	default:
		res, err := s.executeLocked(args)
		if err != nil {
			return nil, ctxErrOr(ctx, err)
		}
		session, prepared = s.generation, s
		resultInfos = res.ResultInfos
	}

	return s.conn.execResultLocked(session, s.query, args, s.stmtType, resultInfos, prepared)
}

// ctxErrOr returns ctx's error if ctx is done, else err: a request that
// failed while ctx was ending reports the cancellation or deadline. An error
// that says the statement already ran is kept; it wraps ctx's error itself.
func ctxErrOr(ctx context.Context, err error) error {
	var ran *afterRunError
	if errors.As(err, &ran) {
		return err
	}
	if ctxErr := endedErr(ctx); ctxErr != nil {
		return ctxErr
	}
	return err
}

// endedErr returns ctx's error if ctx is done or its deadline has passed. The
// socket has the same deadline as ctx and can report it first, a moment before
// ctx does, so the time is checked as well.
func endedErr(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d, ok := ctx.Deadline(); ok && !time.Now().Before(d) {
		return context.DeadlineExceeded
	}
	return nil
}

// checkArgCount rejects an argument count that differs from the statement's
// placeholder count before anything is sent. database/sql checks NumInput
// itself; this covers callers that use the driver.Stmt directly.
func checkArgCount(want, got int) error {
	if want != got {
		return &ProgrammingError{CubridError{Code: -1,
			Message: fmt.Sprintf("statement has %d parameter placeholders but %d arguments were given", want, got)}}
	}
	return nil
}

// executeLocked runs the statement's prepared handle with args bound
// (EXECUTE, FC=3) and returns the parsed reply. The caller holds conn.mu and
// has checked that no rows fetch with the handle (openRows == 0).
//
// The arguments are encoded, and their count checked, before anything is
// sent. Two kinds of stale handle are handled, and only where the statement
// is known not to have run:
//
//   - The handle belongs to an earlier physical session: the connection
//     reconnected since PREPARE. This is detected before EXECUTE is sent
//     (errStaleHandle), so the old handle number, which may name another
//     statement on the new session, is never sent, and driver.ErrBadConn
//     lets database/sql prepare the statement again on a connection.
//   - The CAS answers CAS_ER_STMT_POOLING: its plan for the handle is no
//     longer valid (the table was altered or recreated, or an earlier
//     execution failed to convert a bound value). The CAS reports this before
//     or instead of running the statement (cas_execute.c ux_execute and
//     set_host_variables), so the statement is prepared again on this session
//     and executed once more, as the official JDBC driver does on this error.
//
// Any other failure is returned as is and never repeated. If preparing again
// failed (for example because the table was dropped), the statement has no
// handle, and the next execution prepares it before anything else.
func (s *stmt) executeLocked(args []driver.Value) (*ExecuteResult, error) {
	binds, err := encodeBindArgs(args)
	if err != nil {
		return nil, err
	}
	if s.queryHandle == 0 {
		if err := s.reprepareLocked(); err != nil {
			return nil, err
		}
	}
	if err := checkArgCount(s.bindCount, len(args)); err != nil {
		return nil, err
	}
	for retried := false; ; retried = true {
		req := writeExecute(s.queryHandle, s.stmtType, binds, s.conn.autoCommit, s.conn.casInfo)
		resp, err := s.conn.sendAndRecvHandle(s.generation, req)
		if errors.Is(err, errStaleHandle) {
			return nil, s.conn.staleStatementErr()
		}
		if err != nil {
			return nil, err
		}
		if isStmtPoolingReply(resp) && !retried {
			if err := s.reprepareLocked(); err != nil {
				return nil, err
			}
			if err := checkArgCount(s.bindCount, len(args)); err != nil {
				return nil, err
			}
			continue
		}
		res, err := ParseExecute(resp, s.columns, s.stmtType, s.conn.protoVer)
		if err != nil {
			s.conn.forgetSettings()
			return nil, s.conn.replyErr(err)
		}
		s.conn.forgetSettingsAfter(res.ResultInfos)
		if res.Columns != nil {
			// Later fetches and executions use what the server just described.
			s.columns, s.stmtType = res.Columns, res.StatementType
		}
		if err := s.conn.finishCallResult(s.queryHandle, s.columns, s.stmtType, res); err != nil {
			return nil, err
		}
		return res, nil
	}
}

// reprepareLocked releases the statement's handle and prepares its SQL
// again as a new one. The caller holds conn.mu, and no rows fetch with the
// old handle.
func (s *stmt) reprepareLocked() error {
	if s.queryHandle > 0 {
		s.conn.closeQueryHandle(s.queryHandle, s.generation)
		s.queryHandle = 0
	}
	// A statement belongs to the session that prepared it. PREPARE is sent
	// through the generation-checked path, which reconnects if needed and
	// compares the session just before sending, so a statement left without a
	// handle (for example by an earlier failed re-prepare) cannot silently
	// adopt a session that replaced its own, whenever the replacement happens.
	// It is reported as lost, like any other statement from an earlier session.
	req := WritePrepare(s.query, s.conn.autoCommit, s.conn.casInfo)
	resp, err := s.conn.sendAndRecvHandle(s.generation, req)
	if err != nil {
		if errors.Is(err, errStaleHandle) {
			return s.conn.staleStatementErr()
		}
		return err
	}
	res, err := ParsePrepare(resp)
	if err != nil {
		return s.conn.replyErr(err)
	}
	s.queryHandle = res.QueryHandle
	s.generation = s.conn.generation
	s.stmtType = res.StatementType
	s.bindCount = res.BindCount
	s.columns = res.Columns
	s.settings, s.escapes = s.conn.settings, escapesUnread
	return nil
}

// boundHandle is a query handle prepared for one execution and owned by the
// caller, which must release it (conn.closeQueryHandle) or hand it to rows.
type boundHandle struct {
	handle     int
	generation uint64
	prepared   *PrepareResult
}

// prepareAndExecuteBoundLocked prepares query as a new handle and executes
// it with args bound (PREPARE, then EXECUTE). PREPARE_AND_EXECUTE (FC=41)
// cannot be used: the CAS hands its EXECUTE part a fixed argument count, so
// bound values are rejected (CAS_ER_NUM_BIND; see
// TestBindWireProbeIntegration). The arguments are encoded before anything
// is sent, and their count is checked against the placeholders the server
// reports before EXECUTE. If the connection reconnects between PREPARE and
// EXECUTE, the handle died with its session and nothing was executed, so
// driver.ErrBadConn is safe. If EXECUTE fails, the handle is released here;
// on success the caller owns it. The caller holds c.mu.
//
// A stale-plan error (CAS_ER_STMT_POOLING) from this EXECUTE is returned, not
// retried: the handle was prepared a moment ago, and only the statement's own
// reused handle is re-prepared (see executeLocked).
func (c *conn) prepareAndExecuteBoundLocked(query string, args []driver.Value) (boundHandle, *ExecuteResult, error) {
	binds, err := encodeBindArgs(args)
	if err != nil {
		return boundHandle{}, nil, err
	}
	pr, err := c.sendPrepareLocked(query)
	if err != nil {
		return boundHandle{}, nil, err
	}
	h := boundHandle{handle: pr.QueryHandle, generation: c.generation, prepared: pr}
	if err := checkArgCount(pr.BindCount, len(args)); err != nil {
		c.closeQueryHandle(h.handle, h.generation)
		return boundHandle{}, nil, err
	}
	req := writeExecute(h.handle, pr.StatementType, binds, c.autoCommit, c.casInfo)
	resp, err := c.sendAndRecvHandle(h.generation, req)
	if errors.Is(err, errStaleHandle) {
		return boundHandle{}, nil, c.staleStatementErr()
	}
	if err != nil {
		// The request was rejected before sending (for example it exceeds the
		// CAS size limit) or the exchange failed. Release the temporary handle
		// so repeated calls cannot pile up handles on a session that is still
		// usable. This is best effort: a handle from a lost session is ignored.
		c.closeQueryHandle(h.handle, h.generation)
		return boundHandle{}, nil, err
	}
	res, err := ParseExecute(resp, pr.Columns, pr.StatementType, c.protoVer)
	if err != nil {
		// Retire the session first when the reply was malformed: the release
		// below is then skipped, so a CAS that stopped answering cannot hold
		// the connection lock waiting for the CLOSE_REQ reply.
		err = c.replyErr(err)
		c.forgetSettings()
		c.closeQueryHandle(h.handle, h.generation)
		return boundHandle{}, nil, err
	}
	c.forgetSettingsAfter(res.ResultInfos)
	columns, stmtType := pr.Columns, pr.StatementType
	if res.Columns != nil {
		columns, stmtType = res.Columns, res.StatementType
	}
	if err := c.finishCallResult(h.handle, columns, stmtType, res); err != nil {
		c.closeCallHandle(h.handle)
		return boundHandle{}, nil, err
	}
	return h, res, nil
}

// finishCallResult runs finishCall for an EXECUTE reply and adds the fetched
// rows to it. It does nothing for other statements. The caller holds c.mu.
func (c *conn) finishCallResult(qh int, columns []ColumnMetaData, stmtType int, res *ExecuteResult) error {
	if !returnsCallValue(stmtType) {
		return nil
	}
	value, err := c.finishCall(qh, columns, stmtType, res.ResultInfos, res.TotalTupleCount, len(res.Rows))
	if err != nil {
		return err
	}
	res.Rows = append(res.Rows, value...)
	res.TupleCount = len(res.Rows)
	return nil
}

// queryBoundLocked runs a direct query with arguments (conn.QueryContext):
// the SQL is prepared as a handle of its own and executed with the
// arguments bound, never interpolated. The returned rows own the handle and
// release it on Close. If the request fails while ctx is done, it returns
// ctx's error. The caller holds c.mu.
func (c *conn) queryBoundLocked(ctx context.Context, query string, args []driver.Value) (driver.Rows, error) {
	h, res, err := c.prepareAndExecuteBoundLocked(query, args)
	if err != nil {
		return nil, ctxErrOr(ctx, err)
	}
	columns, stmtType := h.prepared.Columns, h.prepared.StatementType
	if res.Columns != nil {
		columns, stmtType = res.Columns, res.StatementType
	}
	return c.track(&rows{
		conn:         c,
		ctx:          ctx,
		generation:   h.generation,
		queryHandle:  h.handle,
		columns:      columns,
		query:        query,
		stmtType:     stmtType,
		totalCount:   res.TotalTupleCount,
		fetchedCount: len(res.Rows),
		bufferedRows: res.Rows,
		exhausted:    res.TupleCount == 0 || len(res.Rows) >= res.TotalTupleCount,
		fetchSize:    defaultFetchSize,
		closeHandle:  true,
	}), nil
}

// execBoundLocked runs a direct execution with arguments
// (conn.ExecContext): the SQL is prepared as a handle of its own, executed
// with the arguments bound, never interpolated, and the handle is released
// afterwards. Once the EXECUTE reply has arrived, the result is returned even
// if ctx ended meanwhile. The caller holds c.mu.
func (c *conn) execBoundLocked(ctx context.Context, query string, args []driver.Value) (driver.Result, error) {
	h, res, err := c.prepareAndExecuteBoundLocked(query, args)
	if err != nil {
		return nil, ctxErrOr(ctx, err)
	}
	result, err := c.execResultLocked(h.generation, query, args, h.prepared.StatementType, res.ResultInfos, nil)
	if err == nil {
		c.closeQueryHandle(h.handle, h.generation)
	}
	return result, err
}

// sendPrepareLocked sends PREPARE (FC=2) for query and returns the new
// handle's details. The handle belongs to the session current when the call
// returns, c.generation. PREPARE only compiles the statement; nothing is
// executed. A text with several statements is refused before anything is sent,
// because EXECUTE would run only the first; see severalStatementsError. The
// caller holds c.mu.
func (c *conn) sendPrepareLocked(query string) (*PrepareResult, error) {
	if holdsSeveralStatements(query) {
		return nil, severalStatementsError()
	}
	req := WritePrepare(query, c.autoCommit, c.casInfo)
	resp, err := c.sendAndRecv(req)
	if err != nil {
		return nil, err
	}
	res, err := ParsePrepare(resp)
	if err != nil {
		return nil, c.replyErr(err)
	}
	return res, nil
}

// Query executes the statement with the given arguments, bound as typed
// values on the prepared handle (EXECUTE, FC=3), and returns the result rows.
func (s *stmt) Query(args []driver.Value) (driver.Rows, error) {
	s.conn.mu.Lock()
	defer s.conn.mu.Unlock()

	if s.closed || s.conn.closed {
		return nil, driver.ErrBadConn
	}
	return s.queryLocked(context.Background(), args)
}

// QueryContext implements driver.StmtQueryContext. It is Query bounded by
// ctx: canceling ctx, or reaching its deadline, while the reply is
// outstanding returns ctx's error, and the interrupted connection is retired
// (IsValid reports false), as for conn.QueryContext. Fetching further rows
// from the returned rows honors ctx as well (see rows.fetch).
func (s *stmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	s.conn.mu.Lock()
	defer s.conn.mu.Unlock()

	if s.closed || s.conn.closed {
		return nil, driver.ErrBadConn
	}
	c := s.conn
	if err := c.applyContextDeadline(ctx); err != nil {
		return nil, err
	}
	defer c.endRequest()
	stopWatch := c.watchContextCancel(ctx)
	defer stopWatch()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	values, err := namedValuesToValues(args)
	if err != nil {
		return nil, err
	}
	return s.queryLocked(ctx, values)
}

// queryLocked runs Query. The caller holds conn.mu. If the request fails
// while ctx is done, it returns ctx's error; once the reply has arrived, the
// rows are returned even if ctx ended meanwhile.
func (s *stmt) queryLocked(ctx context.Context, args []driver.Value) (driver.Rows, error) {
	var totalCount, tupleCount int
	var fetchedRows [][]interface{}
	var columns []ColumnMetaData
	var qh int
	var gen uint64
	var ownsHandle bool

	switch {
	case s.openRows > 0 && len(args) == 0:
		// Earlier rows still fetch with the prepared handle (see
		// openRows): PREPARE_AND_EXECUTE gives these rows their own.
		paeRes, err := s.conn.queryTextLocked(s.query)
		if err != nil {
			return nil, ctxErrOr(ctx, err)
		}
		totalCount = paeRes.TotalTupleCount
		tupleCount = paeRes.TupleCount
		fetchedRows = paeRes.Rows
		columns = paeRes.Columns
		qh = paeRes.QueryHandle
		gen = s.conn.generation
		ownsHandle = true
	case s.openRows > 0:
		// As above, with bound values: a handle prepared for these rows.
		h, res, err := s.conn.prepareAndExecuteBoundLocked(s.query, args)
		if err != nil {
			return nil, ctxErrOr(ctx, err)
		}
		totalCount = res.TotalTupleCount
		tupleCount = res.TupleCount
		fetchedRows = res.Rows
		columns = h.prepared.Columns
		if res.Columns != nil {
			columns = res.Columns
		}
		qh = h.handle
		gen = h.generation
		ownsHandle = true
	default:
		res, err := s.executeLocked(args)
		if err != nil {
			return nil, ctxErrOr(ctx, err)
		}
		totalCount = res.TotalTupleCount
		tupleCount = res.TupleCount
		fetchedRows = res.Rows
		columns = s.columns
		qh = s.queryHandle
		gen = s.generation
		ownsHandle = false
	}

	r := s.conn.track(&rows{
		conn:         s.conn,
		ctx:          ctx,
		generation:   gen,
		queryHandle:  qh,
		columns:      columns,
		query:        s.query,
		stmtType:     s.stmtType,
		totalCount:   totalCount,
		fetchedCount: len(fetchedRows),
		bufferedRows: fetchedRows,
		bufferOffset: 0,
		exhausted:    tupleCount == 0 || len(fetchedRows) >= totalCount,
		fetchSize:    defaultFetchSize,
		closeHandle:  ownsHandle,
	})
	if !ownsHandle && !r.exhausted {
		// The rows will FETCH with the statement's handle; keep it until
		// they no longer need it (see Close).
		r.stmt = s
		s.openRows++
	}

	return r, nil
}

// result implements driver.Result. lastInsertIDErr is set when the
// LAST_INSERT_ID() lookup after an INSERT failed; the INSERT itself ran, so
// Exec succeeds and only LastInsertId reports the error.
type result struct {
	lastInsertID    int64
	lastInsertIDErr error
	rowsAffected    int64
}

func (r *result) LastInsertId() (int64, error) { return r.lastInsertID, r.lastInsertIDErr }
func (r *result) RowsAffected() (int64, error) { return r.rowsAffected, nil }
