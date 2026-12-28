package cubrid

import (
	"context"
	"database/sql/driver"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// This file runs INSERT and REPLACE and fills Result.LastInsertId.
//
// LAST_INSERT_ID() belongs to the session and is not reset by an INSERT that
// generates no id, so reading it afterwards can return the id of an earlier
// statement. GET_GENERATED_KEYS (FC=34) answers for one execution instead, but
// only while its transaction is open. With autocommit on, the driver therefore
// executes the INSERT with autocommit off, asks for the keys, and commits.

// insertKind says how an INSERT or REPLACE gets its rows.
type insertKind uint8

const (
	// notInsert is a text that the scan does not recognize as one INSERT.
	notInsert insertKind = iota
	// insertValues lists its rows: VALUES, SET or DEFAULT.
	insertValues
	// insertSelect takes its rows from a query.
	insertSelect
	// insertBatch is a text with more statements after the INSERT.
	insertBatch
)

// insertText is what the driver needs to know about an INSERT before it sends
// it. It decides only whether the driver asks for the generated keys, never
// what is executed: the text goes to the server unchanged.
type insertText struct {
	kind insertKind
	// shape is the text up to the list of rows, with a note of an ON DUPLICATE
	// KEY UPDATE clause. Whether the server can return the generated keys
	// depends on these parts and not on the values.
	shape string
}

var (
	errNoKeyInsertSelect = errors.New("cubrid: LastInsertId is not available for INSERT ... SELECT: " +
		"the server would return one key for each inserted row")
	errNoKeyBatch = errors.New("cubrid: LastInsertId is not available when the text holds more than one statement")
	errNoKeyText  = errors.New("cubrid: LastInsertId is not available for this statement: " +
		"the driver could not tell that it lists its rows")
	errRowsUnknown = errors.New("cubrid: the server did not report how many rows the INSERT affected")
	errNoKeyEnded  = errors.New("cubrid: LastInsertId is not available: " +
		"the transaction of the INSERT ended before its key could be read")
)

// noKeyErr is what LastInsertId returns for an INSERT whose keys the driver
// does not ask for.
func (k insertKind) noKeyErr() error {
	switch k {
	case insertSelect:
		return errNoKeyInsertSelect
	case insertBatch:
		return errNoKeyBatch
	default:
		return errNoKeyText
	}
}

// parseInsert scans sql for an INSERT or REPLACE.
func parseInsert(sql string) insertText {
	s := sqlScanner{sql: sql}
	tok := s.next()
	if !tok.is("INSERT") && !tok.is("REPLACE") {
		return insertText{}
	}
	var out insertText
	depth := 0
	for tok = s.next(); tok.kind != tokenEnd; tok = s.next() {
		switch {
		case tok.kind == '(':
			depth++
			if depth == 1 && out.kind == notInsert {
				// A column list, or a query in parentheses.
				after := s
				first := after.next()
				for first.kind == '(' {
					first = after.next()
				}
				if first.is("SELECT") || first.is("WITH") {
					out.kind = insertSelect
				}
			}
		case tok.kind == ')':
			depth--
		case depth > 0:
		case tok.kind == ';':
			if s.next().kind != tokenEnd {
				out.kind = insertBatch
			}
			return out
		case out.kind == insertValues && tok.is("DUPLICATE"):
			out.shape += " ON DUPLICATE"
		case out.kind != notInsert:
		case tok.is("VALUES"), tok.is("VALUE"), tok.is("SET"), tok.is("DEFAULT"):
			out.kind = insertValues
			out.shape = strings.TrimSpace(sql[:s.pos-len(tok.text)])
		case tok.is("SELECT"), tok.is("WITH"):
			out.kind = insertSelect
		}
	}
	return out
}

// Token kinds of sqlScanner; any other kind is the punctuation byte itself.
const (
	tokenEnd    = 0
	tokenWord   = 'w'
	tokenQuoted = 'q'
)

type sqlToken struct {
	kind byte
	text string // of a word
}

func (t sqlToken) is(keyword string) bool {
	return t.kind == tokenWord && strings.EqualFold(t.text, keyword)
}

// sqlScanner splits a statement into words, quoted tokens and punctuation, and
// skips white space and comments.
type sqlScanner struct {
	sql string
	pos int
}

func (s *sqlScanner) next() sqlToken {
	for s.pos < len(s.sql) {
		rest := s.sql[s.pos:]
		switch ch := rest[0]; {
		case ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' || ch == '\f' || ch == '\v' || ch == 0:
			s.pos++
		case strings.HasPrefix(rest, "--") || strings.HasPrefix(rest, "//"):
			s.skipPast(rest, "\n")
		case strings.HasPrefix(rest, "/*"):
			s.pos += 2
			s.skipPast(rest[2:], "*/")
		case ch == '\'' || ch == '"' || ch == '`' || ch == '[':
			return s.quoted(ch)
		case isWordByte(ch):
			end := 1
			for end < len(rest) && isWordByte(rest[end]) {
				end++
			}
			s.pos += end
			return sqlToken{tokenWord, rest[:end]}
		default:
			s.pos++
			return sqlToken{kind: ch}
		}
	}
	return sqlToken{}
}

func (s *sqlScanner) skipPast(rest, end string) {
	if i := strings.Index(rest, end); i >= 0 {
		s.pos += i + len(end)
	} else {
		s.pos = len(s.sql)
	}
}

// quoted reads a token that starts with the quote ch. A doubled closing quote
// stands for itself.
func (s *sqlScanner) quoted(ch byte) sqlToken {
	if ch == '[' {
		ch = ']'
	}
	for s.pos++; s.pos < len(s.sql); s.pos++ {
		if s.sql[s.pos] != ch {
			continue
		}
		s.pos++
		if ch == ']' || s.pos == len(s.sql) || s.sql[s.pos] != ch {
			break
		}
	}
	return sqlToken{kind: tokenQuoted}
}

func isWordByte(ch byte) bool {
	return ch == '_' || ch == '#' || ch >= 0x80 ||
		ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z'
}

// execMode is how one execution is sent.
type execMode struct {
	autoCommit bool
	// returnKeys makes the server keep the generated keys for
	// GET_GENERATED_KEYS.
	returnKeys bool
}

func (m execMode) executeFlag() byte {
	if m.returnKeys {
		return ExecuteReturnGeneratedKeys
	}
	return 0
}

// mode is how the connection executes everything but an INSERT whose keys it
// asks for.
func (c *conn) mode() execMode { return execMode{autoCommit: c.autoCommit} }

// executed is a successful execution of an INSERT.
type executed struct {
	handle     int
	generation uint64
	// ownsHandle says that the handle was opened for this execution alone.
	ownsHandle bool
	stmtType   int
	infos      []ResultInfo
}

// release closes the handle of an execution that opened one.
func (e executed) release(c *conn) {
	if e.ownsHandle && e.handle > 0 {
		c.closeQueryHandle(e.handle, e.generation)
	}
}

func rowsAffected(infos []ResultInfo) int64 {
	var affected int64
	for _, info := range infos {
		affected += int64(info.ResultCount)
	}
	return affected
}

// execResultLocked runs a statement with run and returns its Result. text
// describes the statement. The caller holds c.mu.
func (c *conn) execResultLocked(ctx context.Context, text insertText, run func(execMode) (executed, error)) (driver.Result, error) {
	if text.kind == insertValues {
		if returnsKeys, known := c.insertShapes[text.shape]; returnsKeys || !known {
			res, done, err := c.insertWithKeysLocked(text, returnsKeys, run)
			if err != nil {
				return nil, ctxErrOr(ctx, err)
			}
			if done {
				return res, nil
			}
		}
	}
	done, err := run(c.mode())
	if err != nil {
		return nil, ctxErrOr(ctx, err)
	}
	// The reply has arrived, so the request completed: return its result
	// even if ctx ended meanwhile. Only a request whose reply was still
	// outstanding returns ctx's error (above).
	res := &result{rowsAffected: rowsAffected(done.infos)}
	if done.stmtType == StmtInsert {
		if text.kind == insertValues {
			res.lastInsertID, res.lastInsertIDErr = c.fetchLastInsertID(c.mode())
		} else {
			res.lastInsertIDErr = text.kind.noKeyErr()
		}
	}
	done.release(c)
	return res, nil
}

// insertWithKeysLocked runs an INSERT that lists its rows and reads its first
// generated key, in one transaction that it commits if autocommit is on.
//
// done is false, with a nil error, if the server cannot return the keys of this
// INSERT. The driver has undone it then, and the caller runs it without asking
// and reads LAST_INSERT_ID(). That is so for a table with an INSERT trigger,
// for which CUBRID inserts row by row in the CAS. Asking for the keys there
// makes the INSERT fail for a table with reusable OIDs, the default since 11.0,
// and for a trigger that deletes the row; otherwise the row count is wrong.
//
// The answer is remembered for the connection, because every attempt uses up a
// generated value and runs the trigger once more. For such a table LastInsertId
// can still be the id of an earlier INSERT if this one generates none. known says that an INSERT of
// this shape has returned its keys before.
func (c *conn) insertWithKeysLocked(text insertText, known bool, run func(execMode) (executed, error)) (_ *result, done bool, _ error) {
	canUndo := c.autoCommit
	if !c.autoCommit && !known {
		// In some cases the server leaves the row behind when it fails the
		// INSERT, so the first one of its shape needs a savepoint.
		if err := c.execUtilityLocked("SAVEPOINT " + insertSavepoint); c.refusedByServer(err) {
			return nil, false, nil
		} else if err != nil {
			return nil, false, err
		}
		canUndo = true
	}

	ins, err := run(execMode{returnKeys: true})
	if err != nil {
		switch {
		case !c.refusedByServer(err): // not sent, or the connection is retired
		case !isKeyRefusal(err):
			if c.autoCommit {
				_ = c.undoInsertLocked() // if it fails, the connection is retired
			}
		case canUndo:
			c.rememberInsert(text, false)
			return nil, false, c.undoInsertLocked()
		default:
			c.rememberInsert(text, false)
			err = &afterRunError{"cubrid: the server can no longer return the generated keys of this INSERT, " +
				"for example because a trigger was added to the table; roll back the transaction and run it again: " + err.Error(), err}
		}
		return nil, false, err
	}

	res := &result{rowsAffected: rowsAffected(ins.infos)}
	switch {
	case c.casInfo[0] == casInfoStatusOutTran:
		res.lastInsertIDErr = errNoKeyEnded
		ins.release(c)
		return res, true, nil
	case len(ins.infos) > 1:
		res.lastInsertIDErr = errNoKeyBatch
	default:
		keys, err := c.generatedKeysLocked(ins.handle)
		switch {
		case err == nil && !keys.fromCAS:
			c.rememberInsert(text, true)
			res.lastInsertID, res.lastInsertIDErr = insertID(keys.value)
		case errors.Is(err, errKeysUnreadable):
			// The INSERT did generate a key, so LAST_INSERT_ID() is not stale.
			c.rememberInsert(text, true)
			res.lastInsertID, res.lastInsertIDErr = c.fetchLastInsertID(execMode{})
			if c.closed && c.autoCommit {
				return nil, false, c.afterRunErr(insertNotCommitted, "reading its generated key", res.lastInsertIDErr)
			}
		case c.closed && c.autoCommit:
			// The transaction ends with the connection.
			return nil, false, c.afterRunErr(insertNotCommitted, "reading its generated key", err)
		case c.closed:
			res.lastInsertIDErr = c.afterRunErr(insertRan, "reading its generated key", err)
		case canUndo:
			c.rememberInsert(text, false)
			err := c.undoInsertLocked()
			ins.release(c)
			return nil, false, err
		default:
			c.rememberInsert(text, false)
			res.lastInsertID, res.lastInsertIDErr = c.fetchLastInsertID(execMode{})
			if err == nil {
				res.rowsAffectedErr = errRowsUnknown
			}
		}
	}
	if c.autoCommit {
		if err := c.commitInsertLocked(); err != nil {
			return nil, false, err
		}
	}
	ins.release(c)
	return res, true, nil
}

// maxInsertShapes bounds insertShapes on a connection that runs ever new
// INSERTs.
const maxInsertShapes = 1000

func (c *conn) rememberInsert(text insertText, returnsKeys bool) {
	if c.insertShapes == nil || len(c.insertShapes) >= maxInsertShapes {
		c.insertShapes = make(map[string]bool)
	}
	// A copy, because the shape is a part of the text, which can be large.
	c.insertShapes[strings.Clone(text.shape)] = returnsKeys
}

// insertSavepoint is the savepoint to which an INSERT is undone in an explicit
// transaction.
const insertSavepoint = "cubrid_go_insert"

// undoInsertLocked undoes the INSERT that insertWithKeysLocked has just run: it
// rolls back to the savepoint in an explicit transaction, and rolls back the
// transaction that the driver itself opened if autocommit is on. If that
// fails, it retires the connection, which makes the server roll back.
func (c *conn) undoInsertLocked() error {
	if c.closed || c.casInfo[0] == casInfoStatusOutTran {
		return nil
	}
	var err error
	if c.autoCommit {
		var resp []byte
		if resp, err = c.roundTripBounded(WriteEndTran(TxRollback, c.casInfo)); err == nil {
			err = ParseSimpleResponse(resp)
		}
	} else {
		err = c.execUtilityLocked("ROLLBACK TO SAVEPOINT " + insertSavepoint)
	}
	if err != nil {
		c.retireTransport()
		return c.afterRunErr(insertNotCommitted, "undoing it, to run it again without asking for its key,", err)
	}
	return nil
}

// execUtilityLocked runs a statement without a result.
func (c *conn) execUtilityLocked(sql string) error {
	res, err := c.execSQL(sql)
	if err != nil {
		return err
	}
	c.closeQueryHandle(res.QueryHandle, c.generation)
	return nil
}

// What afterRunErr says about an INSERT.
const (
	insertRan = "the INSERT ran, but"
	// insertNotCommitted is for a transaction that the driver knows was not
	// committed: the server rolls it back when the connection closes.
	insertNotCommitted = "the INSERT was not committed:"
)

// refusedByServer reports whether err is an error reply that leaves the
// connection usable, as opposed to a request that was not sent or whose reply
// was lost.
func (c *conn) refusedByServer(err error) bool {
	var ce *CubridError
	return !c.closed && errors.As(err, &ce) && ce.Indicator != 0
}

// errReferenceToReusableOID is the database server error
// ER_REFERENCE_TO_NON_REFERABLE_INSTANCE.
const errReferenceToReusableOID = -983

// isKeyRefusal reports whether the server failed an INSERT only because it was
// asked to return the generated keys; see insertWithKeysLocked. The CAS code is
// what a trigger that deletes the row leads to; it also stands for a plan that
// is no longer valid.
func isKeyRefusal(err error) bool {
	var ce *CubridError
	if !errors.As(err, &ce) {
		return false
	}
	if ce.Indicator == dbmsErrorIndicator {
		return ce.Code == errReferenceToReusableOID
	}
	return ce.Indicator == casErrorIndicator && (ce.Code == casErStmtPooling || ce.Code == casErStmtPoolingLegacy)
}

// commitInsertLocked commits an INSERT that ran with autocommit off on a
// connection whose autocommit is on. A refused commit returns the server's
// error unchanged, as the INSERT itself did when the server committed it.
func (c *conn) commitInsertLocked() error {
	resp, err := c.roundTripBounded(WriteEndTran(TxCommit, c.casInfo))
	if errors.Is(err, driver.ErrBadConn) { // nothing was sent
		return c.afterRunErr(insertNotCommitted, "sending COMMIT", err)
	}
	if err != nil {
		return c.afterRunErr(insertRan, "committing it", err)
	}
	if err := ParseSimpleResponse(resp); err != nil {
		// The session may still hold the open transaction.
		c.retireTransport()
		if errors.Is(err, errMalformedReply) {
			return c.afterRunErr(insertRan, "committing it", fmt.Errorf("%w; execution outcome unknown and unsafe to retry", err))
		}
		return err
	}
	return nil
}

// generatedKeysLocked asks for the keys that the execution of handle generated
// (GET_GENERATED_KEYS, FC=34). A lost or malformed reply retires the
// connection.
func (c *conn) generatedKeysLocked(handle int) (*generatedKeys, error) {
	resp, err := c.roundTripBounded(writeGetGeneratedKeys(handle, c.casInfo))
	if err != nil {
		return nil, err
	}
	keys, err := parseGeneratedKeys(resp)
	if err != nil {
		return nil, c.replyErr(err)
	}
	return keys, nil
}

// insertID converts an AUTO_INCREMENT value to what LastInsertId returns. A
// nil value, for a statement that generated none, is 0.
func insertID(value interface{}) (int64, error) {
	switch v := value.(type) {
	case nil:
		return 0, nil
	case int64:
		return v, nil
	case string: // NUMERIC
		id, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return 0, fmt.Errorf("cubrid: the generated key %s does not fit in an int64", v)
		}
		return id, nil
	default:
		return 0, fmt.Errorf("cubrid: the generated key has the unexpected type %T", v)
	}
}
