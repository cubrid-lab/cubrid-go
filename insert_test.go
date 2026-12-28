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
		sql   string
		kind  insertKind
		shape string
	}{
		{"INSERT INTO t VALUES (1)", insertValues, "INSERT INTO t"},
		{"insert into T (a, b) values (?, ?), (?, ?)", insertValues, "insert into T (a, b)"},
		{"INSERT t VALUE (1)", insertValues, "INSERT t"},
		{"INSERT INTO t SET a = 1", insertValues, "INSERT INTO t"},
		{"INSERT INTO t DEFAULT VALUES", insertValues, "INSERT INTO t"},
		{"REPLACE INTO t (a) VALUES (1)", insertValues, "REPLACE INTO t (a)"},
		{"\n-- a comment; with INSERT\n/* more */ // and more\nINSERT /*+ RECOMPILE */ INTO dba.t(a)VALUES(1)", insertValues,
			"-- a comment; with INSERT\n/* more */ // and more\nINSERT /*+ RECOMPILE */ INTO dba.t(a)"},
		{`INSERT INTO "My ""T" ("select") VALUES ('a;b'';', 1) ON DUPLICATE KEY UPDATE a = 2;`, insertValues, `INSERT INTO "My ""T" ("select") ON DUPLICATE`},
		{"INSERT INTO [select] (`values`) VALUES (1) ; -- done", insertValues, "INSERT INTO [select] (`values`)"},
		{"INSERT INTO 표 (a) VALUES ('값')", insertValues, "INSERT INTO 표 (a)"},
		{"INSERT INTO t (a) VALUES ((SELECT MAX(a) FROM u))", insertValues, "INSERT INTO t (a)"},
		{"INSERT INTO t (a, b) SELECT a, b FROM u", insertSelect, ""},
		{"INSERT INTO t SELECT * FROM u", insertSelect, ""},
		{"INSERT INTO t (a) (SELECT a FROM u)", insertSelect, ""},
		{"INSERT INTO t ((SELECT a FROM u) UNION (SELECT a FROM v))", insertSelect, ""},
		{"INSERT INTO t WITH c AS (SELECT 1) SELECT * FROM c", insertSelect, ""},
		{"REPLACE INTO t SELECT 1", insertSelect, ""},
		{"INSERT INTO t VALUES (1); INSERT INTO u VALUES (2)", insertBatch, "INSERT INTO t"},
		{"INSERT INTO t SELECT 1; SELECT 2", insertBatch, ""},
		{"UPDATE t SET a = 1", notInsert, ""},
		{"SELECT 'INSERT INTO t VALUES (1)'", notInsert, ""},
		{"INSERT", notInsert, ""},
		{"INSERT INTO t (", notInsert, ""},
		{"INSERT INTO 't", notInsert, ""},
		{"INSERT INTO t (a) VALUES ('", insertValues, "INSERT INTO t (a)"},
		{"/* INSERT INTO t VALUES (1)", notInsert, ""},
		{"", notInsert, ""},
	} {
		if got := parseInsert(tc.sql); got != (insertText{tc.kind, tc.shape}) {
			t.Errorf("parseInsert(%q) = %+v; want kind %d, shape %q", tc.sql, got, tc.kind, tc.shape)
		}
	}
}

