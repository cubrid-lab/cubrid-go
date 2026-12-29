package cubrid

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// This file fills Result.LastInsertId after an INSERT or REPLACE.
//
// LAST_INSERT_ID() belongs to the session, and an INSERT that generates no key
// leaves the id of an earlier one there. So after an INSERT the driver reads
// the id together with the columns of the table, and decides from the statement
// whether the id can be its own. All of this happens after the INSERT and never
// changes how the INSERT runs. The CAS could return the keys itself
// (GET_GENERATED_KEYS), but only for an INSERT that is executed in another way:
// it fails on a table with an INSERT trigger, and an INSERT with autocommit on
// would have to be committed by the driver.

// insertKind says how an INSERT or REPLACE gets its rows.
type insertKind uint8

const (
	// notInsert is a text that the scan does not recognize as one INSERT.
	notInsert insertKind = iota
	// insertValues lists its rows: VALUES (...), (...).
	insertValues
	// insertSet has one row, given as SET column = value, ...
	insertSet
	// insertDefault has one row of default values.
	insertDefault
	// insertSelect takes its rows from a query.
	insertSelect
	// insertBatch is a text with more statements after the INSERT.
	insertBatch
)

// insertText is what the driver reads from the text of an INSERT.
type insertText struct {
	kind insertKind
	// table is the name of the table as the statement writes it, or "" if the
	// scan does not recognize it.
	table string
	// remote says that the table belongs to another server (table@server).
	remote bool
	// columns is the column list, or nil if the statement has none.
	columns []string
	// upsert says that the statement has ON DUPLICATE KEY UPDATE.
	upsert bool
	// values stands before the first value.
	values sqlScanner
}

var (
	errNoKeyInsertSelect = errors.New("cubrid: LastInsertId is not available: the AUTO_INCREMENT column " +
		"or the rows to update come from a query, so the driver cannot tell whether a key was generated")
	errNoKeyBatch = errors.New("cubrid: LastInsertId is not available when the text holds more than one statement")
	errNoKeyText  = errors.New("cubrid: LastInsertId is not available for this statement: " +
		"the driver could not read it as an INSERT")
	errNoKeyEscapes = errors.New("cubrid: LastInsertId is not available: the driver cannot tell whether the backslash " +
		"in \\' or \\\" escapes the quote")
	errKeySessionLost = errors.New("the connection was lost before the key was read")
)

// parseInsert scans sql for an INSERT or REPLACE. escapes says that the session
// reads a backslash in a string as an escape.
func parseInsert(sql string, escapes bool) (insertText, error) {
	s := sqlScanner{sql: sql, escapes: escapes}
	ins := scanInsert(&s)
	if s.unclear {
		return insertText{}, errNoKeyEscapes
	}
	return ins, nil
}

func scanInsert(s *sqlScanner) insertText {
	tok := s.next()
	if !tok.is("INSERT") && !tok.is("REPLACE") {
		return insertText{}
	}
	var out insertText
	tok = out.parseTable(s)
	depth := 0
	for ; tok.kind != tokenEnd; tok = s.next() {
		switch {
		case tok.kind == '(':
			if depth == 0 && out.kind == notInsert {
				// A column list, or a query in parentheses.
				after := *s
				first := after.next()
				for first.kind == '(' {
					first = after.next()
				}
				if first.is("SELECT") || first.is("WITH") {
					out.kind = insertSelect
				} else if out.columns == nil {
					out.columns = s.columnList()
					continue
				}
			}
			depth++
		case tok.kind == ')':
			depth--
		case depth > 0:
		case tok.kind == ';':
			for tok.kind == ';' {
				tok = s.next()
			}
			if tok.kind != tokenEnd {
				out.kind = insertBatch
			}
			return out
		case out.kind != notInsert:
			out.upsert = out.upsert || tok.is("DUPLICATE")
		case tok.is("VALUES"), tok.is("VALUE"):
			out.kind, out.values = insertValues, *s
		case tok.is("SET"):
			out.kind, out.values = insertSet, *s
		case tok.is("DEFAULT"):
			out.kind = insertDefault
		case tok.is("SELECT"), tok.is("WITH"):
			out.kind = insertSelect
		case tok.kind != '@' && !out.remote:
			out.table = "" // not a syntax that the scan knows
		}
	}
	return out
}

