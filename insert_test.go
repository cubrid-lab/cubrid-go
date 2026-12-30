package cubrid

import (
	"context"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseInsert(t *testing.T) {
	for _, tc := range []struct {
		sql     string
		kind    insertKind
		table   string
		columns []string
	}{
		{"INSERT INTO t VALUES (1)", insertValues, "t", nil},
		{"insert into T (a, B) values (?, ?), (?, ?)", insertValues, "T", []string{"a", "B"}},
		{"INSERT t VALUE (1)", insertValues, "t", nil},
		{"INSERT INTO ONLY t VALUES (1)", insertValues, "t", nil},
		{"INSERT INTO t () VALUES ()", insertValues, "t", []string{}},
		{"INSERT INTO t SET a = 1", insertSet, "t", nil},
		{"INSERT INTO t DEFAULT VALUES", insertDefault, "t", nil},
		{"REPLACE INTO t (a) VALUES (1)", insertValues, "t", []string{"a"}},
		{"\n-- a comment; with INSERT\n/* more */ // and more\nINSERT /*+ RECOMPILE */ INTO dba.t(a)VALUES(1)", insertValues, "dba.t", []string{"a"}},
		{"INSERT INTO dba . [t] (a) VALUES (1)", insertValues, "dba . [t]", []string{"a"}},
		{`INSERT INTO "My ""T" ("sel""ect") VALUES ('a;b'';', 1);`, insertValues, `"My ""T"`, []string{`sel"ect`}},
		{"INSERT INTO t VALUES (1);; ; -- done\n;", insertValues, "t", nil},
		{"INSERT INTO t VALUES (1);; SELECT 1", insertBatch, "t", nil},
		{"INSERT INTO [select] (`values`, [a b]) VALUES (1) ; -- done", insertValues, "[select]", []string{"values", "a b"}},
		{"INSERT INTO 표 (값) VALUES ('값')", insertValues, "표", []string{"값"}},
		{"INSERT INTO t (a) VALUES ((SELECT MAX(a) FROM u))", insertValues, "t", []string{"a"}},
		{"INSERT INTO t (a, b) SELECT a, b FROM u", insertSelect, "t", []string{"a", "b"}},
		{"INSERT INTO t SELECT * FROM u", insertSelect, "t", nil},
		{"INSERT INTO t (a) (SELECT a FROM u)", insertSelect, "t", []string{"a"}},
		{"INSERT INTO t ((SELECT a FROM u) UNION (SELECT a FROM v))", insertSelect, "t", nil},
		{"INSERT INTO t WITH c AS (SELECT 1) SELECT * FROM c", insertSelect, "t", nil},
		{"REPLACE INTO t SELECT 1", insertSelect, "t", nil},
		{"INSERT INTO t VALUES (1); INSERT INTO u VALUES (2)", insertBatch, "t", nil},
		{"INSERT INTO t SELECT 1; SELECT 2", insertBatch, "t", nil},
		// The scan does not know these, so it names no table to look up.
		{"INSERT INTO t PARTITION (p0) VALUES (1)", insertValues, "", []string{"p0"}},
		{"INSERT INTO a.b.c VALUES (1)", insertValues, "a.b.c", nil},
		{"INSERT INTO (t) VALUES (1)", insertValues, "", []string{"t"}},
		{"UPDATE t SET a = 1", notInsert, "", nil},
		{"SELECT 'INSERT INTO t VALUES (1)'", notInsert, "", nil},
		{"INSERT", notInsert, "", nil},
		{"INSERT INTO t (", notInsert, "t", []string{}},
		{"INSERT INTO 't", notInsert, "'t", nil},
		{"INSERT INTO t (a) VALUES ('", insertValues, "t", []string{"a"}},
		{"/* INSERT INTO t VALUES (1)", notInsert, "", nil},
		{"", notInsert, "", nil},
	} {
		got, err := parseInsert(tc.sql, false)
		if err != nil || got.kind != tc.kind || got.table != tc.table || !reflect.DeepEqual(got.columns, tc.columns) || got.remote || got.upsert {
			t.Errorf("parseInsert(%q) = %+v; want kind %d, table %q, columns %q", tc.sql, got, tc.kind, tc.table, tc.columns)
		}
	}
	for _, sql := range []string{"INSERT INTO t@srv (a) VALUES (1)", "INSERT INTO dba.t@[srv] SELECT 1", "REPLACE INTO [t] @ srv SET a = 1"} {
		if got, _ := parseInsert(sql, false); !got.remote || got.kind == notInsert {
			t.Errorf("parseInsert(%q) = %+v; want a remote table", sql, got)
		}
	}
	for _, sql := range []string{"INSERT INTO t VALUES (1) ON DUPLICATE KEY UPDATE a = 1", "INSERT INTO t SET a = 1 on duplicate key update a = 1",
		"INSERT INTO t SELECT 1 ON DUPLICATE KEY UPDATE a = 1"} {
		if got, _ := parseInsert(sql, false); !got.upsert {
			t.Errorf("parseInsert(%q): want an upsert", sql)
		}
	}
}

func TestGeneratesKey(t *testing.T) {
	one := &tableLayout{columns: []string{"v", "id"}, auto: []bool{false, true}}
	two := &tableLayout{columns: []string{"id", "n", "v"}, auto: []bool{true, true, false}}
	none := &tableLayout{columns: []string{"v"}, auto: []bool{false}}
	const yes, no, unknown = 1, 0, -1
	for _, tc := range []struct {
		sql      string
		layout   *tableLayout
		args     []driver.Value
		affected int64
		want     int
	}{
		{"INSERT INTO t (v) VALUES (1)", one, nil, 1, yes},
		{"INSERT INTO t (v) VALUES (1)", none, nil, 1, no},
		{"INSERT INTO t (v, [ID]) VALUES (1, 2)", one, nil, 1, no},
		{"INSERT INTO t (v, id) VALUES (1, null)", one, nil, 1, yes},
		{"INSERT INTO t (id, v) VALUES (DEFAULT, 1)", one, nil, 1, yes},
		{"INSERT INTO t (id, v) VALUES (-1, NULL)", one, nil, 1, no},
		{"INSERT INTO t (id, v) VALUES (f(NULL, 1), 1), ((SELECT NULL), 2)", one, nil, 2, no},
		{"INSERT INTO t (id, v) VALUES ('NULL', ');('), (2, NULL)", one, nil, 2, no},
		{"INSERT INTO t (id, v) VALUES (1, 1), /* , */ (NULL, 2)", one, nil, 2, yes},
		{"INSERT INTO t (v, id) VALUES (1, --x\rNULL)", one, nil, 1, yes},
		{"INSERT INTO t (v, id) VALUES (1, //x\r\nNULL)", one, nil, 1, yes},
		{"INSERT INTO t VALUES (1, NULL)", one, nil, 1, yes},
		{"INSERT INTO t VALUES (NULL, 1)", one, nil, 1, no},
		{"INSERT INTO t (id, v) VALUES (?, ?)", one, []driver.Value{int64(1), nil}, 1, no},
		{"INSERT INTO t (id, v) VALUES (?, ?)", one, []driver.Value{nil, int64(1)}, 1, yes},
		{"INSERT INTO t (id, v) VALUES (ABS(?), '?'), (?, 1)", one, []driver.Value{nil, nil}, 2, yes},
		{"INSERT INTO t (id, v) VALUES (ABS(?), '?'), (?, 1)", one, []driver.Value{nil, int64(1)}, 2, no},
		{"INSERT INTO t () VALUES ()", one, nil, 1, yes},
		{"INSERT INTO t DEFAULT VALUES", one, nil, 1, yes},
		{"INSERT INTO t DEFAULT VALUES", none, nil, 1, no},
		{"INSERT INTO t SET v = 1", one, nil, 1, yes},
		{"INSERT INTO t SET v = 1, id = 1 + 1", one, nil, 1, no},
		{"INSERT INTO t SET `id` = NULL, v = 1;", one, nil, 1, yes},
		{"INSERT INTO t SET v = ?, id = ?", one, []driver.Value{nil, int64(1)}, 1, no},
		{"INSERT INTO t SET v = ?, id = ?", one, []driver.Value{int64(1), nil}, 1, yes},
		{"INSERT INTO t SET v = 1 ON DUPLICATE KEY UPDATE v = 2, id = 3", one, nil, 1, yes},
		{"INSERT INTO t SET v = 1 ON DUPLICATE KEY UPDATE v = 2", one, nil, 2, no},
		{"INSERT INTO t (v) VALUES (1) ON DUPLICATE KEY UPDATE v = 2", one, nil, 1, yes},
		{"INSERT INTO t (v) VALUES (1) ON DUPLICATE KEY UPDATE v = 2", one, nil, 2, no},
		{"INSERT INTO t (v) VALUES (1), (2) ON DUPLICATE KEY UPDATE v = 2", one, nil, 2, yes},
		{"INSERT INTO t (v) VALUES (1), (2) ON DUPLICATE KEY UPDATE v = 2", one, nil, 3, no},
		{"INSERT INTO t (v, id) VALUES (1, 5) ON DUPLICATE KEY UPDATE v = 2", one, nil, 1, no},
		{"REPLACE INTO t (v) VALUES (1)", one, nil, 2, yes},
		{"INSERT INTO t (v) SELECT 1", one, nil, 1, yes},
		{"INSERT INTO t (id) SELECT 1", one, nil, 1, unknown},
		{"INSERT INTO t SELECT 1, 1", one, nil, 1, unknown},
		{"INSERT INTO t SELECT 1", none, nil, 1, no},
		{"INSERT INTO t (v) SELECT 1 ON DUPLICATE KEY UPDATE v = 2", one, nil, 1, unknown},
		{"INSERT INTO t (v, id) VALUES (1, 7)", two, nil, 1, yes},
		{"INSERT INTO t (id, n) VALUES (1, 7)", two, nil, 1, no},
		{"INSERT INTO t (id, n) VALUES (1, NULL)", two, nil, 1, yes},
		{"INSERT INTO t (id) SELECT 1", two, nil, 1, yes},
		// A comma or NULL in a collection belongs to its value.
		{"INSERT INTO t VALUES ({1, 2}, NULL)", one, nil, 1, yes},
		{"INSERT INTO t VALUES ({1, NULL, 2}, 5)", one, nil, 1, no},
		{"INSERT INTO t (id, v) VALUES ({NULL}, 5)", one, nil, 1, no},
		{"INSERT INTO t VALUES ({}, NULL), ({{1, 2}, {3, (4)}}, NULL)", one, nil, 2, yes},
		{"INSERT INTO t VALUES ({{1, NULL}, {2, NULL}, NULL}, 5)", one, nil, 1, no},
		{"INSERT INTO t VALUES ({'}', ?, ?}, ?)", one, []driver.Value{nil, nil, int64(1)}, 1, no},
		{"INSERT INTO t VALUES ({'}', ?, ?}, ?)", one, []driver.Value{int64(1), int64(1), nil}, 1, yes},
		{"INSERT INTO t SET v = {1, 2}, id = NULL", one, nil, 1, yes},
		{"INSERT INTO t SET v = {1, id = NULL, 2}, id = 5", one, nil, 1, no},
	} {
		ins, err := parseInsert(tc.sql, false)
		if err != nil {
			t.Fatal(err)
		}
		got, err := ins.generatesKey(tc.layout, tc.args, tc.affected)
		if got != (tc.want == yes) || (err != nil) != (tc.want == unknown) {
			t.Errorf("%s %v, %d rows, %+v: %v, %v; want %d", tc.sql, tc.args, tc.affected, tc.layout.columns, got, err, tc.want)
		}
	}
}

// Where a string with a backslash before a quote ends depends on the session.
func TestInsertWithBackslash(t *testing.T) {
	layout := &tableLayout{columns: []string{"v", "id"}, auto: []bool{false, true}}
	const yes, no, batch, unknown = 1, 0, 2, -1
	for _, tc := range []struct {
		sql               string
		ordinary, escapes int // how a backslash is read
	}{
		{`INSERT INTO t VALUES ('a\\', NULL)`, yes, yes},
		{`INSERT INTO t VALUES ('a\\', 5)`, no, no},
		{`INSERT INTO t VALUES ('a\'b', NULL)`, no, yes}, // valid only with escapes
		{`INSERT INTO t VALUES ('a\', NULL) -- ', 5)`, yes, no},
		{`INSERT INTO t VALUES ('a\', 5) -- ', NULL)`, no, yes},
		{`INSERT INTO t VALUES ('a\', 5); SELECT 1 -- ', NULL)`, batch, yes},
		{`INSERT INTO t VALUES ('a\"b', NULL)`, yes, yes},
		{`INSERT INTO t VALUES ('a"\\', NULL)`, yes, yes},
		{"INSERT INTO t (v, `a\\`, [b\\], id) VALUES ('1', 2, 3, NULL)", yes, yes},
		{`INSERT INTO t (v, "i\d", "id") VALUES (1, 2, NULL)`, yes, yes},
		{`INSERT INTO t (v, "x\", "id") VALUES (1, 2, NULL)`, yes, unknown},
		{`INSERT INTO t VALUES ("a\"b", NULL)`, no, unknown},
		{`INSERT INTO t VALUES ('a\`, no, no}, // not valid, must not panic
		{`INSERT INTO "t\`, no, no},
	} {
		for _, escapes := range []bool{false, true} {
			want := tc.ordinary
			if escapes {
				want = tc.escapes
			}
			got := no
			ins, err := parseInsert(tc.sql, escapes)
			if err != nil {
				got = unknown
			} else if ins.kind == insertBatch {
				got = batch
			} else if generated, err := ins.generatesKey(layout, nil, 1); err != nil {
				t.Errorf("%s: %v", tc.sql, err)
			} else if generated {
				got = yes
			}
			if got != want {
				t.Errorf("%s, escapes %v: %d, want %d", tc.sql, escapes, got, want)
			}
		}
	}
}

func TestInsertID(t *testing.T) {
	for _, tc := range []struct {
		value any
		want  int64
		ok    bool
	}{{nil, 0, true}, {int64(5), 5, true}, {"41", 41, true}, {"100000000000000000000", 0, false}, {1.5, 0, false}} {
		if id, err := insertID(tc.value); id != tc.want || (err == nil) != tc.ok {
			t.Errorf("insertID(%v) = %d, %v", tc.value, id, err)
		}
	}
}

// insertServer answers one session as a CUBRID CAS does for INSERTs into the
// table t and for the lookups of the driver. An execution with the autocommit
// flag is committed at once, unless a SELECT follows in the same text; what is
// still open is lost when the connection closes.
type insertServer struct {
	columns []ColumnMetaData // of t
	view    bool             // t is a view
	lastID  int64
	rows    int32 // affected by an INSERT
	escapes bool  // the session has no_backslash_escapes=no
	// answer, if set, decides what happens to a request, by its name in log.
	answer func(request string) insertAnswer

	log                []string
	pending, committed int // INSERTs
	done               chan struct{}
}

type insertAnswer uint8

const (
	answerNormally insertAnswer = iota
	answerCompileError
	answerOtherError
	answerMalformed
	answerNothing
	closeInstead
)

const (
	layoutQuery = "SELECT * FROM t WHERE 1 = 0"
	viewQuery   = "SELECT class_name FROM db_class WHERE class_type = 'VCLASS' AND class_name = 't' AND owner_name = UPPER('dba')"
	bothQuery   = "SELECT LAST_INSERT_ID(), t.* FROM db_root r LEFT JOIN (SELECT * FROM t WHERE 1 = 0) t ON 1 = 1"
	idQuery     = "SELECT LAST_INSERT_ID()"
	escapeQuery = `SELECT CHAR_LENGTH('\\')`
)

func (s *insertServer) serve(nc net.Conn) {
	defer close(s.done)
	defer func() { _ = nc.Close() }()
	var prepared string
	for {
		fc, body, err := readRequest(nc)
		if err != nil {
			return
		}
		request, sql, autoCommit := fmt.Sprintf("FC%d", fc), "", false
		switch fc {
		case FuncCheckCas:
			request = "CHECK_CAS"
		case FuncPrepare:
			sql = string(body[4 : 4+binary.BigEndian.Uint32(body[:4])-1])
			request, prepared = "PREPARE", sql
		case FuncExecute:
			request, sql, autoCommit = "INSERT", prepared, executeAutoCommits(body)
		case FuncPrepareAndExecute:
			n := binary.BigEndian.Uint32(body[8:12])
			sql, autoCommit = string(body[12:12+n-1]), body[12+n+9] == 1
			if request = sql; !strings.HasPrefix(sql, "SELECT") {
				request = "INSERT"
			}
		case FuncCloseReqHandle:
			request = "CLOSE"
		case FuncEndTran:
			request = map[byte]string{TxCommit: "COMMIT", TxRollback: "ROLLBACK"}[body[4]]
		}
		if fc != FuncCheckCas {
			s.log = append(s.log, request)
		}

		answer := answerNormally
		if s.answer != nil {
			answer = s.answer(request)
		}
		if answer == closeInstead {
			return
		}
		if answer == answerNothing {
			continue
		}
		inTran := !autoCommit && s.pending > 0
		var reply []byte
		switch {
		case answer == answerCompileError || answer == answerOtherError:
			w := newPacketWriter()
			w.writeInt(dbmsErrorIndicator)
			w.writeInt(map[insertAnswer]int32{answerCompileError: errSemantic, answerOtherError: -73}[answer])
			w.writeRawBytes([]byte("refused\x00"))
			reply = w.toBytes()
		case fc == FuncPrepare:
			reply = noColumnPrepareBody(1, StmtInsert)
			binary.BigEndian.PutUint32(reply[9:13], uint32(strings.Count(sql, "?")))
		case request == "INSERT":
			s.pending++
			types := []byte{StmtInsert}
			if fc == FuncPrepareAndExecute && strings.Contains(sql, "; SELECT") {
				types = append(types, StmtSelect)
			}
			if inTran = !autoCommit || len(types) > 1; !inTran {
				s.committed, s.pending = s.committed+s.pending, 0
			}
			reply = s.executed(types...)
			if fc == FuncPrepareAndExecute {
				reply = append(noColumnPrepareBody(1, StmtInsert), reply...)
			}
		case request == layoutQuery:
			reply = selectBody(s.columns, false, 0)
		case request == viewQuery:
			reply = selectBody([]ColumnMetaData{{Name: "class_name"}}, s.view, 0)
		case request == bothQuery:
			reply = selectBody(append([]ColumnMetaData{{Name: "last_insert_id()"}}, s.columns...), true, s.lastID)
		case request == idQuery:
			reply = selectBody([]ColumnMetaData{{Name: "last_insert_id()"}}, true, s.lastID)
		case request == escapeQuery:
			length := int64(2)
			if s.escapes {
				length = 1
			}
			reply = selectBody([]ColumnMetaData{{Name: "l"}}, true, length)
		case request == "COMMIT":
			s.committed, s.pending, inTran = s.committed+s.pending, 0, false
			reply = make([]byte, SizeInt)
		default:
			reply = make([]byte, SizeInt)
		}
		if answer == answerMalformed {
			reply = reply[:2]
		}
		packet := outTranPacket(reply)
		if inTran {
			packet = activePacket(reply)
		}
		if _, err := nc.Write(packet); err != nil {
			return
		}
	}
}

// executed is the EXECUTE part of a reply for a text with these statements, the
// first of which affected s.rows rows.
func (s *insertServer) executed(types ...byte) []byte {
	w := newPacketWriter()
	w.writeInt(s.rows)
	w.writeByte(0)
	w.writeInt(int32(len(types)))
	for _, stmtType := range types {
		w.writeByte(stmtType)
		w.writeInt(s.rows)
		w.writeRawBytes(make([]byte, SizeOID+2*SizeInt))
	}
	w.writeByte(0)
	w.writeInt(0)
	return w.toBytes()
}

// selectBody is a PREPARE_AND_EXECUTE reply for a SELECT with INTEGER columns
// and at most one row, which holds first and then NULLs.
func selectBody(columns []ColumnMetaData, row bool, first int64) []byte {
	w := newPacketWriter()
	w.writeInt(2) // query handle
	w.writeInt(0)
	w.writeByte(StmtSelect)
	w.writeInt(0)
	w.writeByte(0)
	w.writeInt(int32(len(columns)))
	for _, c := range columns {
		w.writeByte(TypeInt)
		w.writeShort(0)
		w.writeInt(10)
		w.writeNullTermString(c.Name)
		w.writeNullTermString("")
		w.writeNullTermString("dba.t")
		w.writeByte(0)
		w.writeNullTermString("")
		auto := byte(0)
		if c.IsAutoIncrement {
			auto = 1
		}
		w.writeRawBytes([]byte{auto, 0, 0, 0, 0, 0, 0})
	}
	total := int32(0)
	if row {
		total = 1
	}
	w.writeInt(total)
	w.writeByte(0)
	w.writeInt(0) // result-info count
	w.writeByte(0)
	w.writeInt(0) // shard_id
	w.writeInt(0) // fetch_code
	w.writeInt(total)
	if row {
		w.writeInt(1)
		w.writeRawBytes(make([]byte, SizeOID))
		for i := range columns {
			if i == 0 {
				w.writeInt(SizeInt)
				w.writeInt(int32(first))
			} else {
				w.writeInt(-1)
			}
		}
	}
	return w.toBytes()
}

// executeAutoCommits returns the autocommit flag of an EXECUTE request. It
// follows the query handle, the execute flag, two sizes, the empty parameter
// modes and the fetch flag.
func executeAutoCommits(body []byte) bool {
	return body[(SizeInt+SizeInt)+(SizeInt+SizeByte)+2*(SizeInt+SizeInt)+SizeInt+(SizeInt+SizeByte)+SizeInt] == 1
}

func startInsert(t *testing.T, s *insertServer, autoCommit bool) *conn {
	t.Helper()
	if s.columns == nil {
		s.columns = []ColumnMetaData{{Name: "id", IsAutoIncrement: true}, {Name: "v"}}
	}
	if s.rows == 0 {
		s.rows = 1
	}
	client, server := net.Pipe()
	s.done = make(chan struct{})
	go s.serve(server)
	// The host cannot be reached, so a reconnect fails.
	c := &conn{socket: client, host: "127.0.0.1", port: 1, timeout: time.Second, autoCommit: autoCommit, defaultAutoCommit: autoCommit, protoVer: ProtoVersion}
	c.casInfo[0] = 1 // no probe before the first request
	t.Cleanup(func() { _ = client.Close(); <-s.done })
	return c
}

// stop closes the client and waits for the server, so its fields can be read.
func (s *insertServer) stop(c *conn) []string {
	_ = c.socket.Close()
	<-s.done
	return s.log
}

// insertPaths are the ways an INSERT reaches the server.
var insertPaths = map[string]func(context.Context, *conn, string) (driver.Result, error){
	"direct": func(ctx context.Context, c *conn, sql string) (driver.Result, error) {
		return c.ExecContext(ctx, sql, nil)
	},
	"bound": func(ctx context.Context, c *conn, sql string) (driver.Result, error) {
		return c.ExecContext(ctx, strings.Replace(sql, "1", "?", 1), []driver.NamedValue{{Ordinal: 1, Value: int64(1)}})
	},
	"prepared": func(ctx context.Context, c *conn, sql string) (driver.Result, error) {
		st, err := c.PrepareContext(ctx, sql)
		if err != nil {
			return nil, err
		}
		return st.(*stmt).ExecContext(ctx, nil)
	},
	"prepared with open rows": func(ctx context.Context, c *conn, sql string) (driver.Result, error) {
		st, err := c.PrepareContext(ctx, sql)
		if err != nil {
			return nil, err
		}
		st.(*stmt).openRows = 1
		return st.(*stmt).ExecContext(ctx, nil)
	},
}

const oneInsert = "INSERT INTO t (v) VALUES (1)"

func count(log []string, request string) int {
	n := 0
	for _, e := range log {
		if e == request {
			n++
		}
	}
	return n
}

// An INSERT is sent once, with the autocommit mode of the connection and
// nothing in front of it, and only lookups follow it.
func TestInsertRequests(t *testing.T) {
	lookup := []string{bothQuery, "CLOSE"}
	first := append([]string{layoutQuery, "CLOSE"}, lookup...)
	for _, tc := range []struct {
		path          string
		before, after []string
	}{
		{"direct", nil, []string{"CLOSE"}},
		{"bound", []string{"PREPARE"}, []string{"CLOSE"}},
		{"prepared", []string{"PREPARE"}, nil},
	} {
		for _, autoCommit := range []bool{true, false} {
			s := &insertServer{lastID: 7}
			c := startInsert(t, s, autoCommit)
			var want []string
			for _, lookups := range [][]string{first, lookup} { // the layout is kept
				want = append(append(append(append(want, tc.before...), "INSERT"), lookups...), tc.after...)
				res, err := insertPaths[tc.path](context.Background(), c, oneInsert)
				if err != nil {
					t.Fatal(err)
				}
				if id, err := res.LastInsertId(); id != 7 || err != nil {
					t.Errorf("%s: LastInsertId = %d, %v; want 7", tc.path, id, err)
				}
			}
			if got := s.stop(c); !reflect.DeepEqual(got, want) {
				t.Errorf("%s, autocommit %v: requests %q, want %q", tc.path, autoCommit, got, want)
			}
			if autoCommit != (s.committed == 2) {
				t.Errorf("%s, autocommit %v: %d INSERTs committed", tc.path, autoCommit, s.committed)
			}
		}
	}
}

// What LastInsertId returns if the id of the session is that of an earlier
// INSERT, 99.
func TestLastInsertIdNotStale(t *testing.T) {
	key := []ColumnMetaData{{Name: "id", IsAutoIncrement: true}, {Name: "v"}}
	noKey := []ColumnMetaData{{Name: "v"}}
	compileError := func(request string) insertAnswer {
		if request == layoutQuery {
			return answerCompileError
		}
		return answerNormally
	}
	for _, tc := range []struct {
		name    string
		sql     string
		server  insertServer
		want    int64
		err     error
		lookups int // requests for the id
	}{
		{"no key column", oneInsert, insertServer{columns: noKey}, 0, nil, 1},
		{"explicit id", "INSERT INTO t (id, v) VALUES (5, 1)", insertServer{columns: key}, 0, nil, 1},
		{"no row", "INSERT INTO t (v) SELECT 1 FROM u", insertServer{columns: key, rows: -1}, 0, nil, 0},
		{"remote table", "INSERT INTO t@srv (v) VALUES (1)", insertServer{columns: key}, 0, nil, 0},
		{"key column from a query", "INSERT INTO t SELECT 1, 1", insertServer{columns: key}, 0, errNoKeyInsertSelect, 1},
		// With arguments and in Prepare, the driver refuses such a text if it is
		// sure. Here the end of the string depends on the session.
		{"several statements", `INSERT INTO t (v) VALUES (1 + LENGTH('a\')); DELETE FROM u -- '))`, insertServer{columns: key}, 0, errNoKeyBatch, 0},
		{"unknown syntax", "INSERT INTO t (v, 1", insertServer{columns: key}, 0, errNoKeyText, 0},
		// The driver cannot know better than the server here.
		{"view", oneInsert, insertServer{columns: noKey, view: true}, 99, nil, 1},
		{"columns not readable", oneInsert, insertServer{answer: compileError}, 99, nil, 1},
		{"unknown syntax around the table", "INSERT INTO t PARTITION (p0) VALUES (1)", insertServer{}, 99, nil, 1},
	} {
		for path, exec := range insertPaths {
			s := tc.server
			s.lastID = 99
			if s.rows < 0 {
				s.rows = 0
			}
			c := startInsert(t, &s, true)
			if tc.server.rows < 0 {
				s.rows = 0
			}
			res, err := exec(context.Background(), c, tc.sql)
			if err != nil {
				t.Fatalf("%s, %s: %v", tc.name, path, err)
			}
			if id, err := res.LastInsertId(); id != tc.want || !errors.Is(err, tc.err) {
				t.Errorf("%s, %s: LastInsertId = %d, %v; want %d, %v", tc.name, path, id, err, tc.want, tc.err)
			}
			log := s.stop(c)
			if n := count(log, bothQuery) + count(log, idQuery); n != tc.lookups || count(log, "INSERT") != 1 {
				t.Errorf("%s, %s: requests %q; want one INSERT and %d lookups", tc.name, path, log, tc.lookups)
			}
		}
	}
}

// The driver asks how the session reads backslashes, but only for a text in
// which that can matter, and once.
func TestInsertAsksForEscapes(t *testing.T) {
	ctx := context.Background()
	const sql = `INSERT INTO t (v, id) VALUES (1, 5) -- \'`
	for path, exec := range insertPaths {
		for _, tc := range []struct {
			text string // after INSERT INTO t (v, id)
			// What LastInsertId returns for each way to read it.
			ordinary, escapes int64
			asks              int
		}{
			{`VALUES (1 + LENGTH('a\', NULL)) -- '), 5)`, 0, 0, 1},
			{`SELECT 1`, 0, 0, 0},
			{`VALUES (1 + LENGTH('\n\\'), NULL)`, 7, 7, 1},
			{`VALUES (1 + LENGTH('\n'), NULL)`, 7, 7, 0},
			{`VALUES (1 + LENGTH('a\'), NULL) -- '), 5)`, 7, 0, 1},
			{`VALUES (1 + LENGTH('a\'), 5) -- '), NULL)`, 0, 7, 1},
		} {
			for _, escapes := range []bool{false, true} {
				want := tc.ordinary
				if escapes {
					want = tc.escapes
				}
				s := &insertServer{lastID: 7, escapes: escapes}
				c := startInsert(t, s, true)
				for i := 0; i < 2; i++ {
					res, err := exec(ctx, c, "INSERT INTO t (v, id) "+tc.text)
					if err != nil {
						t.Fatalf("%s, %s: %v", path, tc.text, err)
					}
					if id, err := res.LastInsertId(); id != want || (err != nil) != (tc.text == "SELECT 1") {
						t.Errorf("%s, %s, escapes %v: LastInsertId = %d, %v; want %d", path, tc.text, escapes, id, err, want)
					}
				}
				if log := s.stop(c); count(log, escapeQuery) != tc.asks {
					t.Errorf("%s, %s: requests %q; want %d for the escapes", path, tc.text, log, tc.asks)
				}
			}
		}

		// No answer, no id.
		for _, answer := range []insertAnswer{answerCompileError, answerOtherError, answerMalformed, closeInstead} {
			s := &insertServer{lastID: 7, answer: func(request string) insertAnswer {
				if request == escapeQuery {
					return answer
				}
				return answerNormally
			}}
			c := startInsert(t, s, true)
			res, err := exec(ctx, c, sql)
			if err != nil {
				t.Fatalf("%s, answer %d: %v", path, answer, err)
			}
			if id, err := res.LastInsertId(); id != 0 || err == nil || errors.Is(err, driver.ErrBadConn) || !strings.Contains(err.Error(), "the INSERT ran") {
				t.Errorf("%s, answer %d: LastInsertId = %d, %v; want an error", path, answer, id, err)
			}
			if log := s.stop(c); count(log, "INSERT") != 1 {
				t.Errorf("%s, answer %d: requests %q; want one INSERT", path, answer, log)
			}
		}
	}
}

// The server compiles a prepared INSERT when it is prepared. If the session may
// have been set otherwise since, the driver must not go by how it reads
// backslashes now.
func TestPreparedInsertKeepsItsEscapes(t *testing.T) {
	ctx := context.Background()
	s := &insertServer{lastID: 7}
	c := startInsert(t, s, true)
	prepare := func() *stmt {
		t.Helper()
		st, err := c.PrepareContext(ctx, `INSERT INTO t (v, id) VALUES (LENGTH('a\'), NULL) -- '), 5)`)
		if err != nil {
			t.Fatal(err)
		}
		return st.(*stmt)
	}
	set := func(escapes bool) {
		s.escapes = escapes
		c.forgetSettingsAfter([]ResultInfo{{StmtType: StmtCall}})
	}
	insert := func(name string, st *stmt, want int64, wantErr error) {
		t.Helper()
		res, err := st.ExecContext(ctx, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if id, err := res.LastInsertId(); id != want || !errors.Is(err, wantErr) {
			t.Errorf("%s: LastInsertId = %d, %v; want %d, %v", name, id, err, want, wantErr)
		}
	}
	used, unused := prepare(), prepare()
	insert("first use", used, 7, nil)
	set(false)
	insert("another statement ran", used, 7, nil)
	insert("another statement ran before the first use", unused, 0, errNoKeyEscapes)
	set(true)
	insert("set to yes", used, 0, errNoKeyEscapes)
	insert("prepared with yes", prepare(), 0, nil)
	set(false)
	insert("set back", used, 0, errNoKeyEscapes)
	insert("prepared again", prepare(), 7, nil)
}

// The driver reads the layout again if the table has got other columns.
func TestLayoutReadAgain(t *testing.T) {
	s := &insertServer{lastID: 7, columns: []ColumnMetaData{{Name: "v"}}}
	c := startInsert(t, s, true)
	insert := func(want int64) {
		t.Helper()
		res, err := c.ExecContext(context.Background(), oneInsert, nil)
		if err != nil {
			t.Fatal(err)
		}
		if id, err := res.LastInsertId(); id != want || err != nil {
			t.Errorf("LastInsertId = %d, %v; want %d", id, err, want)
		}
	}
	insert(0)
	s.columns = []ColumnMetaData{{Name: "v"}, {Name: "id", IsAutoIncrement: true}}
	insert(7)
	if n := count(s.stop(c), layoutQuery); n != 2 {
		t.Errorf("the layout was read %d times, want 2", n)
	}
}

// Another session can grant SELECT on the table later. A view stays a view, so
// it is not asked for again.
func TestUnreadableTableIsAskedForAgain(t *testing.T) {
	for _, view := range []bool{false, true} {
		s := &insertServer{lastID: 7, columns: []ColumnMetaData{{Name: "v"}}, view: view}
		readable := view
		s.answer = func(request string) insertAnswer {
			if !readable && request == layoutQuery {
				return answerCompileError
			}
			return answerNormally
		}
		c := startInsert(t, s, true)
		for i, want := range []int64{7, 0} {
			if view {
				want = 7
			}
			res, err := c.ExecContext(context.Background(), oneInsert, nil)
			if err != nil {
				t.Fatal(err)
			}
			if id, err := res.LastInsertId(); id != want || err != nil {
				t.Errorf("view %v, INSERT %d: LastInsertId = %d, %v; want %d", view, i, id, err, want)
			}
			readable = true
		}
		if n, want := count(s.stop(c), layoutQuery), map[bool]int{false: 2, true: 1}[view]; n != want {
			t.Errorf("view %v: the layout was read %d times, want %d", view, n, want)
		}
	}
}

// The driver reads the layout again after everything that can change the meaning
// of the table's name on its own connection, and only then.
func TestLayoutDropped(t *testing.T) {
	ctx := context.Background()
	infos := func(types ...byte) (out []ResultInfo) {
		for _, stmtType := range types {
			out = append(out, ResultInfo{StmtType: int(stmtType)})
		}
		return out
	}
	for _, tc := range []struct {
		name    string
		run     func(c *conn) error
		dropped bool
	}{
		{"DML", func(c *conn) error {
			c.forgetSettingsAfter(infos(StmtSelect, StmtInsert, StmtUpdate, StmtDelete))
			return nil
		}, false},
		{"DDL", func(c *conn) error { c.forgetSettingsAfter(infos(StmtSelect, StmtAlterClass)); return nil }, true},
		{"CALL", func(c *conn) error { c.forgetSettingsAfter(infos(StmtCall)); return nil }, true},
		{"ROLLBACK", func(c *conn) error { c.forgetSettingsAfter(infos(StmtRollbackWork)); return nil }, true},
		{"commit", func(c *conn) error { return (&tx{conn: c}).Commit() }, false},
		{"rollback", func(c *conn) error { return (&tx{conn: c}).Rollback() }, true},
		{"reconnect", func(c *conn) error { _ = c.connect(); return nil }, true},
	} {
		c := startInsert(t, &insertServer{lastID: 7}, true)
		if _, err := c.ExecContext(ctx, oneInsert, nil); err != nil {
			t.Fatal(err)
		}
		if len(c.layouts) != 1 {
			t.Fatalf("%d layouts kept after the INSERT, want 1", len(c.layouts))
		}
		if err := tc.run(c); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if dropped := len(c.layouts) == 0; dropped != tc.dropped {
			t.Errorf("%s: layouts dropped = %v, want %v", tc.name, dropped, tc.dropped)
		}
	}

	// A refused statement, however it is sent.
	for path, exec := range insertPaths {
		s := &insertServer{lastID: 7}
		refuse := false
		s.answer = func(request string) insertAnswer {
			if refuse && request == "INSERT" {
				return answerOtherError
			}
			return answerNormally
		}
		c := startInsert(t, s, true)
		if _, err := exec(ctx, c, oneInsert); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		refuse = true
		if _, err := exec(ctx, c, oneInsert); err == nil {
			t.Fatalf("%s: the INSERT was not refused", path)
		}
		if len(c.layouts) != 0 {
			t.Errorf("%s: the layouts are kept after an error", path)
		}
	}
}

// A lookup that fails never makes Exec fail or the INSERT run again. A refused
// lookup leaves the connection usable, any other failure retires it.
func TestInsertLookupFails(t *testing.T) {
	for _, request := range []string{layoutQuery, viewQuery, bothQuery, idQuery} {
		for _, answer := range []insertAnswer{answerOtherError, answerMalformed, answerNothing, closeInstead} {
			for path, exec := range insertPaths {
				for _, autoCommit := range []bool{true, false} {
					name := fmt.Sprintf("%s, answer %d, %s, autocommit %v", request, answer, path, autoCommit)
					s := &insertServer{lastID: 99, columns: []ColumnMetaData{{Name: "v"}}, view: request == idQuery}
					s.answer = func(r string) insertAnswer {
						if r == request {
							return answer
						}
						return answerNormally
					}
					c := startInsert(t, s, autoCommit)
					ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
					if answer == answerNothing {
						cancel()
						ctx, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
					}
					res, err := exec(ctx, c, oneInsert)
					if err != nil {
						t.Fatalf("%s: Exec: %v", name, err)
					}
					id, err := res.LastInsertId()
					if id != 0 || err == nil || errors.Is(err, driver.ErrBadConn) || (answer == answerNothing) != errors.Is(err, context.DeadlineExceeded) {
						t.Errorf("%s: LastInsertId = %d, %v; want an error", name, id, err)
					}
					if n, err := res.RowsAffected(); n != 1 || err != nil {
						t.Errorf("%s: RowsAffected = %d, %v", name, n, err)
					}
					// Not IsValid, which is false for an open transaction too.
					if c.closed != (answer != answerOtherError) {
						t.Errorf("%s: closed = %v", name, c.closed)
					}
					if log := s.stop(c); count(log, "INSERT") != 1 {
						t.Errorf("%s: requests %q; want one INSERT", name, log)
					}
					if autoCommit != (s.committed == 1) {
						t.Errorf("%s: %d INSERTs committed", name, s.committed)
					}
					cancel()
				}
			}
		}
	}
}

// If the lookup cannot be sent, the error is not driver.ErrBadConn: a caller
// that retries on it would run the INSERT twice.
func TestInsertLookupNotSent(t *testing.T) {
	s := &insertServer{}
	c := startInsert(t, s, false)
	c.socket = &closeAtRequest{Conn: c.socket, at: FuncPrepareAndExecute}
	res, err := insertPaths["prepared"](context.Background(), c, oneInsert)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := res.LastInsertId(); !errors.Is(err, errKeySessionLost) || errors.Is(err, driver.ErrBadConn) {
		t.Errorf("LastInsertId error = %v", err)
	}
}

// Exec commits a text with several statements that the CAS leaves open although
// autocommit is on.
func TestAutocommittedTextIsCommitted(t *testing.T) {
	const text = oneInsert + "; SELECT 1"
	s := &insertServer{}
	c := startInsert(t, s, true)
	res, err := c.ExecContext(context.Background(), text, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := res.LastInsertId(); !errors.Is(err, errNoKeyBatch) {
		t.Errorf("LastInsertId error = %v", err)
	}
	if got, want := s.stop(c), []string{"INSERT", "COMMIT", "CLOSE"}; !reflect.DeepEqual(got, want) || s.committed != 1 {
		t.Errorf("requests %q, %d committed; want %q", got, s.committed, want)
	}

	s = &insertServer{}
	c = startInsert(t, s, false)
	if _, err := c.ExecContext(context.Background(), text, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := s.stop(c), []string{"INSERT", "CLOSE"}; !reflect.DeepEqual(got, want) || s.committed != 0 {
		t.Errorf("in a transaction: requests %q, %d committed; want %q", got, s.committed, want)
	}
}

// If the COMMIT of such a text fails, Exec fails, with an error on which
// database/sql does not run the text again, and the connection is retired, so
// that the open transaction ends.
func TestAutocommittedTextWhoseCommitFails(t *testing.T) {
	for _, answer := range []insertAnswer{answerOtherError, answerMalformed, answerNothing, closeInstead} {
		s := &insertServer{answer: func(r string) insertAnswer {
			if r == "COMMIT" {
				return answer
			}
			return answerNormally
		}}
		c := startInsert(t, s, true)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		if answer == answerNothing {
			cancel()
			ctx, cancel = context.WithTimeout(context.Background(), 50*time.Millisecond)
		}
		_, err := c.ExecContext(ctx, oneInsert+"; SELECT 1", nil)
		if err == nil || errors.Is(err, driver.ErrBadConn) || !strings.Contains(err.Error(), "the statements ran, but committing them") ||
			(answer == answerNothing) != errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("answer %d: error %v", answer, err)
		}
		if c.IsValid() {
			t.Errorf("answer %d: the connection must be retired", answer)
		}
		if log := s.stop(c); count(log, "INSERT") != 1 || count(log, "COMMIT") != 1 {
			t.Errorf("answer %d: requests %q", answer, log)
		}
		cancel()
	}

	// The connection is gone before the COMMIT can be sent.
	s := &insertServer{}
	c := startInsert(t, s, true)
	c.socket = &closeAtRequest{Conn: c.socket, at: FuncEndTran}
	if _, err := c.ExecContext(context.Background(), oneInsert+"; SELECT 1", nil); err == nil || errors.Is(err, driver.ErrBadConn) {
		t.Errorf("COMMIT not sent: error %v", err)
	}
}

// closeAtRequest closes the connection instead of sending the request with
// this function code.
type closeAtRequest struct {
	net.Conn
	at byte
}

func (c *closeAtRequest) Write(b []byte) (int, error) {
	if b[SizeDataLength+SizeCASInfo] == c.at {
		_ = c.Close()
	}
	return c.Conn.Write(b)
}
