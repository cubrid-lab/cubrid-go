package cubrid

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/binary"
	"net"
	"reflect"
	"testing"
)

func TestBeginTxRejectsUnsupportedOptions(t *testing.T) {
	for name, opts := range map[string]driver.TxOptions{
		"read only":        {ReadOnly: true},
		"read uncommitted": {Isolation: driver.IsolationLevel(sql.LevelReadUncommitted)},
		"snapshot":         {Isolation: driver.IsolationLevel(sql.LevelSnapshot)},
		"linearizable":     {Isolation: driver.IsolationLevel(sql.LevelLinearizable)},
	} {
		// No socket: the options must be rejected before anything is sent.
		c := &conn{autoCommit: true}
		if tx, err := c.BeginTx(context.Background(), opts); err == nil || tx != nil {
			t.Errorf("%s: BeginTx = %v, %v; want an error", name, tx, err)
		}
		if !c.autoCommit {
			t.Errorf("%s: autocommit changed by a rejected BeginTx", name)
		}
	}
}

// TestBeginTxAppliesAndRestoresIsolation checks the request sequence: read
// the session level, set the requested one, end the transaction, put the
// previous level back.
func TestBeginTxAppliesAndRestoresIsolation(t *testing.T) {
	client, server := net.Pipe()
	t.Cleanup(func() { _ = client.Close(); _ = server.Close() })
	c := &conn{socket: client, autoCommit: true, defaultAutoCommit: true, protoVer: ProtoVersion}
	c.casInfo[0] = 1 // keep checkReconnect from probing

	type req struct {
		fc    byte
		value int32 // SET_DB_PARAMETER value
	}
	got := make(chan []req, 1)
	go func() {
		var seen []req
		defer func() { got <- seen }()
		for i := 0; i < 4; i++ {
			fc, body, err := readRequest(server)
			if err != nil {
				return
			}
			r := req{fc: fc}
			reply := simpleResponsePacket(0)
			switch fc {
			case FuncGetDbParameter:
				w := newPacketWriter()
				w.writeInt(0)
				w.writeInt(cubridIsolationReadCommitted)
				reply = append(buildProtocolHeader(len(w.toBytes()), [SizeCASInfo]byte{1}), w.toBytes()...)
			case FuncSetDbParameter:
				r.value = int32(binary.BigEndian.Uint32(body[12:16])) // after addInt(param), addInt(value) length prefix
			}
			seen = append(seen, r)
			_, _ = server.Write(reply)
		}
	}()

	tx, err := c.BeginTx(context.Background(), driver.TxOptions{Isolation: driver.IsolationLevel(sql.LevelSerializable)})
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatalf("Commit: %v", err)
	}
	want := []req{
		{FuncGetDbParameter, 0},
		{FuncSetDbParameter, cubridIsolationSerializable},
		{FuncEndTran, 0},
		{FuncSetDbParameter, cubridIsolationReadCommitted},
	}
	if seen := <-got; !reflect.DeepEqual(seen, want) {
		t.Fatalf("requests = %v, want %v", seen, want)
	}
	if !c.IsValid() {
		t.Fatalf("connection retired after a clean transaction")
	}
}