// parseTable reads the name of the table: [INTO] [ONLY] [owner.]name[@server].
// It returns the first token after the name.
func (t *insertText) parseTable(s *sqlScanner) sqlToken {
	tok := s.next()
	for tok.is("INTO") || tok.is("ONLY") {
		tok = s.next()
	}
	start := tok.pos
	for tok.kind == tokenWord || tok.kind == tokenQuoted {
		end := s.pos
		if tok = s.next(); tok.kind != '.' {
			t.table = s.sql[start:end]
			t.remote = tok.kind == '@'
			break
		}
		tok = s.next()
	}
	return tok
}

// generatesKey reports whether the statement, which affected rows of a table
// with this layout, made the server generate a key. args are the values of its
// parameters.
//
// A value that is an expression counts as a value of the caller. An upsert of
// several rows that updated some of them counts as one without a key: the id of
// the session can then be one that was generated for a row that was updated.
func (t insertText) generatesKey(layout *tableLayout, args []driver.Value, affected int64) (bool, error) {
	if !slices.Contains(layout.auto, true) {
		return false, nil
	}
	columns := t.columns
	if columns == nil && t.kind != insertSet {
		columns = layout.columns
	}
	// omitted says that the server generates a key for each row, because the
	// statement does not name an AUTO_INCREMENT column.
	omitted := t.kind == insertDefault
	for i, auto := range layout.auto {
		if auto && t.kind != insertSet && !containsFold(columns, layout.columns[i]) {
			omitted = true
		}
	}

	rows, generated := int64(0), omitted
	switch t.kind {
	case insertDefault:
		rows = 1
	case insertSelect:
		if t.upsert || !omitted {
			return false, errNoKeyInsertSelect
		}
		return true, nil
	case insertSet:
		rows = 1
		s, params := t.values, 0
		var named []string
		for end := byte(','); end == ','; {
			column := s.next().text
			s.next() // =
			var null bool
			null, end = s.value(args, &params)
			if !null {
				named = append(named, column)
			}
		}
		for i, auto := range layout.auto {
			generated = generated || auto && !containsFold(named, layout.columns[i])
		}
	default:
		s, params := t.values, 0
		for s.next().kind == '(' {
			rows++
			for i, end := 0, byte(','); end == ','; i++ {
				var null bool
				null, end = s.value(args, &params)
				generated = generated || null && i < len(columns) && layout.isAuto(columns[i])
			}
			if s.next().kind != ',' {
				break
			}
		}
	}
	// An upsert counts an inserted row as 1 and an updated row as 2.
	return generated && (!t.upsert || affected == rows), nil
}

func containsFold(names []string, name string) bool {
	return slices.ContainsFunc(names, func(s string) bool { return strings.EqualFold(s, name) })
}

// Token kinds of sqlScanner; any other kind is the punctuation byte itself.
const (
	tokenEnd    = 0
	tokenWord   = 'w'
	tokenQuoted = 'q'
)

type sqlToken struct {
	kind byte
	pos  int    // where it starts
	text string // of a word, or what the quotes hold
}

func (t sqlToken) is(keyword string) bool {
	return t.kind == tokenWord && strings.EqualFold(t.text, keyword)
}

// sqlScanner splits a statement into words, quoted tokens and punctuation, and
// skips white space and comments.
type sqlScanner struct {
	sql string
	pos int
	// escapes says that a backslash in a string takes the character after it as
	// it is, as in a session with no_backslash_escapes=no. By default it is an
	// ordinary character.
	escapes bool
	// unclear is set after a \" between double quotes if escapes is set. It
	// ends a name, but not a string, and which of the two double quotes hold is
	// a parameter of the server (ansi_quotes).
	unclear bool
}

