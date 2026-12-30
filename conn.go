package cubrid

import (
	"context"
	"crypto/tls"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const defaultFetchSize = 100

// conn is a single TCP connection, plain or with TLS, to the CUBRID CAS broker.
// It implements driver.Conn, driver.Pinger, driver.Validator,
// driver.SessionResetter, driver.ConnBeginTx, driver.ConnPrepareContext,
// driver.QueryerContext and driver.ExecerContext.
type conn struct {
	mu       sync.Mutex
	socket   net.Conn
	host     string
	port     int
	database string
	user     string
	password string
	timeout  time.Duration
	// readTimeout bounds the reply to FETCH, Commit and Rollback, which take
	// no context; 0 means no bound. See the DSN parameter readTimeout.
	readTimeout time.Duration
	// tlsConfig is not nil when the connection must use TLS. connect then
	// sends the password only over a verified TLS connection.
	tlsConfig  *tls.Config
	casInfo    [SizeCASInfo]byte
	protoVer   int
	autoCommit bool
	// defaultAutoCommit is the autocommit mode configured by the DSN. It is
	// restored when a transaction ends.
	defaultAutoCommit bool
	closed            bool
	// reqCtx and reqDeadline hold the context and deadline of the running
	// context-aware call (QueryContext, ExecContext, PrepareContext,
	// stmt.ExecContext/QueryContext, BeginTx, Ping) (set by applyContextDeadline,
	// cleared by endRequest) so checkReconnect can honor them.
	reqCtx      context.Context
	reqDeadline time.Time
	// generation identifies the physical CAS session. connect() increments
	// it before opening a session, so a server handle (prepared statement or
	// result set) recorded under an earlier value belongs to a session that
	// no longer exists. The new session numbers its handles from scratch and
	// may already use the same number for another statement, so such a
	// handle must never be sent (see sendAndRecvHandle).
	generation uint64
	// openRows counts the rows returned by this connection and not yet
	// closed. It is atomic because rows.Close does not always take mu.
	openRows atomic.Int32
	// textUncommitted says that a query with several statements has run with
	// autocommit on, and that the CAS has not committed it yet; see
	// commitTextIfReadLocked.
	textUncommitted bool
	// txIsolation is the CUBRID isolation level the open transaction asked
	// for in BeginTx, or 0. A reconnect before the transaction's first
	// statement opens a session at the server's default level, so
	// checkReconnect sets it again on the new session.
	txIsolation int32
	// layouts holds the columns of the tables that INSERTs on this connection
	// have used; see tableAndLastIDLocked.
	layouts map[string]*tableLayout
	// escapes is how the session reads a backslash in a string, as far as an
	// INSERT needed to know; see readsEscapesLocked.
	escapes escapeMode
	// settings counts the calls of forgetSettings.
	settings uint64
	// sockMu lets the cancel watcher read socket while the request goroutine,
	// which holds mu for the whole request, replaces it during a reconnect.
	// socket is written only with both mu and sockMu held (see setSocket), or
	// before the conn is published (connector.Connect).
	sockMu sync.Mutex
	// canceled records that the running request's context was canceled. The
	// watcher sets it before expiring the socket deadline, and every deadline
	// that the request path sets afterwards keeps the socket expired, so a
	// later deadline (such as the CHECK_CAS probe's) cannot undo a
	// cancellation. stopWatch clears it.
	canceled atomic.Bool
}

// errStaleHandle reports that a server handle was created on an earlier
// physical session. It is returned before anything is sent.
var errStaleHandle = errors.New("cubrid: server handle belongs to an earlier physical session")

// errStatementFromEarlierSession replaces driver.ErrBadConn for a stale
// statement while the connection has open rows; see staleStatementErr.
var errStatementFromEarlierSession = errors.New("cubrid: the statement belongs to an earlier physical session and was not executed; close the open rows and prepare it again")

// staleStatementErr is the error for a statement whose session is gone and
// that was therefore not executed. It is driver.ErrBadConn, so database/sql
// can move on to another connection, except while this connection has open
// rows: then the caller has it pinned (sql.Conn or sql.Tx), database/sql would
// close it at once on ErrBadConn, and that close waits for the rows the caller
// cannot close until this call returns. The caller holds c.mu.
func (c *conn) staleStatementErr() error {
	if c.openRows.Load() > 0 {
		return errStatementFromEarlierSession
	}
	return driver.ErrBadConn
}

// track counts r as open until its Close.
func (c *conn) track(r *rows) *rows {
	c.openRows.Add(1)
	r.tracked = true
	return r
}

var _ driver.QueryerContext = (*conn)(nil)
var _ driver.ExecerContext = (*conn)(nil)
var _ driver.ConnPrepareContext = (*conn)(nil)
var _ driver.ConnBeginTx = (*conn)(nil)
var _ driver.Pinger = (*conn)(nil)
var _ driver.Validator = (*conn)(nil)
var _ driver.SessionResetter = (*conn)(nil)

// connect performs the two-step CUBRID broker handshake and opens the database.
func (c *conn) connect() error {
	// Invalidate the handles of the previous session before any new socket
	// can be used, even if this handshake fails part way.
	c.generation++
	c.forgetSettings()
	// A reconnect runs inside a request: dial with the request's context, so
	// canceling the request or reaching its deadline aborts the dial.
	// connector.Connect passes the caller's context the same way.
	ctx := c.reqCtx
	if ctx == nil {
		ctx = context.Background()
	}
	dialer := net.Dialer{Timeout: c.timeout}
	brokerAddr := net.JoinHostPort(c.host, strconv.Itoa(c.port))
	brokerConn, err := dialer.DialContext(ctx, "tcp", brokerAddr)
	if err != nil {
		return &OperationalError{CubridError{Code: -1,
			Message: fmt.Sprintf("dial broker %s: %v", brokerAddr, err)}}
	}
	// Install the broker socket at once, so the cancel watcher can interrupt
	// the broker handshake below, which otherwise has no bound with timeout=0.
	c.setSocket(brokerConn)

	if c.timeout > 0 {
		_ = c.setSocketDeadline(time.Now().Add(c.timeout))
	}

	// Step 1: send ClientInfoExchange (10 bytes, no framing header).
	// It also asks for the plain or the TLS mode; the broker refuses the one
	// it is not set to.
	hello := WriteClientInfoExchange()
	if c.tlsConfig != nil {
		hello = writeClientInfoExchangeTLS()
	}
	if _, err = brokerConn.Write(hello); err != nil {
		_ = brokerConn.Close()
		return err
	}

	// Step 2: receive the redirected CAS port (4 bytes).
	portBuf := make([]byte, 4)
	if _, err = io.ReadFull(brokerConn, portBuf); err != nil {
		_ = brokerConn.Close()
		return err
	}
	newPort := int(int32(binary.BigEndian.Uint32(portBuf))) // #nosec G115 -- the broker reply is a signed INT (two's complement); negative values are broker error codes handled below
	if newPort < 0 {
		_ = brokerConn.Close()
		return c.brokerRejection(newPort)
	}

	// Step 3: if port > 0, connect to the new CAS port; if 0, reuse the broker socket.
	casAddr := brokerAddr
	if newPort > 0 {
		_ = brokerConn.Close()
		casAddr = net.JoinHostPort(c.host, strconv.Itoa(newPort))
		var casConn net.Conn
		casConn, err = dialer.DialContext(ctx, "tcp", casAddr)
		c.setSocket(casConn)
		if err != nil {
			return &OperationalError{CubridError{Code: -1,
				Message: fmt.Sprintf("dial CAS %s: %v", casAddr, err)}}
		}
	}
	// Port 0 means the CAS is on the same connection: keep the broker socket.

	if c.timeout > 0 {
		_ = c.setSocketDeadline(time.Now().Add(c.timeout))
	}

	// Everything so far was plain text without any secret. With TLS, the socket
	// that carries the CAS session is encrypted from here on, whether it is the
	// broker's or a new one; there is no way on without a verified handshake.
	if c.tlsConfig != nil {
		if err = c.startTLS(ctx, casAddr); err != nil {
			return err
		}
	}

	// Step 4: send OpenDatabase (628 bytes, no framing header).
	if _, err = c.socket.Write(WriteOpenDatabase(c.database, c.user, c.password)); err != nil {
		return err
	}

	// Step 5: receive the framed OpenDatabase response.
	data, err := c.recv()
	if err != nil {
		return err
	}
	res, err := ParseOpenDatabase(data)
	if err != nil {
		return err
	}
	c.casInfo = res.CASInfo
	c.protoVer = res.ProtocolVersion

	_ = c.setSocketDeadline(time.Time{})
	return nil
}

// setSocket installs s as the connection's socket. If the running request
// was already canceled, s starts with an expired deadline, because the cancel
// watcher may have run while there was no socket to expire.
func (c *conn) setSocket(s net.Conn) {
	c.sockMu.Lock()
	c.socket = s
	c.sockMu.Unlock()
	if s != nil && c.canceled.Load() {
		_ = s.SetDeadline(time.Now())
	}
}

// setSocketDeadline sets the socket deadline for the running request. If the
// request was canceled, it leaves the socket expired: the flag is checked
// after the deadline is set, so a cancellation that lands in between is
// still applied, either here or by the watcher, which sets the flag before
// it expires the socket.
func (c *conn) setSocketDeadline(t time.Time) error {
	if c.socket == nil {
		return nil
	}
	err := c.socket.SetDeadline(t)
	if c.canceled.Load() {
		_ = c.socket.SetDeadline(time.Now())
	}
	return err
}

// ─── Low-level I/O ────────────────────────────────────────────────────────────

// send writes all bytes to the socket.
func (c *conn) send(data []byte) error {
	_, err := c.socket.Write(data)
	return err
}

// maxResponseLength is the largest reply body a DATA_LENGTH header may
// declare. The CAS writes DATA_LENGTH as a signed 32-bit INT (as the request
// side does, see maxRequestPayload), so a larger value is not a length a CAS
// can send. It is a variable only so tests can lower it; production never
// changes it.
var maxResponseLength int64 = math.MaxInt32

// recvChunk is the size of the first buffer for a large reply. A reply up to
// this size is read into one exact buffer, as before. A larger one starts
// with recvChunk bytes, and the buffer doubles (up to the declared length)
// only when it is full. So no buffer recv allocates is more than twice the
// bytes that have arrived (while growing, the old one is copied into the new
// one before it is released), a DATA_LENGTH that the peer never sends cannot make recv
// allocate it, and a large reply is copied only O(log n) times.
const recvChunk = 1 << 20

// recv reads a length-framed response: 4-byte DATA_LENGTH, then CAS_INFO + body.
// A DATA_LENGTH above maxResponseLength is rejected before anything is
// allocated for it.
func (c *conn) recv() ([]byte, error) {
	lenBuf := make([]byte, SizeDataLength)
	if _, err := io.ReadFull(c.socket, lenBuf); err != nil {
		return nil, err
	}
	dataLen := binary.BigEndian.Uint32(lenBuf)
	// The second bound only matters where int is 32 bits wide.
	if int64(dataLen) > maxResponseLength || int64(dataLen) > int64(math.MaxInt)-SizeCASInfo {
		return nil, fmt.Errorf("%w: DATA_LENGTH %d exceeds the maximum response size of %d bytes",
			newMalformedReplyError(), dataLen, maxResponseLength)
	}

	// CUBRID wire: [DATA_LENGTH][CAS_INFO (4 bytes)][body (DATA_LENGTH bytes)]
	// Read CAS_INFO + body together.
	totalLen := int(dataLen) + SizeCASInfo
	if totalLen <= recvChunk {
		data := make([]byte, totalLen)
		if _, err := io.ReadFull(c.socket, data); err != nil {
			return nil, err
		}
		return data, nil
	}
	data := make([]byte, 0, recvChunk)
	for len(data) < totalLen {
		if len(data) == cap(data) {
			// cap + min(cap, rest) cannot overflow a 32-bit int.
			grown := make([]byte, len(data), cap(data)+min(cap(data), totalLen-cap(data)))
			copy(grown, data)
			data = grown
		}
		read, err := io.ReadFull(c.socket, data[len(data):cap(data)])
		data = data[:len(data)+read]
		if err != nil {
			return nil, err
		}
	}
	return data, nil
}

// replyErr retires the connection when err reports a malformed reply (see
// errMalformedReply) and returns err. The reply was read in full, but a CAS
// that sends lengths or counts its reply cannot hold is in an unknown state,
// and the outcome of the request is unknown, so the session must not be
// reused; as for a lost reply, the error is not driver.ErrBadConn. The
// caller holds c.mu.
func (c *conn) replyErr(err error) error {
	if errors.Is(err, errMalformedReply) {
		c.retireTransport()
	}
	return err
}

// sendAndRecv sends data and returns the framed response.
// Before sending, checks CAS_INFO status and reconnects if the broker
// has released the CAS process — matching the official CUBRID JDBC
// driver's UClientSideConnection.checkReconnect().
func (c *conn) sendAndRecv(data []byte) ([]byte, error) {
	if err := c.checkReconnect(); err != nil {
		return nil, err
	}
	return c.roundTrip(data)
}

// sendAndRecvHandle is sendAndRecv for a request that names a server handle
// (EXECUTE, FETCH, CLOSE_REQ_HANDLE) created under generation gen. The
// generation is compared after checkReconnect, so a reconnect triggered by
// this very request is caught, and before anything is sent: on a mismatch it
// returns errStaleHandle and the request never reaches the new session.
func (c *conn) sendAndRecvHandle(gen uint64, data []byte) ([]byte, error) {
	if err := c.checkReconnect(); err != nil {
		return nil, err
	}
	if gen != c.generation {
		return nil, errStaleHandle
	}
	return c.roundTrip(data)
}

// retireTransport marks an interrupted physical CAS session unusable. The
// caller holds c.mu in all production request paths, or calls it before the
// conn is published (connector.Connect). A new database/sql
// connection may be opened for a later operation, but this session must never
// be used to replay an ambiguous request.
func (c *conn) retireTransport() {
	c.closed = true
	if c.socket != nil {
		closeNow(c.socket)
	}
}

// roundTrip sends a single CAS request and reads its framed response.
//
// database/sql is permitted to transparently retry driver.ErrBadConn. That
// sentinel is safe only when the Write accepted zero bytes of the request.
// With TLS, zero means that not even the first record was sent whole, and the
// server discards a partial record because it cannot authenticate it.
// After any request bytes were accepted, the CAS might have executed the SQL,
// even if the reply was lost; returning ErrBadConn could duplicate a write.
func (c *conn) roundTrip(data []byte) ([]byte, error) {
	if err := checkRequestLength(int64(len(data))); err != nil {
		return nil, err
	}
	written, writeErr := c.socket.Write(data)
	if writeErr == nil && written != len(data) {
		writeErr = io.ErrShortWrite
	}
	if writeErr != nil {
		c.retireTransport()
		if written == 0 {
			return nil, driver.ErrBadConn
		}
		return nil, &OperationalError{CubridError{Code: -1,
			Message: fmt.Sprintf("CAS request write interrupted after %d/%d bytes; execution outcome unknown and unsafe to retry: %v",
				written, len(data), writeErr)}}
	}
	resp, err := c.recv()
	if errors.Is(err, errMalformedReply) {
		c.retireTransport()
		return nil, fmt.Errorf("%w; execution outcome unknown and unsafe to retry", err)
	}
	if err != nil {
		c.retireTransport()
		return nil, &OperationalError{CubridError{Code: -1,
			Message: fmt.Sprintf("CAS reply unavailable after request send; execution outcome unknown and unsafe to retry: %v", err)}}
	}
	// Update CAS_INFO from the response (first 4 bytes).
	if len(resp) >= SizeCASInfo {
		copy(c.casInfo[:], resp[:SizeCASInfo])
		if c.casInfo[0] == casInfoStatusOutTran {
			c.textUncommitted = false
		}
	}
	return resp, nil
}

// checkReconnect keeps the CAS session across transactions and reconnects
// only when the CAS no longer answers.
//
// CAS_INFO[0] is the transaction status: 0 is OUT_TRAN, 1 is IN_TRAN.
// OUT_TRAN (for example after an autocommitted statement) does not mean the
// CAS was released; the session, including LAST_INSERT_ID(), is still alive.
// Because the broker may still close the socket after an OUT_TRAN reply
// (KEEP_CONNECTION=AUTO, CAS restart), the official JDBC driver probes with
// CHECK_CAS before the next request and reconnects only when that probe
// fails. Reconnecting unconditionally would open a new session and lose
// session state such as the last generated AUTO_INCREMENT id.
func (c *conn) checkReconnect() error {
	if c.closed || c.socket == nil {
		return driver.ErrBadConn
	}
	if c.casInfo[0] != casInfoStatusOutTran {
		return nil
	}
	alive := c.checkCAS()
	if err := c.requestErr(); err != nil {
		// The request was canceled or timed out during the probe. Do not
		// reconnect or send it; a probe reply may still be in flight, so
		// this socket can no longer be used.
		closeNow(c.socket)
		c.closed = true
		return err
	}
	if alive {
		return nil
	}
	closeNow(c.socket)
	c.setSocket(nil)
	if err := c.connect(); err != nil {
		// A handshake that failed part way can leave a reply in flight on
		// the new socket (for example the OpenDatabase reply after a
		// cancellation). The next request would read it as its own answer,
		// so this connection must never be used again.
		c.retireTransport()
		return err
	}
	// connect() clears the socket deadline; re-apply the request's.
	if err := c.requestErr(); err != nil {
		return err
	}
	if !c.reqDeadline.IsZero() {
		if err := c.setSocketDeadline(c.reqDeadline); err != nil {
			return err
		}
	}
	// The new session starts at the server's default isolation level. A
	// transaction that asked for another level must not run at it silently.
	if c.txIsolation != 0 {
		if err := c.setIsolationOnNewSessionLocked(c.txIsolation); err != nil {
			c.retireTransport()
			return fmt.Errorf("cubrid: setting the transaction's isolation level again after a reconnect: %w", err)
		}
	}
	return nil
}

// checkCAS sends CHECK_CAS (FC=32) on the current socket and reports whether
// the CAS answered successfully. The probe is bounded by the connection
// timeout and by the request deadline, whichever is earlier; the request
// deadline is restored afterward. Neither deadline undoes a cancellation of
// the request (see setSocketDeadline).
func (c *conn) checkCAS() bool {
	probeDeadline := c.reqDeadline
	if c.timeout > 0 {
		if d := time.Now().Add(c.timeout); probeDeadline.IsZero() || d.Before(probeDeadline) {
			probeDeadline = d
		}
	}
	_ = c.setSocketDeadline(probeDeadline)
	defer func() { _ = c.setSocketDeadline(c.reqDeadline) }()

	if err := c.send(WriteCheckCas(c.casInfo)); err != nil {
		return false
	}
	resp, err := c.recv()
	if err != nil || ParseCheckCas(resp) != nil {
		return false
	}
	copy(c.casInfo[:], resp[:SizeCASInfo])
	return true
}

// requestErr reports whether the running request's context is done or its
// deadline has passed.
func (c *conn) requestErr() error {
	if c.reqCtx != nil {
		if err := c.reqCtx.Err(); err != nil {
			return err
		}
	}
	if !c.reqDeadline.IsZero() && !time.Now().Before(c.reqDeadline) {
		return context.DeadlineExceeded
	}
	return nil
}

const casInfoStatusOutTran = 0

func namedValuesToValues(args []driver.NamedValue) ([]driver.Value, error) {
	values := make([]driver.Value, len(args))
	for i, arg := range args {
		if arg.Name != "" {
			return nil, fmt.Errorf("cubrid: named parameters are not supported: %s", arg.Name)
		}
		values[i] = arg.Value
	}
	return values, nil
}

// watchContextCancel interrupts the running request's socket I/O when ctx is
// canceled. The caller holds c.mu for the whole request, so the watcher reads
// the socket under sockMu instead: a reconnect may replace the socket, or
// leave none while it dials. The returned stop function waits for the watcher
// to exit and clears the cancellation flag, so a late cancellation cannot
// leak into the next request on this connection; call it before endRequest,
// which then clears any deadline the watcher left behind.
func (c *conn) watchContextCancel(ctx context.Context) func() {
	if c.socket == nil {
		return func() {}
	}
	return c.startCancelWatch(ctx)
}

// startCancelWatch is watchContextCancel for a conn that may have no socket
// yet, as in connector.Connect: setSocket expires a socket that is installed
// after the cancellation.
func (c *conn) startCancelWatch(ctx context.Context) func() {
	if ctx.Done() == nil {
		return func() {}
	}

	done := make(chan struct{})
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		select {
		case <-ctx.Done():
			c.canceled.Store(true)
			c.sockMu.Lock()
			s := c.socket
			c.sockMu.Unlock()
			if s != nil {
				_ = s.SetDeadline(time.Now())
			}
		case <-done:
		}
	}()

	return func() {
		close(done)
		<-exited
		c.canceled.Store(false)
	}
}