// The replies below were recorded from CUBRID 11.4.7, except those that are cut
// or changed and secondOnly, which follows the CAS source.
func TestParseGeneratedKeys(t *testing.T) {
	const inTran = "\x01\xff\xff\xfb"
	oneInt := inTran + "\x00\x00\x00\x00\x15\x00\x00\x00\x01\x01\x00\x00\x00\x01" +
		"\x08\x00\x00\x00\x00\x00\x0a\x00\x00\x00\x03id\x00" +
		"\x00\x00\x00\x01\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x00\x04\x00\x00\x00\x02"
	none := inTran + "\x00\x00\x00\x00\x15\x00\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00"
	noSelect := inTran + "\x00\x00\x00\x00\x15\x00\x00\x00\x01\x01\x00\x00\x00\x00" +
		"\x00\x00\x00\x01\x00\x00\x00\x01" + strings.Repeat("\x00", SizeOID)
	// The description of the column is missing; the second row has its value.
	secondOnly := inTran + "\x00\x00\x00\x00\x15\x00\x00\x00\x02\x01\x00\x00\x00\x01" +
		"\x00\x00\x00\x02\x00\x00\x00\x01" + strings.Repeat("\x00", SizeOID) +
		"\x00\x00\x00\x02" + strings.Repeat("\x00", SizeOID) + "\x00\x00\x00\x04\x00\x00\x00\x08"
	numeric := func(v string) string {
		return inTran + "\x00\x00\x00\x00\x15\x00\x00\x00\x01\x01\x00\x00\x00\x01" +
			"\x07\x00\x00\x00\x00\x00\x26\x00\x00\x00\x03id\x00" +
			"\x00\x00\x00\x01\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00" +
			"\x00\x00\x00" + string(rune(len(v)+1)) + v + "\x00"
	}
	for name, tc := range map[string]struct {
		reply string
		want  int64
		err   string
	}{
		"one INTEGER key":              {reply: oneInt, want: 2},
		"no key":                       {reply: none, want: 0},
		"NUMERIC key":                  {reply: numeric("41"), want: 41},
		"NUMERIC key beyond int64":     {reply: numeric("100000000000000000000"), err: "100000000000000000000 does not fit in an int64"},
		"no SELECT privilege":          {reply: noSelect, err: "without their values"},
		"only the second row readable": {reply: secondOnly, err: "without their values"},
		"cut in the value":             {reply: oneInt[:len(oneInt)-2], err: "without their values"},
		"a huge column count":          {reply: oneInt[:14] + "\x7f\xff\xff\xff" + oneInt[18:], err: "without their values"},
		"a row count without rows":     {reply: none[:9] + "\x00\x00\x00\x05" + none[13:], err: "malformed"},
		"a negative number of rows":    {reply: none[:9] + "\xff\xff\xff\xff" + none[13:], err: "malformed"},
		"an error reply":               {reply: inTran + "\xff\xff\xff\xff\xff\xff\xfc\x10no\x00", err: "no"},
		"only the CAS_INFO":            {reply: inTran, err: "malformed"},
	} {
		keys, err := parseGeneratedKeys([]byte(tc.reply))
		var got int64
		if err == nil {
			got, err = insertID(keys.value)
		}
		if tc.err == "" && (err != nil || got != tc.want) {
			t.Errorf("%s: %d, %v; want %d", name, got, err, tc.want)
		}
		if tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%s: error %v; want %q", name, err, tc.err)
		}
	}
}

// insertServer answers one session like a CUBRID CAS does for an INSERT, and
// keeps account of what is committed: an execution with the autocommit flag is
// committed at once, any other by END_TRAN, and what is still open is lost
// when the connection closes.
type insertServer struct {
	stmtType byte
	keys     []int64 // the generated keys; the session's last id becomes the first
	rows     int32   // affected rows
	lastID   int64
	// keyError is the error of an EXECUTE that asks for the keys.
	keyError *[2]int32
	// leavesRow keeps the row of a failed EXECUTE in the transaction.
	leavesRow bool
	// execError is the error of every EXECUTE.
	execError *[2]int32
	// refuse is the error reply to a function code.
	refuse map[byte][2]int32
	// withoutValues leaves the values out of the generated keys.
	withoutValues bool
	// malformed cuts the reply to this function code short.
	malformed byte
	// fromCAS answers as when the CAS inserts row by row.
	fromCAS bool
	// drop closes the socket after it has read this function code, stall
	// leaves the function code unanswered, and handled closes the socket after
	// the request has taken effect, without a reply.
	drop, stall, handled byte
	dropLastID           bool // the same as drop for SELECT LAST_INSERT_ID()
	// before runs before the reply to a request is written.
	before func(fc byte)

	log []string
	// pending counts the INSERTs of the open transaction, and saved how many
	// of them the savepoint keeps.
	pending, saved, committed int
	executed                  int
	inTran                    bool
	done                      chan struct{}
}