func (s *sqlScanner) next() sqlToken {
	for s.pos < len(s.sql) {
		start, rest := s.pos, s.sql[s.pos:]
		switch ch := rest[0]; {
		case ch == ' ' || ch == '\t' || ch == '\n' || ch == '\r' || ch == '\f' || ch == '\v' || ch == 0:
			s.pos++
		case strings.HasPrefix(rest, "--") || strings.HasPrefix(rest, "//"):
			s.skipLine(rest)
		case strings.HasPrefix(rest, "/*"):
			s.pos += 2
			s.skipPast(rest[2:], "*/")
		case ch == '\'' || ch == '"' || ch == '`' || ch == '[':
			return sqlToken{tokenQuoted, start, s.quoted(ch)}
		case isWordByte(ch):
			end := 1
			for end < len(rest) && isWordByte(rest[end]) {
				end++
			}
			s.pos += end
			return sqlToken{tokenWord, start, rest[:end]}
		default:
			s.pos++
			return sqlToken{kind: ch, pos: start}
		}
	}
	return sqlToken{pos: s.pos}
}

// skipLine skips a line comment. For the server a carriage return ends it too.
func (s *sqlScanner) skipLine(rest string) {
	if i := strings.IndexAny(rest, "\r\n"); i >= 0 {
		s.pos += i + 1
	} else {
		s.pos = len(s.sql)
	}
}

func (s *sqlScanner) skipPast(rest, end string) {
	if i := strings.Index(rest, end); i >= 0 {
		s.pos += i + len(end)
	} else {
		s.pos = len(s.sql)
	}
}

// quoted reads a token that starts with the quote ch and returns what the
// quotes hold. A doubled closing quote stands for itself. Backslashes stay in
// the text, which matters only for names.
func (s *sqlScanner) quoted(ch byte) string {
	if ch == '[' {
		ch = ']'
	}
	s.pos++
	start, end := s.pos, len(s.sql)
	for ; s.pos < len(s.sql); s.pos++ {
		if s.escapes && s.sql[s.pos] == '\\' && (ch == '\'' || ch == '"') && s.pos+1 < len(s.sql) {
			s.pos++
			s.unclear = s.unclear || ch == '"' && s.sql[s.pos] == '"'
			continue
		}
		if s.sql[s.pos] != ch {
			continue
		}
		s.pos++
		if ch == ']' || s.pos == len(s.sql) || s.sql[s.pos] != ch {
			end = s.pos - 1
			break
		}
	}
	return strings.ReplaceAll(s.sql[start:end], string([]byte{ch, ch}), string([]byte{ch}))
}

// columnList reads a list of names up to its closing parenthesis.
func (s *sqlScanner) columnList() []string {
	names := []string{}
	for tok := s.next(); tok.kind != ')' && tok.kind != tokenEnd; tok = s.next() {
		if tok.kind == tokenWord || tok.kind == tokenQuoted {
			names = append(names, tok.text)
		}
	}
	return names
}

// value reads one value of a list and the token after it, whose kind it
// returns. null says that the value is NULL, DEFAULT, or a parameter that is
// NULL, for each of which an AUTO_INCREMENT column gets a generated key. params
// counts the parameters read so far. A comma or NULL in parentheses or in a
// collection, {1, NULL}, belongs to the value.
func (s *sqlScanner) value(args []driver.Value, params *int) (null bool, end byte) {
	depth := 0
	for first := true; ; first = false {
		tok := s.next()
		switch {
		case tok.kind == tokenEnd, depth == 0 && (tok.kind == ',' || tok.kind == ')' || tok.kind == ';' || tok.is("ON")):
			return null, tok.kind
		case tok.kind == '(' || tok.kind == '{':
			depth++
		case tok.kind == ')' || tok.kind == '}':
			depth--
		}
		null = first && (tok.is("NULL") || tok.is("DEFAULT"))
		if tok.kind == '?' {
			null = first && *params < len(args) && args[*params] == nil
			*params++
		}
	}
}