func (c *conn) applyContextDeadline(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	deadline, ok := ctx.Deadline()
	if ok && c.socket != nil {
		if err := c.socket.SetDeadline(deadline); err != nil {
			return err
		}
	}
	c.reqCtx = ctx
	if ok {
		c.reqDeadline = deadline
	}
	return nil
}

// endRequest clears the request context and deadline set by
// applyContextDeadline.
func (c *conn) endRequest() {
	c.reqCtx = nil
	c.reqDeadline = time.Time{}
	if c.socket != nil {
		_ = c.socket.SetDeadline(time.Time{})
	}
}

// ─── Internal helpers ─────────────────────────────────────────────────────────

// closeQueryHandle sends FC=6 to release a server-side handle created under
// generation gen. Errors are silently ignored (best-effort cleanup). A handle
// from an earlier physical session is dropped without sending anything: the
// old session's handles are already gone, and the same number on the current
// session may belong to another statement.
func (c *conn) closeQueryHandle(qh int, gen uint64) {
	req := WriteCloseReqHandle(qh, c.casInfo)
	resp, err := c.sendAndRecvHandle(gen, req)
	if err != nil {
		return // best-effort: ignore stale handles and network errors
	}
	_ = c.replyErr(ParseSimpleResponse(resp))
}

// execSQL runs a complete SQL string via PrepareAndExecute (FC=41).
// Used internally for one-shot queries (e.g. SELECT LAST_INSERT_ID()).
func (c *conn) execSQL(sql string) (*PrepareAndExecuteResult, error) {
	req := WritePrepareAndExecute(sql, c.autoCommit, c.casInfo)
	resp, err := c.sendAndRecv(req)
	if err != nil {
		return nil, err
	}
	res, err := ParsePrepareAndExecute(resp, c.protoVer)
	if err != nil {
		c.forgetSettings()
		return nil, c.replyErr(err)
	}
	c.forgetSettingsAfter(res.ResultInfos)
	if returnsCallValue(res.StatementType) {
		value, err := c.finishCall(res.QueryHandle, res.Columns, res.StatementType, res.ResultInfos, res.TotalTupleCount, len(res.Rows))
		if err != nil {
			c.closeCallHandle(res.QueryHandle)
			return nil, err
		}
		res.Rows = append(res.Rows, value...)
		res.TupleCount = len(res.Rows)
	}
	return res, nil
}