func (s *insertServer) serve(nc net.Conn) {
	defer close(s.done)
	defer func() { _ = nc.Close() }()
	errorBody := func(e [2]int32) []byte {
		w := newPacketWriter()
		w.writeInt(e[0])
		w.writeInt(e[1])
		w.writeRawBytes([]byte("refused\x00"))
		return w.toBytes()
	}
	info := func() []byte {
		w := newPacketWriter()
		w.writeInt(s.rows)
		w.writeByte(0)
		w.writeInt(1)
		w.writeByte(s.stmtType)
		w.writeInt(s.rows)
		w.writeRawBytes(make([]byte, SizeOID+2*SizeInt))
		w.writeByte(0)
		w.writeInt(0)
		return w.toBytes()
	}
	execute := func(name string, autoCommit bool, flag byte, prefix []byte) []byte {
		if autoCommit {
			name += " autocommit"
		}
		if flag&ExecuteReturnGeneratedKeys != 0 {
			name += " keys"
		}
		s.log = append(s.log, name)
		failure := s.execError
		if flag&ExecuteReturnGeneratedKeys != 0 && s.keyError != nil {
			failure = s.keyError
		}
		s.inTran = !autoCommit
		if failure != nil {
			if s.leavesRow {
				s.pending++
			}
			return errorBody(*failure)
		}
		if len(s.keys) > 0 {
			s.lastID = s.keys[0]
		}
		s.executed++
		if s.pending++; autoCommit {
			s.committed, s.pending = s.committed+s.pending, 0
		}
		return append(prefix, info()...)
	}
	for {
		fc, body, err := readRequest(nc)
		if err != nil {
			return
		}
		if fc == s.drop {
			s.log = append(s.log, "dropped")
			return
		}
		if fc == s.stall {
			continue
		}
		var reply []byte
		switch fc {
		case FuncCheckCas:
			reply = nil
		case FuncPrepare:
			s.log = append(s.log, "PREPARE")
			reply = noColumnPrepareBody(1, s.stmtType)
			n := int(binary.BigEndian.Uint32(body[:4]))
			binary.BigEndian.PutUint32(reply[9:13], uint32(strings.Count(string(body[4:4+n]), "?")))
		case FuncExecute:
			reply = execute("EXECUTE", executeAutoCommits(body), body[3*SizeInt], nil)
		case FuncPrepareAndExecute:
			n := int(binary.BigEndian.Uint32(body[8:12]))
			sql, args := string(body[12:12+n-1]), body[12+n:]
			switch sql {
			case "SELECT LAST_INSERT_ID()":
				if s.dropLastID {
					return
				}
				entry := "LAST_INSERT_ID"
				if args[9] == 1 { // the SELECT ends the transaction
					entry += " autocommit"
					s.committed, s.pending, s.inTran = s.committed+s.pending, 0, false
				}
				s.log = append(s.log, entry)
				reply = lastInsertIDResponsePacket(s.lastID)[SizeDataLength+SizeCASInfo:]
			case "SAVEPOINT cubrid_go_insert", "ROLLBACK TO SAVEPOINT cubrid_go_insert":
				if s.log = append(s.log, sql); sql[0] == 'S' {
					s.saved = s.pending
				} else {
					s.pending = s.saved
				}
				s.inTran = true
				reply = append(noColumnPrepareBody(2, StmtUpdate), oneRowAffectedBody(StmtUpdate)...)
			}
			if reply != nil {
				break
			}
			reply = execute("PREPARE_AND_EXECUTE", args[9] == 1, args[14], noColumnPrepareBody(1, s.stmtType))
		case FuncGetGeneratedKeys:
			s.log = append(s.log, "GET_GENERATED_KEYS")
			if reply = generatedKeysBody(s.fromCAS, s.keys...); s.withoutValues {
				binary.BigEndian.PutUint32(reply[SizeInt+SizeByte+SizeInt+SizeByte:], 0) // column count
			}
		case FuncEndTran:
			switch body[4] {
			case TxCommit:
				s.log = append(s.log, "COMMIT")
				if _, refused := s.refuse[fc]; !refused {
					s.committed += s.pending
				}
			case TxRollback:
				s.log = append(s.log, "ROLLBACK")
			}
			s.pending, s.inTran = 0, false
			reply = make([]byte, SizeInt)
		case FuncCloseReqHandle:
			s.log = append(s.log, "CLOSE")
			reply = make([]byte, SizeInt)
		default:
			reply = make([]byte, SizeInt)
		}
		if fc == s.handled {
			return
		}
		if e, refused := s.refuse[fc]; refused {
			reply = errorBody(e)
		}
		if fc == s.malformed {
			reply = reply[:2]
		}
		if s.before != nil {
			s.before(fc)
		}
		packet := outTranPacket(reply)
		if s.inTran {
			packet = activePacket(reply)
		}
		if _, err := nc.Write(packet); err != nil {
			return
		}
	}
}