func isWordByte(ch byte) bool {
	return ch == '_' || ch == '#' || ch >= 0x80 ||
		ch >= '0' && ch <= '9' || ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z'
}

// execResultLocked is the Result of an Exec that ran on session, a value of
// c.generation, and whose reply has arrived. A failed lookup of the generated
// key is an error of Result.LastInsertId, not of Exec, because the statement
// ran. If execResultLocked fails, it has retired the connection. prepared is
// the statement whose handle ran, or nil if sql was sent just before. The caller
// holds c.mu.
func (c *conn) execResultLocked(session uint64, sql string, args []driver.Value, stmtType int, infos []ResultInfo, prepared *stmt) (driver.Result, error) {
	if err := c.commitTextLocked(infos); err != nil {
		return nil, err
	}
	res := &result{}
	for _, info := range infos {
		res.rowsAffected += int64(info.ResultCount)
	}
	switch {
	case stmtType != StmtInsert:
	case len(infos) > 1:
		res.lastInsertIDErr = errNoKeyBatch
	default:
		escapes, err := c.readsEscapesLocked(session, sql, prepared)
		var ins insertText
		if err == nil {
			ins, err = parseInsert(sql, escapes)
		}
		if err != nil {
			res.lastInsertIDErr = err
			break
		}
		res.lastInsertID, res.lastInsertIDErr = c.lastInsertIDLocked(session, ins, args, res.rowsAffected)
	}
	return res, nil
}

// commitTextLocked commits a text with several statements that the CAS has run
// but not committed, although autocommit is on. That happens if the last
// statement is a SELECT: the CAS keeps the transaction open for its result,
// which Exec does not read. Without the COMMIT, the work of the other
// statements would be lost if the connection closed next.
func (c *conn) commitTextLocked(infos []ResultInfo) error {
	onlyReads := !slices.ContainsFunc(infos, func(i ResultInfo) bool { return i.StmtType != StmtSelect })
	if !c.autoCommit || c.casInfo[0] == casInfoStatusOutTran || len(infos) < 2 || onlyReads {
		return nil
	}
	const ran = "the statements ran, but"
	resp, err := c.roundTripBounded(WriteEndTran(TxCommit, c.casInfo))
	if err != nil {
		return c.afterRunErr(ran, "committing them", err)
	}
	if err := ParseSimpleResponse(resp); err != nil {
		// The session may still hold the open transaction.
		c.retireTransport()
		return c.afterRunErr(ran, "committing them", err)
	}
	return nil
}

// lastInsertIDLocked returns the first key that ins has generated, or 0 if it
// has generated none. If the driver cannot read the columns of the table, or
// the table is a view, it returns the last id of the session, which can be the
// id of an earlier INSERT. The INSERT has run, on session.
func (c *conn) lastInsertIDLocked(session uint64, ins insertText, args []driver.Value, affected int64) (int64, error) {
	switch {
	case ins.kind == notInsert:
		return 0, errNoKeyText
	case ins.kind == insertBatch:
		return 0, errNoKeyBatch
	case affected == 0, ins.remote: // another server generates the key of a remote row
		return 0, nil
	}
	layout, id, err := c.tableAndLastIDLocked(session, ins.table)
	if err != nil {
		return 0, c.keyLookupErr(err)
	}
	if layout != nil {
		if generated, err := ins.generatesKey(layout, args, affected); !generated {
			return 0, err
		}
	}
	return insertID(id)
}

func (c *conn) keyLookupErr(err error) error {
	if errors.Is(err, driver.ErrBadConn) { // must not make a caller run the INSERT again
		err = errKeySessionLost
	}
	return c.afterRunErr("the INSERT ran, but", "reading its generated key", err)
}

// escapeMode says how a session reads a backslash in a string.
type escapeMode uint8