// returnsCallValue reports whether a statement of type stmtType returns the
// value of a call: one row that the CAS announces in the EXECUTE reply and
// sends only in reply to FETCH.
func returnsCallValue(stmtType int) bool {
	return stmtType == StmtCall || stmtType == StmtCallSP || stmtType == StmtEvaluate
}

// finishCall completes a CALL or EVALUATE that has just been executed as
// query handle qh of the current session: it fetches the rows the reply
// announced and did not carry, and returns them.
//
// With autocommit on, the CAS commits such a statement only when its last row
// has been fetched, not when it runs. Without the FETCH, the work of the
// procedure would stay uncommitted behind a successful Exec, and would be lost
// if the connection closed next. If CAS_INFO still reports an open transaction
// afterwards, finishCall commits it. The statement has run by then, so an
// error from here leaves its outcome unknown and is never driver.ErrBadConn;
// nothing is repeated.
//
// If the reply already reports that no transaction is open, the text held more
// statements and a later one made the CAS commit all of them while it executed
// the text. That closed the result of the CALL: there is nothing left to
// commit, and a FETCH would be refused and open a new transaction. finishCall
// then sends nothing and returns no rows; Exec succeeds, and rows.Next reports
// the missing value.
//
// A ROLLBACK in the same text closes that result too, but the reply still
// reports an open transaction. A FETCH would be refused, or would read the
// result of a later statement as the value, so none is sent. infos, the
// statements of the text, shows the ROLLBACK. The caller holds c.mu.
func (c *conn) finishCall(qh int, columns []ColumnMetaData, stmtType int, infos []ResultInfo, total, have int) ([][]interface{}, error) {
	if c.casInfo[0] == casInfoStatusOutTran {
		return nil, nil
	}
	for _, info := range infos {
		if info.StmtType == StmtRollbackWork {
			total = have
		}
	}
	var fetched [][]interface{}
	var missing error
	for have+len(fetched) < total {
		resp, err := c.roundTripBounded(WriteFetch(qh, have+len(fetched), defaultFetchSize, c.casInfo))
		if err != nil {
			return nil, c.afterCallErr("reading its value", err)
		}
		res, err := ParseFetch(resp, columns, stmtType)
		if err != nil {
			err = c.replyErr(err)
			if c.autoCommit && c.casInfo[0] != casInfoStatusOutTran {
				// The work of the CALL is uncommitted. The next request on this
				// session would run in the same transaction.
				c.retireTransport()
			}
			return nil, c.afterCallErr("reading its value", err)
		}
		if len(res.Rows) == 0 {
			// The CALL ran, so its work is still committed below, but an empty
			// result would pass for a CALL without a value.
			missing = c.afterCallErr("reading its value", &OperationalError{CubridError{Code: -1,
				Message: fmt.Sprintf("the server sent %d of %d announced rows", have+len(fetched), total)}})
			break
		}
		fetched = append(fetched, res.Rows...)
	}
	if c.autoCommit && c.casInfo[0] != casInfoStatusOutTran {
		resp, err := c.roundTripBounded(WriteEndTran(TxCommit, c.casInfo))
		if err != nil {
			return nil, c.afterCallErr("committing it", err)
		}
		if err := ParseSimpleResponse(resp); err != nil {
			// The session may still hold the open transaction.
			c.retireTransport()
			return nil, c.afterCallErr("committing it", err)
		}
	}
	if missing != nil {
		return nil, missing
	}
	return fetched, nil
}