// generatedKeysBody is the body of a GET_GENERATED_KEYS reply with one BIGINT
// column.
func generatedKeysBody(fromCAS bool, keys ...int64) []byte {
	w := newPacketWriter()
	w.writeInt(0)
	if fromCAS {
		w.writeByte(StmtInsert)
	} else {
		w.writeByte(StmtSelect)
	}
	w.writeInt(int32(len(keys)))
	w.writeByte(1)
	if len(keys) == 0 {
		w.writeInt(0)
		w.writeInt(0)
		return w.toBytes()
	}
	w.writeInt(1)
	w.writeByte(TypeBigInt)
	w.writeShort(0)
	w.writeInt(19)
	w.writeNullTermString("id")
	w.writeInt(int32(len(keys)))
	for i, key := range keys {
		w.writeInt(int32(i + 1))
		w.writeRawBytes(make([]byte, SizeOID))
		w.writeInt(SizeLong)
		w.writeLong(key)
	}
	return w.toBytes()
}

func startInsert(t *testing.T, s *insertServer, autoCommit bool) *conn {
	t.Helper()
	if s.stmtType == 0 {
		s.stmtType = StmtInsert
	}
	if s.rows == 0 {
		s.rows = 1
	}
	client, server := net.Pipe()
	s.done = make(chan struct{})
	go s.serve(server)
	c := &conn{socket: client, autoCommit: autoCommit, defaultAutoCommit: autoCommit, protoVer: ProtoVersion}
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

// executions counts the INSERTs the server ran.
func executions(log []string) int {
	n := 0
	for _, e := range log {
		if strings.Contains(e, "EXECUTE") {
			n++
		}
	}
	return n
}

func TestInsertReturnsItsOwnKey(t *testing.T) {
	for name, exec := range insertPaths {
		for _, tc := range []struct {
			keys []int64
			want int64
		}{
			{[]int64{7}, 7},
			{[]int64{7, 8, 9}, 7},
			{nil, 0}, // not 99, the id of an earlier INSERT
		} {
			for _, autoCommit := range []bool{true, false} {
				s := &insertServer{keys: tc.keys, lastID: 99, rows: 3}
				c := startInsert(t, s, autoCommit)
				res, err := exec(context.Background(), c, oneInsert)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if id, err := res.LastInsertId(); id != tc.want || err != nil {
					t.Errorf("%s, keys %v: LastInsertId = %d, %v; want %d", name, tc.keys, id, err, tc.want)
				}
				if n, err := res.RowsAffected(); n != 3 || err != nil {
					t.Errorf("%s: RowsAffected = %d, %v; want 3", name, n, err)
				}
				log := s.stop(c)
				if want := map[bool]int{true: 1, false: 0}[autoCommit]; s.committed != want {
					t.Errorf("%s, autocommit %v: %d INSERTs committed, want %d; requests %v", name, autoCommit, s.committed, want, log)
				}
				if executions(log) != 1 {
					t.Errorf("%s: requests %v; want one execution", name, log)
				}
			}
		}
	}
}

// One INSERT costs GET_GENERATED_KEYS and COMMIT, not a second query with its
// own handle. In a transaction there is no COMMIT, and the first INSERT of its
// shape sets a savepoint.
func TestInsertRequests(t *testing.T) {
	for _, tc := range []struct {
		path       string
		autoCommit bool
		want       []string
	}{
		{"direct", true, []string{"PREPARE_AND_EXECUTE keys", "GET_GENERATED_KEYS", "COMMIT", "CLOSE"}},
		{"direct", false, []string{"SAVEPOINT cubrid_go_insert", "CLOSE", "PREPARE_AND_EXECUTE keys", "GET_GENERATED_KEYS", "CLOSE",
			"PREPARE_AND_EXECUTE keys", "GET_GENERATED_KEYS", "CLOSE"}},
		{"prepared", true, []string{"PREPARE", "EXECUTE keys", "GET_GENERATED_KEYS", "COMMIT"}},
		{"bound", true, []string{"PREPARE", "EXECUTE keys", "GET_GENERATED_KEYS", "COMMIT", "CLOSE"}},
	} {
		s := &insertServer{keys: []int64{1}}
		c := startInsert(t, s, tc.autoCommit)
		for i := 0; i < 2 && (i == 0 || !tc.autoCommit); i++ {
			if _, err := insertPaths[tc.path](context.Background(), c, oneInsert); err != nil {
				t.Fatal(err)
			}
		}
		if got := s.stop(c); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s, autocommit %v: requests %q, want %q", tc.path, tc.autoCommit, got, tc.want)
		}
	}
}