const (
	escapesUnread   escapeMode = iota // the driver has not asked yet
	escapesOrdinary                   // an ordinary character, the default
	escapesActive                     // an escape: no_backslash_escapes=no
)

// readsEscapesLocked reports whether the server took a backslash in sql as an
// escape when it compiled sql. It asks the server only if sql has a backslash
// before a quote, because otherwise every string ends at the same place anyway.
//
// The server compiles a prepared statement when it is prepared, and the
// parameter can have changed since, which the driver cannot see. So if a
// statement that could do that has run in between, the driver relies on the
// answer only if it has always been the same for this handle.
func (c *conn) readsEscapesLocked(session uint64, sql string, prepared *stmt) (bool, error) {
	if !strings.Contains(sql, `\'`) && !strings.Contains(sql, `\"`) {
		return false, nil
	}
	if c.escapes == escapesUnread {
		res, err := c.lookupLocked(session, `SELECT CHAR_LENGTH('\\')`)
		if err != nil {
			return false, c.keyLookupErr(err)
		}
		if len(res.Rows) != 1 || len(res.Rows[0]) != 1 {
			return false, errNoKeyEscapes
		}
		switch res.Rows[0][0] {
		case int64(1):
			c.escapes = escapesActive
		case int64(2):
			c.escapes = escapesOrdinary
		default:
			return false, errNoKeyEscapes
		}
	}
	if prepared != nil {
		if prepared.settings == c.settings {
			prepared.escapes = c.escapes
		} else if prepared.escapes != c.escapes {
			prepared.escapes = escapesUnread // this execution may have compiled it again
			return false, errNoKeyEscapes
		}
	}
	return c.escapes == escapesActive, nil
}

// tableLayout says which columns a table has and which are AUTO_INCREMENT.
type tableLayout struct {
	columns []string
	auto    []bool
	// view says that the table is a view. The server does not say that a column
	// of a view is AUTO_INCREMENT.
	view bool
}

func (l *tableLayout) isAuto(column string) bool {
	for i, name := range l.columns {
		if strings.EqualFold(name, column) {
			return l.auto[i]
		}
	}
	return false
}

// forgetSettings drops the layouts and the escape mode that the driver has read
// from the session. The callers use it after an error of the server too, because
// that can have undone the DDL of the whole transaction, for example to end a
// deadlock.
func (c *conn) forgetSettings() {
	c.layouts = nil
	c.escapes = escapesUnread
	c.settings++
}

// forgetSettingsAfter calls forgetSettings if one of the statements that ran on
// this connection may have changed what the name of a table or a backslash
// means: DDL, ROLLBACK, SET SYSTEM PARAMETERS, a CALL of login() and others. It
// does nothing only after statements that are known not to.
func (c *conn) forgetSettingsAfter(infos []ResultInfo) {
	for _, info := range infos {
		switch info.StmtType {
		case StmtSelect, StmtInsert, StmtUpdate, StmtDelete:
		default:
			c.forgetSettings()
		}
	}
}

// maxTableLayouts bounds conn.layouts on a connection that inserts into ever
// new tables.
const maxTableLayouts = 1000