// roundTripBounded is roundTrip for the requests that the driver adds after a
// statement has run. Like the FETCH of rows and like Commit, each is bounded by
// the DSN readTimeout (when set) as well as by the request's deadline.
func (c *conn) roundTripBounded(req []byte) ([]byte, error) {
	if c.readTimeout > 0 {
		deadline := time.Now().Add(c.readTimeout)
		if !c.reqDeadline.IsZero() && c.reqDeadline.Before(deadline) {
			deadline = c.reqDeadline
		}
		_ = c.setSocketDeadline(deadline)
		defer func() { _ = c.setSocketDeadline(c.reqDeadline) }()
	}
	return c.roundTrip(req)
}

// queryTextLocked is execSQL for a query, whose rows the caller reads later.
//
// With autocommit on, the CAS commits a single SELECT when its last row has been
// sent. After a text with several statements it does not: the transaction stays
// open, and the work of the text would be lost if the connection closed next.
// So the driver sends the COMMIT, as soon as no row is left to fetch.
func (c *conn) queryTextLocked(query string) (*PrepareAndExecuteResult, error) {
	res, err := c.execSQL(query)
	if err != nil {
		return nil, err
	}
	c.textUncommitted = c.textUncommitted ||
		c.autoCommit && len(res.ResultInfos) > 1 && c.casInfo[0] != casInfoStatusOutTran
	if len(res.Rows) >= res.TotalTupleCount || len(res.Rows) == 0 {
		if err := c.commitTextIfReadLocked(0); err != nil {
			return nil, err
		}
	}
	return res, nil
}