// Statements whose keys the driver does not ask for are sent as before, with
// the server's autocommit, and report no id instead of a stale one.
func TestLastInsertIdNotAsked(t *testing.T) {
	for sql, want := range map[string]error{
		"INSERT INTO t (v) SELECT 1":                         errNoKeyInsertSelect,
		"INSERT INTO t (v) VALUES (1); INSERT INTO u SELECT": errNoKeyBatch,
		"INSERT INTO t (v":                                   errNoKeyText,
	} {
		for name, exec := range insertPaths {
			s := &insertServer{keys: []int64{5}}
			c := startInsert(t, s, true)
			res, err := exec(context.Background(), c, sql)
			if name == "bound" && !strings.Contains(sql, "1") {
				continue
			}
			if err != nil {
				t.Fatalf("%s %q: %v", name, sql, err)
			}
			if id, err := res.LastInsertId(); id != 0 || !errors.Is(err, want) {
				t.Errorf("%s %q: LastInsertId = %d, %v; want %v", name, sql, id, err, want)
			}
			if n, _ := res.RowsAffected(); n != 1 {
				t.Errorf("%s %q: RowsAffected = %d", name, sql, n)
			}
			log := strings.Join(s.stop(c), ", ")
			if !strings.Contains(log, "EXECUTE autocommit") || strings.Contains(log, "KEYS") || strings.Contains(log, "COMMIT,") {
				t.Errorf("%s %q: requests %s", name, sql, log)
			}
		}
	}
	// Other statements have no id and no error, as before.
	s := &insertServer{stmtType: StmtUpdate}
	c := startInsert(t, s, true)
	res, err := c.ExecContext(context.Background(), "UPDATE t SET v = 1", nil)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := res.LastInsertId(); id != 0 || err != nil {
		t.Errorf("LastInsertId of an UPDATE = %d, %v", id, err)
	}
}

// An INSERT that fails is rolled back, because autocommit off leaves its
// transaction open, and the caller gets the server's error as it was.
func TestFailedInsertIsRolledBack(t *testing.T) {
	duplicate := &[2]int32{dbmsErrorIndicator, -670}
	for name, exec := range insertPaths {
		for _, autoCommit := range []bool{true, false} {
			s := &insertServer{execError: duplicate}
			c := startInsert(t, s, autoCommit)
			_, err := exec(context.Background(), c, oneInsert)
			if ie, ok := err.(*IntegrityError); !ok || ie.Error() != "cubrid: [-670] refused" {
				t.Fatalf("%s: error = %T %v; want the IntegrityError of the server", name, err, err)
			}
			if !c.IsValid() {
				t.Errorf("%s: the connection must stay usable", name)
			}
			log := s.stop(c)
			if rolledBack := log[len(log)-1] == "ROLLBACK" || strings.Contains(strings.Join(log, ","), "ROLLBACK,CLOSE"); rolledBack != autoCommit {
				t.Errorf("%s, autocommit %v: requests %v", name, autoCommit, log)
			}
			if executions(log) != 1 {
				t.Errorf("%s: requests %v; want one execution", name, log)
			}
		}
	}
}

