package cubrid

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
func (t *tx) end(kind byte) error {
	c := t.conn
	c.mu.Lock()
	defer c.mu.Unlock()

	c.autoCommit = c.defaultAutoCommit
	resp, err := c.sendAndRecv(WriteEndTran(kind, c.casInfo))
	if err != nil {
		return err
	}
	if err = ParseSimpleResponse(resp); err != nil {
		c.retireTransport()
		return err
	}
	if t.restoreIsolation != 0 {
		// The transaction is over; a session left at the wrong isolation
		// level must not return to the pool.
		if err = c.setIsolationLocked(t.restoreIsolation); err != nil {
			c.retireTransport()
			return err
		}
	}
	return nil
}