// commitTextIfReadLocked commits the work that textUncommitted stands for. A
// COMMIT closes the results of the session, so it is not sent while the
// connection has more than own open rows: the rows that are closed last send
// it. In a transaction of the caller, which can only have begun after the text
// ran, Commit or Rollback decides instead. If the COMMIT fails, the connection
// is retired, because the session may still hold the open transaction.
func (c *conn) commitTextIfReadLocked(own int32) error {
	if !c.textUncommitted || !c.autoCommit || c.openRows.Load() > own {
		return nil
	}
	c.textUncommitted = false
	resp, err := c.roundTripBounded(WriteEndTran(TxCommit, c.casInfo))
	if err == nil {
		err = ParseSimpleResponse(resp)
	}
	if err != nil {
		c.retireTransport()
		return c.afterRunErr("the statements ran, but", "committing them", err)
	}
	return nil
}

// closeCallHandle releases the handle of a CALL that finishCall failed for. It
// must not hold back that error, so it is one exchange, bounded like the others.
// It sends no CHECK_CAS first and never reconnects: if the CAS does not answer,
// roundTrip retires the connection.
func (c *conn) closeCallHandle(qh int) {
	if c.closed {
		return
	}
	if resp, err := c.roundTripBounded(WriteCloseReqHandle(qh, c.casInfo)); err == nil {
		_ = c.replyErr(ParseSimpleResponse(resp))
	}
}