// If the rollback is refused or lost, the connection must not be used again.
func TestFailedInsertWhoseRollbackFails(t *testing.T) {
	for name, s := range map[string]*insertServer{
		"refused": {refuse: map[byte][2]int32{FuncEndTran: {-1, -1}}},
		"lost":    {drop: FuncEndTran},
	} {
		s.execError = &[2]int32{dbmsErrorIndicator, -670}
		c := startInsert(t, s, true)
		_, err := c.ExecContext(context.Background(), oneInsert, nil)
		if ie := (*IntegrityError)(nil); !errors.As(err, &ie) {
			t.Errorf("%s: error = %v; want the server's", name, err)
		}
		if c.IsValid() {
			t.Errorf("%s: the connection may hold an open transaction and must be retired", name)
		}
	}
}

// keyRefusals are the ways in which the server does not return the keys of an
// INSERT that is fine otherwise.
var keyRefusals = map[string]func(*insertServer){
	"reusable OID": func(s *insertServer) { s.keyError = &[2]int32{dbmsErrorIndicator, errReferenceToReusableOID} },
	"reusable OID, row left behind": func(s *insertServer) {
		s.keyError, s.leavesRow = &[2]int32{dbmsErrorIndicator, errReferenceToReusableOID}, true
	},
	"deleted row":     func(s *insertServer) { s.keyError = &[2]int32{casErrorIndicator, casErStmtPoolingLegacy} },
	"inserted by CAS": func(s *insertServer) { s.fromCAS = true },
	"refused":         func(s *insertServer) { s.refuse = map[byte][2]int32{FuncGetGeneratedKeys: {dbmsErrorIndicator, 0}} },
}

// If the server cannot return the keys, the driver undoes that attempt, runs
// the INSERT without asking, and does not ask again for an INSERT of the shape.
func TestInsertWhoseKeysAreRefused(t *testing.T) {
	for reason, setup := range keyRefusals {
		for name, exec := range insertPaths {
			for _, autoCommit := range []bool{true, false} {
				s := &insertServer{keys: []int64{5}, lastID: 99}
				setup(s)
				c := startInsert(t, s, autoCommit)
				for i := 0; i < 2; i++ {
					res, err := exec(context.Background(), c, oneInsert)
					if err != nil {
						t.Fatalf("%s, %s: %v", reason, name, err)
					}
					if id, err := res.LastInsertId(); id != 5 || err != nil {
						t.Errorf("%s, %s: LastInsertId = %d, %v; want 5", reason, name, id, err)
					}
				}
				if !autoCommit {
					if err := (&tx{conn: c}).Commit(); err != nil {
						t.Fatal(err)
					}
				}
				log := s.stop(c)
				if s.committed != 2 {
					t.Errorf("%s, %s, autocommit %v: %d INSERTs committed, want 2; requests %q", reason, name, autoCommit, s.committed, log)
				}
				asked := strings.Count(strings.Join(log, ","), "keys")
				// A prepared statement first prepares again when its plan is reported as invalid.
				if asked != 1 && (asked != 2 || reason != "deleted row") {
					t.Errorf("%s, %s: asked for the keys %d times; requests %q", reason, name, asked, log)
				}
			}
		}
	}
}

// If the reply counts the keys and leaves out their values, the INSERT did
// generate one, so LAST_INSERT_ID() is right. The driver reads it before the
// commit and goes on asking for the keys.
func TestInsertWhoseKeysHaveNoValues(t *testing.T) {
	for name, exec := range insertPaths {
		for _, autoCommit := range []bool{true, false} {
			s := &insertServer{keys: []int64{5}, lastID: 99, withoutValues: true}
			c := startInsert(t, s, autoCommit)
			for i := 0; i < 2; i++ {
				res, err := exec(context.Background(), c, oneInsert)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if id, err := res.LastInsertId(); id != 5 || err != nil {
					t.Errorf("%s: LastInsertId = %d, %v; want 5", name, id, err)
				}
			}
			log := strings.Join(s.stop(c), ", ")
			if s.executed != 2 || autoCommit && s.committed != 2 || strings.Count(log, "GET_GENERATED_KEYS, LAST_INSERT_ID, CLOSE") != 2 {
				t.Errorf("%s, autocommit %v: committed %d; requests %s", name, autoCommit, s.committed, log)
			}
		}
	}
	s := &insertServer{keys: []int64{5}, withoutValues: true, dropLastID: true}
	c := startInsert(t, s, true)
	_, err := c.ExecContext(context.Background(), oneInsert, nil)
	if err == nil || errors.Is(err, driver.ErrBadConn) || !strings.Contains(err.Error(), "was not committed") {
		t.Errorf("connection lost at LAST_INSERT_ID(): error %v; want one that says the INSERT was not committed", err)
	}
}

