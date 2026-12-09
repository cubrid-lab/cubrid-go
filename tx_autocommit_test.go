package cubrid

import (
	"net"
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