// tableAndLastIDLocked returns the last id of the session and the layout of
// table, or a nil layout if the driver cannot tell which columns of the table
// are AUTO_INCREMENT.
//
// Reading the layout is a request of its own, so it is kept for the connection.
// The query for the id also returns the columns that the table has now: if they
// differ, another session has changed the table, and the layout is read again.
// A change that keeps all column names, such as ALTER TABLE ... MODIFY on
// another connection, is not noticed.
func (c *conn) tableAndLastIDLocked(session uint64, table string) (layout *tableLayout, id interface{}, err error) {
	for attempt := 0; attempt < 2 && table != ""; attempt++ {
		known := false
		if layout, known = c.layouts[table]; !known {
			if layout, err = c.readLayoutLocked(session, table); err != nil {
				return nil, nil, err
			}
			if c.layouts == nil || len(c.layouts) >= maxTableLayouts {
				c.layouts = make(map[string]*tableLayout)
			}
			// A table that this user cannot read is asked for again next time,
			// because another session can grant SELECT on it.
			if layout != nil {
				// A copy, because the name is a part of the text, which can be large.
				c.layouts[strings.Clone(table)] = layout
			}
		}
		if layout == nil || layout.view {
			break
		}
		// The table is read in a subquery, because joined directly it would be
		// scanned.
		res, err := c.lookupLocked(session, "SELECT LAST_INSERT_ID(), t.* FROM db_root r LEFT JOIN (SELECT * FROM "+
			table+" WHERE 1 = 0) t ON 1 = 1")
		if err != nil && !isCompileError(err) {
			return nil, nil, err
		}
		if err == nil && len(res.Rows) == 1 && len(res.Columns) > 0 && slices.EqualFunc(res.Columns[1:], layout.columns,
			func(m ColumnMetaData, name string) bool { return m.Name == name }) {
			return layout, res.Rows[0][0], nil
		}
		delete(c.layouts, table)
	}
	res, err := c.lookupLocked(session, "SELECT LAST_INSERT_ID()")
	if err != nil || len(res.Rows) == 0 || len(res.Rows[0]) == 0 {
		return nil, nil, err
	}
	return nil, res.Rows[0][0], nil
}

// readLayoutLocked reads the layout of table. It returns nil, without an error,
// if the server does not show the columns to this user.
func (c *conn) readLayoutLocked(session uint64, table string) (*tableLayout, error) {
	res, err := c.lookupLocked(session, "SELECT * FROM "+table+" WHERE 1 = 0")
	if isCompileError(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	layout := &tableLayout{}
	for _, column := range res.Columns {
		layout.columns = append(layout.columns, column.Name)
		layout.auto = append(layout.auto, column.IsAutoIncrement)
	}
	if len(layout.columns) == 0 || slices.Contains(layout.auto, true) {
		return layout, nil
	}
	// Since 11.2 the name has the owner in front, and two users can have
	// tables or views of the same name.
	name := strings.ReplaceAll(res.Columns[0].TableName, "'", "''")
	query := "SELECT class_name FROM db_class WHERE class_type = 'VCLASS' AND class_name = '"
	if dot := strings.LastIndexByte(name, '.'); dot >= 0 {
		query += name[dot+1:] + "' AND owner_name = UPPER('" + name[:dot] + "')"
	} else {
		query += name + "'"
	}
	res, err = c.lookupLocked(session, query)
	if isCompileError(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	layout.view = len(res.Rows) > 0
	return layout, nil
}

// lookupLocked runs a query of the driver itself on session, on which the
// INSERT ran. If that session is gone, it sends nothing and returns an error: a
// new session does not know the id.
func (c *conn) lookupLocked(session uint64, sql string) (*PrepareAndExecuteResult, error) {
	resp, err := c.sendAndRecvHandle(session, WritePrepareAndExecute(sql, c.autoCommit, c.casInfo))
	if errors.Is(err, errStaleHandle) {
		return nil, errKeySessionLost
	}
	if err != nil {
		return nil, err
	}
	res, err := ParsePrepareAndExecute(resp, c.protoVer)
	if err != nil {
		return nil, c.replyErr(err)
	}
	// FC=41 allocates a server-side query handle; close it immediately to
	// avoid exhausting the CAS query-entry pool (default limit: 100).
	if res.QueryHandle > 0 {
		c.closeQueryHandle(res.QueryHandle, session)
	}
	return res, nil
}

// Errors with which the server refuses a statement when it compiles it, for
// example because the table does not exist or the user may not read it.
const (
	errSyntax   = -493
	errSemantic = -494
)

func isCompileError(err error) bool {
	var ce *CubridError
	return errors.As(err, &ce) && ce.Indicator == dbmsErrorIndicator && (ce.Code == errSyntax || ce.Code == errSemantic)
}

// insertID converts an AUTO_INCREMENT value to what LastInsertId returns. A
// nil value is 0.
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