// afterRunError is a failure that follows an executed statement. ctxErrOr keeps
// it when the request's context has ended, because the caller must learn that
// the statement ran. It never matches driver.ErrBadConn, on which database/sql
// would run the statement again.
type afterRunError struct {
	msg   string
	cause error
}

func (e *afterRunError) Error() string { return e.msg }
func (e *afterRunError) Unwrap() error { return e.cause }

// errCallValueClosed is what reading the value of a CALL or EVALUATE returns
// when a later statement of the same text closed its result; see finishCall.
var errCallValueClosed = &afterRunError{
	msg: "cubrid: every statement of this query ran, do not run it again; " +
		"with autocommit on, all work that it did not roll back is committed; " +
		"the value of the CALL or EVALUATE is not available, because a later statement closed its result",
}

func (c *conn) afterCallErr(step string, err error) error {
	return c.afterRunErr("the CALL ran, but", step, err)
}

// afterRunErr is the error for a step that failed after a statement had run.
// ran says which.
func (c *conn) afterRunErr(ran, step string, err error) error {
	if ctxErr := c.requestErr(); ctxErr != nil {
		return &afterRunError{fmt.Sprintf("cubrid: %s %s was interrupted: %v (%v)", ran, step, ctxErr, err), ctxErr}
	}
	if errors.Is(err, driver.ErrBadConn) {
		err = &OperationalError{CubridError{Code: -1,
			Message: "connection lost after the statement ran, while " + step + "; execution outcome unknown and unsafe to retry"}}
	}
	return &afterRunError{fmt.Sprintf("cubrid: %s %s failed: %v", ran, step, err), err}
}

// ─── driver.Conn ──────────────────────────────────────────────────────────────

// Prepare sends the SQL to the server (FC=2) and returns a reusable Stmt.
// The server validates the SQL and returns a query handle, statement type,
// bind-parameter count, and column metadata. A query with several statements is
// refused before anything is sent; see severalStatementsError.
func (c *conn) Prepare(query string) (driver.Stmt, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return nil, driver.ErrBadConn
	}
	return c.prepareLocked(query)
}

