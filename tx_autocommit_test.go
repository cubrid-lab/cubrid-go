package cubrid

import (
	"context"
	"database/sql"
	"net"
	"net/url"
	"os"
	"testing"
)

// endTx runs one transaction end against a canned END_TRAN reply.
func endTx(t *testing.T, defaultAutoCommit bool, reply int32, rollback bool) (*conn, error) {
	t.Helper()
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })

	c := &conn{socket: client, autoCommit: false, defaultAutoCommit: defaultAutoCommit, protoVer: ProtoVersion}
	c.casInfo[0] = 1 // keep checkReconnect from probing
	go func() {
		consumeOneRequest(t, server)
		if reply == 0 {
			_, _ = server.Write(simpleResponsePacket(0))
			return
		}
		// Error reply: -1, error code, null-terminated message.
		w := newPacketWriter()
		w.writeInt(-1)
		w.writeInt(-493)
		w.writeRawBytes([]byte("rejected\x00"))
		var info [SizeCASInfo]byte
		info[0] = 1
		body := w.toBytes()
		_, _ = server.Write(append(buildProtocolHeader(len(body), info), body...))
	}()
	tx := &tx{conn: c}
	if rollback {
		return c, tx.Rollback()
	}
	return c, tx.Commit()
}

func TestTxEndRestoresDSNAutocommit(t *testing.T) {
	for _, def := range []bool{true, false} {
		for _, rollback := range []bool{false, true} {
			c, err := endTx(t, def, 0, rollback)
			if err != nil {
				t.Fatalf("default=%v rollback=%v: %v", def, rollback, err)
			}
			if c.autoCommit != def {
				t.Errorf("default=%v rollback=%v: autoCommit=%v", def, rollback, c.autoCommit)
			}
			if !c.IsValid() {
				t.Errorf("default=%v rollback=%v: conn retired after a successful end", def, rollback)
			}
		}
	}
}

func TestTxEndRejectedRetiresConn(t *testing.T) {
	for _, rollback := range []bool{false, true} {
		c, err := endTx(t, true, -1, rollback)
		if err == nil {
			t.Fatalf("rollback=%v: want the CAS error", rollback)
		}
		if c.IsValid() {
			t.Errorf("rollback=%v: connection with unknown transaction state is still valid", rollback)
		}
		if c.autoCommit != true {
			t.Errorf("rollback=%v: autoCommit not restored", rollback)
		}
	}
}

// TestTxEndRestoresDSNAutocommitThroughOpen opens real connections through
// Driver.Open, so the DSN's autocommit value must reach the connection, and
// checks the mode after a transaction ends for both DSN values.
func TestTxEndRestoresDSNAutocommitThroughOpen(t *testing.T) {
	for _, def := range []bool{true, false} {
		for _, rollback := range []bool{false, true} {
			f := newFakeCAS(t)
			dsn := f.dsn()
			if !def {
				dsn += "&autocommit=false"
			}
			dc, err := (&Driver{}).Open(dsn)
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			c := dc.(*conn)
			dt, err := c.Begin()
			if err != nil {
				t.Fatalf("Begin: %v", err)
			}
			if rollback {
				err = dt.Rollback()
			} else {
				err = dt.Commit()
			}
			if err != nil {
				t.Fatalf("autocommit=%v rollback=%v: end: %v", def, rollback, err)
			}
			if c.autoCommit != def {
				t.Errorf("autocommit=%v rollback=%v: autoCommit after the transaction = %v", def, rollback, c.autoCommit)
			}
			// The flag the next statement sends is what the CAS acts on.
			if _, err := c.ExecContext(context.Background(), "INSERT INTO t VALUES (1)", nil); err != nil {
				t.Fatalf("INSERT after the transaction: %v", err)
			}
			f.mu.Lock()
			sent := f.autoCommits
			f.mu.Unlock()
			// The INSERT, then the LAST_INSERT_ID() lookup after it.
			if len(sent) == 0 {
				t.Fatalf("autocommit=%v rollback=%v: no PREPARE_AND_EXECUTE was sent", def, rollback)
			}
			for _, flag := range sent {
				if flag != def {
					t.Errorf("autocommit=%v rollback=%v: statements sent autocommit flags %v, want all %v", def, rollback, sent, def)
					break
				}
			}
			_ = c.Close()
		}
	}
}

// TestAutocommitFalseRestoredAfterTxIntegration checks against a live server
// that a connection opened with autocommit=false does not start
// autocommitting after its first transaction: an INSERT after a rolled-back
// transaction stays invisible to another session until it is committed.
func TestAutocommitFalseRestoredAfterTxIntegration(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db := openIntegrationDB(t)
	tbl := newOwnedTable(t, db, "acoff", "id INT")

	dsn := os.Getenv("CUBRID_GO_TEST_DSN")
	if dsn == "" {
		dsn = defaultIntegrationDSN
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatalf("parse DSN: %v", err)
	}
	q := u.Query()
	q.Set("autocommit", "false")
	u.RawQuery = q.Encode()
	manual, err := sql.Open("cubrid", u.String())
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	defer manual.Close()
	ctx := context.Background()
	mc, err := manual.Conn(ctx)
	if err != nil {
		t.Fatalf("Conn: %v", err)
	}
	defer mc.Close()

	sqlTx, err := mc.BeginTx(ctx, nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	if err := sqlTx.Rollback(); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if _, err := mc.ExecContext(ctx, "INSERT INTO "+tbl+" VALUES (1)"); err != nil {
		t.Fatalf("INSERT: %v", err)
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM " + tbl).Scan(&n); err != nil {
		t.Fatalf("COUNT from another session: %v", err)
	}
	if n != 0 {
		t.Fatalf("another session sees %d rows before the commit: the INSERT was autocommitted", n)
	}
	// End the implicit transaction so the table can be dropped.
	if err := mc.Raw(func(dc any) error {
		return (&tx{conn: dc.(*conn)}).Rollback()
	}); err != nil {
		t.Fatalf("rollback the implicit transaction: %v", err)
	}
}