// Once an INSERT has returned its keys, a transaction sets no savepoint for it.
// If the server fails it later because of the keys, the row may be left in the
// transaction, so the driver must not run it again by itself.
func TestInsertWhoseKeysAreRefusedLater(t *testing.T) {
	for reason, setup := range keyRefusals {
		s := &insertServer{keys: []int64{5}, lastID: 99}
		c := startInsert(t, s, false)
		c.rememberInsert(parseInsert(oneInsert), true)
		setup(s)
		res, err := c.ExecContext(context.Background(), oneInsert, nil)
		if s.keyError != nil {
			var ce *CubridError
			if !errors.As(err, &ce) || int32(ce.Code) != s.keyError[1] || !strings.Contains(err.Error(), "roll back the transaction") {
				t.Errorf("%s: error = %v; want the server's, with what to do", reason, err)
			}
		} else {
			if err != nil {
				t.Fatalf("%s: %v", reason, err)
			}
			if id, err := res.LastInsertId(); id != 5 || err != nil {
				t.Errorf("%s: LastInsertId = %d, %v; want 5", reason, id, err)
			}
			if n, err := res.RowsAffected(); s.fromCAS == (err == nil) || !s.fromCAS && n != 1 {
				t.Errorf("%s: RowsAffected = %d, %v", reason, n, err)
			}
		}
		if _, err := c.ExecContext(context.Background(), oneInsert, nil); err != nil {
			t.Errorf("%s: the next INSERT: %v", reason, err)
		}
		if log := s.stop(c); executions(log) != 2 {
			t.Errorf("%s: requests %q; want each INSERT once", reason, log)
		}
	}
}

// Whatever fails and whenever, the caller must be able to trust the result:
// success means committed once, the text "was not committed" means not
// committed, and driver.ErrBadConn, on which database/sql repeats the
// statement, never follows an execution.
func TestInsertFailurePoints(t *testing.T) {
	type outcome int
	const (
		success outcome = iota
		notCommitted
		unknown
		serverError
	)
	for _, tc := range []struct {
		name      string
		server    insertServer
		want      outcome
		committed int
	}{
		{"key request lost", insertServer{drop: FuncGetGeneratedKeys}, notCommitted, 0},
		{"key reply malformed", insertServer{malformed: FuncGetGeneratedKeys}, notCommitted, 0},
		{"key request unanswered", insertServer{stall: FuncGetGeneratedKeys}, notCommitted, 0},
		{"COMMIT lost before it ran", insertServer{drop: FuncEndTran}, unknown, 0},
		{"COMMIT reply lost", insertServer{handled: FuncEndTran}, unknown, 1},
		{"COMMIT reply malformed", insertServer{malformed: FuncEndTran}, unknown, 1},
		{"COMMIT unanswered", insertServer{stall: FuncEndTran}, unknown, 0},
		{"COMMIT refused", insertServer{refuse: map[byte][2]int32{FuncEndTran: {dbmsErrorIndicator, -670}}}, serverError, 0},
		{"CLOSE lost", insertServer{drop: FuncCloseReqHandle}, success, 1},
	} {
		for path, exec := range insertPaths {
			t.Run(tc.name+"/"+path, func(t *testing.T) {
				s := tc.server
				s.keys = []int64{5}
				c := startInsert(t, &s, true)
				c.readTimeout = 100 * time.Millisecond // for the unanswered requests
				_, err := exec(context.Background(), c, oneInsert)
				log := s.stop(c)
				if s.committed != tc.committed || executions(log) != 1 {
					t.Errorf("committed %d times after %v; want %d and one execution", s.committed, log, tc.committed)
				}
				if errors.Is(err, driver.ErrBadConn) {
					t.Fatalf("driver.ErrBadConn after the INSERT ran: %v", err)
				}
				switch tc.want {
				case success:
					if err != nil {
						t.Fatalf("error = %v; the INSERT is committed", err)
					}
					return
				case notCommitted:
					if err == nil || !strings.Contains(err.Error(), "was not committed") {
						t.Errorf("error = %v; want one that says the INSERT was not committed", err)
					}
				case unknown:
					if err == nil || strings.Contains(err.Error(), "was not committed") || !strings.Contains(err.Error(), "unknown") {
						t.Errorf("error = %v; want one that says the outcome is unknown", err)
					}
				case serverError:
					if _, ok := err.(*IntegrityError); !ok {
						t.Errorf("error = %T %v; want the server's error", err, err)
					}
				}
				if c.IsValid() {
					t.Error("the connection must be retired")
				}
			})
		}
	}
}

