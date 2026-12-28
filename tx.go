package cubrid

import "time"

// restoreIsolationLocked sets the session isolation level back to level
// after a transaction. Commit and Rollback have no context, and the
// transaction has already ended, so the exchange is bounded by the DSN
// timeout (when set) rather than left to wait forever for a CAS that does not
// answer; an expired deadline retires the connection in roundTrip. The caller
// holds c.mu.
func (c *conn) restoreIsolationLocked(level int32) error {
	if err := c.checkReconnect(); err != nil {
		return err
	}
	// Armed after checkReconnect, which may have replaced the socket.
	if c.timeout > 0 {
		_ = c.setSocketDeadline(time.Now().Add(c.timeout))
		defer func() { _ = c.setSocketDeadline(time.Time{}) }()
	} else {
		// With timeout=0 this exchange is unbounded; drop any deadline left
		// over from END_TRAN's readTimeout so it cannot cut this one short.
		_ = c.setSocketDeadline(time.Time{})
	}
	resp, err := c.roundTrip(writeSetDbParameter(dbParamIsolationLevel, level, c.casInfo))
	if err != nil {
		return err
	}
	return ParseSimpleResponse(resp)
}

// tx implements database/sql/driver.Tx.
type tx struct {
	conn *conn
	// restoreIsolation is the session isolation level to put back when the
	// transaction ends; 0 if BeginTx did not change it.
	restoreIsolation int32
}

// Commit commits the current transaction.
func (t *tx) Commit() error { return t.end(TxCommit) }

// Rollback aborts the current transaction.
func (t *tx) Rollback() error { return t.end(TxRollback) }

// end sends END_TRAN and returns the connection to the autocommit mode its
// DSN configured, not to a hard-coded true.
//
// If the CAS rejects END_TRAN, or its reply is malformed, the transaction
// state is unknown and the session may still hold an open transaction. The
// connection is retired so database/sql (via IsValid) never hands it to
// another caller.
//
// Commit and Rollback have no context, and database/sql also calls Rollback
// on its own goroutine when the transaction's context ends. END_TRAN is
// bounded by the DSN readTimeout (when set), so a CAS that stops answering cannot
// hold the connection forever. Without a complete reply in time, whether the
// transaction committed is unknown: roundTrip retires the connection and
// returns an error that says so, never success and never driver.ErrBadConn.
func (t *tx) end(kind byte) error {
	c := t.conn
	c.mu.Lock()
	defer c.mu.Unlock()

	c.autoCommit = c.defaultAutoCommit
	c.txIsolation = 0
	if kind == TxRollback {
		c.forgetSettings() // it can undo DDL
	}
	if err := c.checkReconnect(); err != nil {
		return err
	}
	// Armed after checkReconnect, which may have replaced the socket.
	if c.readTimeout > 0 {
		_ = c.setSocketDeadline(time.Now().Add(c.readTimeout))
		defer func() { _ = c.setSocketDeadline(time.Time{}) }()
	}
	resp, err := c.roundTrip(WriteEndTran(kind, c.casInfo))
	if err != nil {
		return err
	}
	if err = ParseSimpleResponse(resp); err != nil {
		c.retireTransport()
		return err
	}
	if t.restoreIsolation != 0 {
		// The transaction has ended, so its result is END_TRAN's: an error
		// here must not make a committed transaction look failed (a caller
		// could retry it). A session left at the transaction's isolation
		// level must not return to the pool, so it is retired instead.
		if err := c.restoreIsolationLocked(t.restoreIsolation); err != nil {
			c.retireTransport()
		}
	}
	return nil
}