// PrepareContext implements driver.ConnPrepareContext. It is Prepare bounded
// by ctx: canceling ctx, or reaching its deadline, while the PREPARE reply is
// outstanding returns ctx's error, and the interrupted connection is retired
// (IsValid reports false), as for QueryContext.
func (c *conn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return nil, driver.ErrBadConn
	}
	if err := c.applyContextDeadline(ctx); err != nil {
		return nil, err
	}
	defer c.endRequest()
	stopWatch := c.watchContextCancel(ctx)
	defer stopWatch()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	s, err := c.prepareLocked(query)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, err
	}
	return s, nil
}

// prepareLocked sends PREPARE (FC=2) for query. The caller holds c.mu.
func (c *conn) prepareLocked(query string) (driver.Stmt, error) {
	res, err := c.sendPrepareLocked(query)
	if err != nil {
		return nil, err
	}

	return &stmt{
		conn:        c,
		generation:  c.generation,
		query:       query,
		queryHandle: res.QueryHandle,
		stmtType:    res.StatementType,
		bindCount:   res.BindCount,
		columns:     res.Columns,
		settings:    c.settings,
	}, nil
}

// Close gracefully disconnects from the CAS broker.
func (c *conn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return nil
	}
	c.closed = true
	if c.socket != nil {
		req := WriteConClose(c.casInfo)
		_, _ = c.socket.Write(req)
		_ = c.socket.Close()
	}
	return nil
}

// Begin starts a transaction (disables auto-commit for this connection).
func (c *conn) Begin() (driver.Tx, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return nil, driver.ErrBadConn
	}
	c.autoCommit = false
	c.txIsolation = 0
	return &tx{conn: c}, nil
}

// BeginTx implements driver.ConnBeginTx. It starts a transaction like Begin,
// returning the context's error if it has already ended.
//
// sql.LevelReadCommitted and sql.LevelRepeatableRead are honored: BeginTx
// reads the session's isolation level (GET_DB_PARAMETER), sets the requested
// one (SET_DB_PARAMETER) unless the session already has it, and the
// transaction puts the previous level back when it ends. ReadOnly and every
// other level, including sql.LevelSerializable (CUBRID 11.x serializable
// behaves as repeatable read), return an error before anything is sent or any
// connection state changes, so a caller is never handed a transaction with
// weaker guarantees than it asked for.
func (c *conn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	var want int32
	switch level := sql.IsolationLevel(opts.Isolation); level {
	case sql.LevelDefault:
	case sql.LevelReadCommitted:
		want = cubridIsolationReadCommitted
	case sql.LevelRepeatableRead:
		want = cubridIsolationRepeatableRead
	default:
		return nil, fmt.Errorf("cubrid: driver does not support isolation level %s", level)
	}
	if opts.ReadOnly {
		return nil, errors.New("cubrid: driver does not support read-only transactions")
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return nil, driver.ErrBadConn
	}
	if err := c.applyContextDeadline(ctx); err != nil {
		return nil, err
	}
	defer c.endRequest()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	t := &tx{conn: c}
	if want != 0 {
		// With autocommit=false, statements outside a transaction leave
		// one open on the session; a new level would apply only to the rest
		// of it.
		if c.casInfo[0] != casInfoStatusOutTran {
			return nil, errors.New("cubrid: cannot set the isolation level while the session has an open " +
				"transaction; commit or roll back first")
		}
		stopWatch := c.watchContextCancel(ctx)
		defer stopWatch()
		prev, err := c.swapIsolationLocked(want)
		if err != nil {
			if ctxErr := c.requestErr(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, err
		}
		t.restoreIsolation = prev
	}
	c.txIsolation = want
	c.autoCommit = false
	return t, nil
}

// swapIsolationLocked sets the session isolation level to want and returns
// the level to restore when the transaction ends, or 0 if the session
// already had it (then only GET_DB_PARAMETER is sent). If SET_DB_PARAMETER is
// rejected, the session keeps its level. The caller holds c.mu.
func (c *conn) swapIsolationLocked(want int32) (int32, error) {
	resp, err := c.sendAndRecv(writeGetDbParameter(dbParamIsolationLevel, c.casInfo))
	if err != nil {
		return 0, err
	}
	prev, err := parseGetDbParameter(resp)
	if err != nil {
		return 0, c.replyErr(err)
	}
	if prev == want {
		return 0, nil
	}
	resp, err = c.sendAndRecv(writeSetDbParameter(dbParamIsolationLevel, want, c.casInfo))
	if err != nil {
		return 0, err
	}
	if err := ParseSimpleResponse(resp); err != nil {
		return 0, c.replyErr(err)
	}
	return prev, nil
}

// setIsolationOnNewSessionLocked sets the isolation level on a session that
// connect() has just opened. It uses roundTrip, not sendAndRecv: the session
// is new, so there is nothing to probe. The caller holds c.mu.
func (c *conn) setIsolationOnNewSessionLocked(level int32) error {
	resp, err := c.roundTrip(writeSetDbParameter(dbParamIsolationLevel, level, c.casInfo))
	if err != nil {
		return err
	}
	return ParseSimpleResponse(resp)
}

// Ping implements driver.Pinger: it sends GET_DB_VERSION (FC=15) and checks
// the reply, so db.Ping and db.PingContext reach the server on a pooled
// connection too. Like any request, it first probes an out-of-transaction
// session with CHECK_CAS and reconnects if the CAS is gone. ctx bounds the
// whole exchange and canceling it interrupts it, as for QueryContext.
//
// It returns an error that matches driver.ErrBadConn (errors.Is) when the
// session cannot be used: the connection is closed, the request could not be
// sent, the reply was lost or a reconnect failed. The cause is wrapped in the
// message. database/sql then closes the connection instead of returning it to
// the pool, and db.PingContext returns the error (it does not retry the ping
// on another connection). GET_DB_VERSION changes nothing on the server, so
// ErrBadConn is safe even when the request was sent. If ctx ends first, Ping
// returns ctx's error instead; the connection is then retired, and IsValid
// keeps database/sql from reusing it.
func (c *conn) Ping(ctx context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return driver.ErrBadConn
	}
	if err := c.applyContextDeadline(ctx); err != nil {
		return err
	}
	defer c.endRequest()
	stopWatch := c.watchContextCancel(ctx)
	defer stopWatch()

	req := WriteGetDbVersion(true, c.casInfo)
	resp, err := c.sendAndRecv(req)
	if err != nil {
		// requestErr also catches a deadline that expired the socket just
		// before ctx itself reports it.
		if ctxErr := c.requestErr(); ctxErr != nil {
			return ctxErr
		}
		if errors.Is(err, driver.ErrBadConn) {
			return err
		}
		return fmt.Errorf("%w: cubrid ping: %w", driver.ErrBadConn, err)
	}
	_, err = ParseGetDbVersion(resp)
	if errors.Is(err, errMalformedReply) {
		// The session cannot be used; GET_DB_VERSION changed nothing, so
		// ErrBadConn is safe here as for a lost reply (see above).
		c.retireTransport()
		return fmt.Errorf("%w: cubrid ping: %w", driver.ErrBadConn, err)
	}
	return err
}