// In an explicit transaction the INSERT stays part of it, so Exec succeeds
// and only LastInsertId reports that the key could not be read.
func TestInsertKeyLostInTransaction(t *testing.T) {
	s := &insertServer{drop: FuncGetGeneratedKeys}
	c := startInsert(t, s, false)
	res, err := c.ExecContext(context.Background(), oneInsert, nil)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := res.LastInsertId(); err == nil || errors.Is(err, driver.ErrBadConn) {
		t.Errorf("LastInsertId = %d, %v; want an error that is not driver.ErrBadConn", id, err)
	}
	if err := (&tx{conn: c}).Commit(); err == nil {
		t.Error("Commit succeeded on a lost session")
	}
}

// Canceling the context at any step ends the call with the context's error,
// and what the error says about the INSERT is true.
func TestInsertCanceledAtEachStep(t *testing.T) {
	for _, tc := range []struct {
		during byte
		text   string // in the error
	}{
		{FuncPrepareAndExecute, ""},
		{FuncGetGeneratedKeys, "was not committed"},
		{FuncEndTran, "unknown"},
	} {
		t.Run(fmt.Sprintf("FC%d", tc.during), func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s := &insertServer{keys: []int64{5}}
			s.before = func(fc byte) {
				if fc == tc.during {
					cancel()
					time.Sleep(50 * time.Millisecond) // the driver stops waiting for the reply
				}
			}
			c := startInsert(t, s, true)
			_, err := c.ExecContext(ctx, oneInsert, nil)
			if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), tc.text) {
				t.Errorf("error = %v; want context.Canceled and %q", err, tc.text)
			}
			if c.IsValid() {
				t.Error("the connection must be retired")
			}
			log := s.stop(c)
			if want := map[bool]int{true: 1, false: 0}[tc.during == FuncEndTran]; s.committed != want {
				t.Errorf("committed %d times, want %d; requests %v", s.committed, want, log)
			}
		})
	}
}

// A context that ends between two requests stops the INSERT before its
// commit. Nothing was sent then, but the INSERT ran, so the error must not be
// driver.ErrBadConn.
func TestInsertCanceledBetweenRequests(t *testing.T) {
	for _, last := range []byte{FuncPrepareAndExecute, FuncGetGeneratedKeys} {
		ctx, cancel := context.WithCancel(context.Background())
		s := &insertServer{keys: []int64{5}}
		c := startInsert(t, s, true)
		c.socket = &expireAfterReply{Conn: c.socket, after: last, expire: cancel}
		_, err := c.ExecContext(ctx, oneInsert, nil)
		if !errors.Is(err, context.Canceled) || errors.Is(err, driver.ErrBadConn) || !strings.Contains(err.Error(), "was not committed") {
			t.Errorf("after FC%d: error = %v; want context.Canceled and that the INSERT was not committed", last, err)
		}
		if s.stop(c); s.committed != 0 {
			t.Errorf("after FC%d: the INSERT was committed", last)
		}
		cancel()
	}
}

// expireAfterReply cancels the context after the reply to one function code
// has been read and refuses the next write, as an expired socket does.
type expireAfterReply struct {
	net.Conn
	after   byte
	expire  func()
	expired bool
	armed   bool
}

func (e *expireAfterReply) Write(b []byte) (int, error) {
	if e.armed {
		e.expired = true
		e.expire()
	}
	if e.expired {
		return 0, errors.New("i/o timeout")
	}
	e.armed = b[SizeDataLength+SizeCASInfo] == e.after
	return e.Conn.Write(b)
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
