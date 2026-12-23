package cubrid

import (
	"database/sql"
	"testing"
)

// columnInfoBlock is the block the CAS sends in an execute reply when the SQL
// text holds several statements: here one INTEGER column named name.
func columnInfoBlock(name string) []byte {
	w := newPacketWriter()
	w.writeByte(1) // includes_column_info
	w.writeInt(0)  // result cache lifetime
	w.writeByte(StmtSelect)
	w.writeInt(0)  // bind count
	w.writeByte(0) // is_updatable
	w.writeInt(1)  // column count
	w.writeByte(TypeInt)
	w.writeShort(0)
	w.writeInt(0)
	w.writeNullTermString(name)
	w.writeNullTermString("")
	w.writeNullTermString("")
	w.writeByte(1)
	w.writeNullTermString("")
	for i := 0; i < 7; i++ {
		w.writeByte(0)
	}
	return w.toBytes()
}

// executeReplyWithColumnInfo is an EXECUTE reply with that block followed by
// one inline row holding 7.
func executeReplyWithColumnInfo() []byte {
	w := newPacketWriter()
	w.writeRawBytes(make([]byte, SizeCASInfo))
	w.writeInt(1) // total tuple count
	w.writeByte(0)
	w.writeInt(0) // result-info count
	w.writeRawBytes(columnInfoBlock("first"))
	w.writeInt(0) // shard_id
	w.writeInt(0) // fetch_code
	w.writeInt(1) // tuple count
	w.writeInt(0) // row index
	w.writeRawBytes(make([]byte, SizeOID))
	w.writeInt(4)
	w.writeInt(7)
	return w.toBytes()
}

// Without reading the block, the rest of the reply is decoded from the wrong
// offset and the query returns no rows and no error.
func TestParseExecuteReadsColumnInfoBlock(t *testing.T) {
	res, err := ParseExecute(executeReplyWithColumnInfo(), nil, StmtSelect, ProtoVersion)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Rows) != 1 || res.Rows[0][0] != int64(7) {
		t.Fatalf("rows = %v", res.Rows)
	}
	if len(res.Columns) != 1 || res.Columns[0].Name != "first" || res.StatementType != StmtSelect {
		t.Fatalf("columns = %+v, statement type = %d", res.Columns, res.StatementType)
	}
}

func TestIntegrationSeveralStatementsReturnFirstResult(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping integration test in short mode")
	}
	db := openIntegrationDB(t)
	for _, prepared := range []bool{false, true} {
		var (
			rows *sql.Rows
			err  error
		)
		const query = "SELECT 41 + 1 AS v; SELECT 2"
		if prepared {
			stmt, perr := db.Prepare(query)
			if perr != nil {
				t.Fatalf("Prepare: %v", perr)
			}
			defer func() { _ = stmt.Close() }()
			rows, err = stmt.Query()
		} else {
			rows, err = db.Query(query)
		}
		if err != nil {
			t.Fatalf("prepared=%v: %v", prepared, err)
		}
		var got []int
		for rows.Next() {
			var v int
			if err := rows.Scan(&v); err != nil {
				t.Fatalf("prepared=%v: Scan: %v", prepared, err)
			}
			got = append(got, v)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("prepared=%v: %v", prepared, err)
		}
		_ = rows.Close()
		if len(got) != 1 || got[0] != 42 {
			t.Errorf("prepared=%v: got %v, want [42]", prepared, got)
		}
	}
}