// IsValid implements driver.Validator. database/sql calls it when a caller
// gives a connection back, and closes the connection if the answer is false.
// That is the case for a connection that
//
//   - a request retired: a canceled or timed-out request whose reply may still
//     be in flight, a lost reply, a failed reconnect.
//   - has an open transaction with autocommit off. The next caller would
//     continue it, and its Commit would commit work that is not its own. Closing
//     the connection makes the server roll the transaction back.
//
// ResetSession gives the same answer, but only when the next caller takes the
// connection. That is late: until then the transaction would hold its locks, and
// a caller that waits for a connection of a full pool would get
// driver.ErrBadConn after three such connections.
func (c *conn) IsValid() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.reusableLocked()
}

// ResetSession implements driver.SessionResetter. database/sql calls it when a
// caller takes a connection from the pool. IsValid has already refused a session
// with an open transaction, but a statement that is closed while its connection
// is idle sends one more request, whose reply can report one. ResetSession sends
// nothing. It returns driver.ErrBadConn, because database/sql ignores any other
// error.
func (c *conn) ResetSession(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.reusableLocked() {
		return driver.ErrBadConn
	}
	return nil
}

// reusableLocked reports whether another caller can use the session. It goes by
// CAS_INFO of the last reply. With autocommit on, that can report an open
// transaction too, for example after rows that were closed before the last one.
// It holds no uncommitted work of a caller, and the next statement ends it, so
// such a session stays in use. The caller holds c.mu.
func (c *conn) reusableLocked() bool {
	return !c.closed && (c.autoCommit || c.casInfo[0] == casInfoStatusOutTran)
}

func (c *conn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return nil, driver.ErrBadConn
	}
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
	if len(values) > 0 {
		return c.queryBoundLocked(ctx, query, values)
	}

	res, err := c.queryTextLocked(query)
	if err != nil {
		return nil, ctxErrOr(ctx, err)
	}
	// The reply has arrived, so the request completed: return its result
	// even if ctx ended meanwhile. Only a request whose reply was still
	// outstanding returns ctx's error (above).
	gen := c.generation

	r := c.track(&rows{
		conn:         c,
		ctx:          ctx,
		generation:   gen,
		queryHandle:  res.QueryHandle,
		columns:      res.Columns,
		query:        query,
		stmtType:     res.StatementType,
		totalCount:   res.TotalTupleCount,
		fetchedCount: len(res.Rows),
		bufferedRows: res.Rows,
		bufferOffset: 0,
		exhausted:    res.TupleCount == 0 || len(res.Rows) >= res.TotalTupleCount,
		fetchSize:    defaultFetchSize,
		closeHandle:  res.QueryHandle > 0,
	})

	return r, nil
}

func (c *conn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.closed {
		return nil, driver.ErrBadConn
	}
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
	if len(values) > 0 {
		return c.execBoundLocked(ctx, query, values)
	}

	res, err := c.execSQL(query)
	if err != nil {
		return nil, ctxErrOr(ctx, err)
	}
	// The reply has arrived, so the request completed: return its result
	// even if ctx ended meanwhile. Only a request whose reply was still
	// outstanding returns ctx's error (above).
	gen := c.generation
	result, err := c.execResultLocked(gen, query, nil, res.StatementType, res.ResultInfos, nil)
	if res.QueryHandle > 0 && err == nil {
		c.closeQueryHandle(res.QueryHandle, gen)
	}
	return result, err
}

// ServerVersion returns the CUBRID engine version string.
func (c *conn) ServerVersion() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	req := WriteGetDbVersion(true, c.casInfo)
	resp, err := c.sendAndRecv(req)
	if err != nil {
		return "", err
	}
	version, err := ParseGetDbVersion(resp)
	return version, c.replyErr(err)
}
