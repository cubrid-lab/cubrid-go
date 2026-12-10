// Package cubrid implements the CUBRID CAS broker protocol.
// Packet structures mirror pycubrid's protocol.py.
package cubrid

import (
	"database/sql/driver"
	"encoding/binary"
	"fmt"
	"time"
)

// ColumnMetaData holds metadata for a single result-set column.
type ColumnMetaData struct {
	ColumnType      int
	Scale           int
	Precision       int
	Name            string
	RealName        string
	TableName       string
	IsNullable      bool
	DefaultValue    string
	IsAutoIncrement bool
	IsUniqueKey     bool
	IsPrimaryKey    bool
	IsForeignKey    bool
}

// ResultInfo holds per-statement result metadata.
type ResultInfo struct {
	StmtType    int
	ResultCount int
	OID         []byte
}

// Smallest wire size of one entry of each repeated reply section, used to
// bound a server-sent count by the bytes that remain in the reply before
// anything is allocated for it (see PacketReader.checkCount).
const (
	// type(1) scale(2) precision(4) name/real-name/table-name lengths(3*4)
	// nullable(1) default length(4) seven flag bytes(7); the strings may be
	// empty.
	minColumnMetaSize = SizeByte + SizeShort + SizeInt + 3*SizeInt + SizeByte + SizeInt + 7*SizeByte
	// stmt type(1) result count(4) OID(8) cache time(2*4).
	minResultInfoSize = SizeByte + SizeInt + SizeOID + 2*SizeInt
	// row index(4) OID(8); each column then adds at least its size(4).
	minRowHeaderSize = SizeInt + SizeOID
)

// raiseError parses an error response body and returns an error value.
// indicator is the negative value the reply has in place of the result code.
func raiseError(reader *PacketReader, indicator int32, responseLength int) error {
	code, msg := reader.readError(responseLength)
	if reader.err != nil {
		return reader.err
	}
	return newError(indicator, code, msg)
}

// parseColumnMetadata parses count column-metadata entries from reader. A
// count that the remaining bytes cannot hold records reader.err and returns nil.
func parseColumnMetadata(reader *PacketReader, count int) []ColumnMetaData {
	if !reader.checkCount(count, minColumnMetaSize, "column count") {
		return nil
	}
	cols := make([]ColumnMetaData, 0, count)
	for i := 0; i < count && reader.err == nil; i++ {
		legacyType := int(reader.parseByte())
		var colType int
		if legacyType&0x80 != 0 {
			// Bit 0x80 means a second type byte follows. For a collection
			// column, bits 0x60 hold the collection kind and the second
			// byte is only its element type, so the kind must be kept:
			// recording the element type would decode the collection's
			// cells as that type.
			colType = int(reader.parseByte())
			switch legacyType & 0x60 {
			case 0x20:
				colType = TypeSet
			case 0x40:
				colType = TypeMultiset
			case 0x60:
				colType = TypeSequence
			}
		} else {
			colType = legacyType
		}
		scale := int(reader.parseShort())
		precision := int(reader.parseInt())

		nameLen := int(reader.parseInt())
		name := reader.parseNullTermString(nameLen)
		realNameLen := int(reader.parseInt())
		realName := reader.parseNullTermString(realNameLen)
		tableNameLen := int(reader.parseInt())
		tableName := reader.parseNullTermString(tableNameLen)

		isNullable := reader.parseByte() == 1
		defaultLen := int(reader.parseInt())
		defaultValue := reader.parseNullTermString(defaultLen)
		isAutoIncrement := reader.parseByte() == 1
		isUniqueKey := reader.parseByte() == 1
		isPrimaryKey := reader.parseByte() == 1
		reader.parseByte() // is_reverse_index
		reader.parseByte() // is_reverse_unique
		isForeignKey := reader.parseByte() == 1
		reader.parseByte() // is_shared

		cols = append(cols, ColumnMetaData{
			ColumnType:      colType,
			Scale:           scale,
			Precision:       precision,
			Name:            name,
			RealName:        realName,
			TableName:       tableName,
			IsNullable:      isNullable,
			DefaultValue:    defaultValue,
			IsAutoIncrement: isAutoIncrement,
			IsUniqueKey:     isUniqueKey,
			IsPrimaryKey:    isPrimaryKey,
			IsForeignKey:    isForeignKey,
		})
	}
	return cols
}

// parseResultInfos parses count result-info entries from reader. A count
// that the remaining bytes cannot hold records reader.err and returns nil.
func parseResultInfos(reader *PacketReader, count int) []ResultInfo {
	if !reader.checkCount(count, minResultInfoSize, "result-info count") {
		return nil
	}
	infos := make([]ResultInfo, 0, count)
	for i := 0; i < count && reader.err == nil; i++ {
		stmtType := int(reader.parseByte())
		resultCount := int(reader.parseInt())
		oid := reader.parseRawBytes(SizeOID)
		reader.parseInt() // cache_time_sec
		reader.parseInt() // cache_time_usec
		infos = append(infos, ResultInfo{
			StmtType:    stmtType,
			ResultCount: resultCount,
			OID:         oid,
		})
	}
	return infos
}

// readValue reads and returns a single typed column value.
func readValue(reader *PacketReader, colType int, size int) interface{} {
	switch colType {
	case TypeChar, TypeString, TypeNChar, TypeVarNChar, TypeEnum:
		return reader.parseNullTermString(size)
	case TypeShort:
		return int64(reader.parseShort())
	case TypeInt:
		return int64(reader.parseInt())
	case TypeBigInt:
		return reader.parseLong()
	case TypeFloat:
		return float64(reader.parseFloat())
	case TypeDouble, TypeMonetary:
		return reader.parseDouble()
	case TypeNumeric:
		// Stored as null-terminated string; caller may parse to decimal.
		return reader.parseNullTermString(size)
	case TypeDate:
		return reader.parseDate()
	case TypeTime:
		return reader.parseTime()
	case TypeDatetime:
		return reader.parseDatetime()
	case TypeTimestamp:
		return reader.parseTimestamp()
	case TypeBit, TypeVarBit:
		return reader.parseRawBytes(size)
	case TypeBlob, TypeClob:
		return reader.parseRawBytes(size) // raw LOB handle
	case TypeSet, TypeMultiset, TypeSequence:
		reader.take(size)
		return unsupportedValue(typeName(colType))
	case TypeNull:
		return nil
	default:
		return reader.parseRawBytes(size)
	}
}

// unsupportedValue stands for a row value of a type the driver cannot decode
// yet (SET, MULTISET, SEQUENCE). rows.Next reports it as an error instead of
// handing it to database/sql. It holds the type's name.
type unsupportedValue string

// cellSizeNull is the cell size the CAS sends for a NULL value. Any other
// negative size is malformed; size 0 is an empty value (CUBRID 11.4 sends it
// for an empty BIT VARYING).
const cellSizeNull = -1

// readCell decodes one row cell of size bytes and always advances reader by
// exactly size bytes, so a cell whose bytes do not match colType cannot shift
// the cells and rows after it. A decoder that needs more or fewer bytes than
// the cell holds (for example an INTEGER column whose cell holds a
// collection) records a malformed-reply error on reader.
func readCell(reader *PacketReader, colType, size, column int) interface{} {
	b := reader.take(size)
	if reader.err != nil {
		return nil
	}
	cell := newPacketReader(b)
	v := readValue(cell, colType, size)
	if cell.err != nil || cell.bytesRemaining() != 0 {
		reader.fail("column %d of type %d has a %d-byte value that does not match its type", column, colType, size)
		return nil
	}
	return v
}

// parseRowData parses tupleCount rows from reader. A tuple count that the
// remaining bytes cannot hold, or a value size larger than the bytes left,
// records reader.err and returns nil.
func parseRowData(
	reader *PacketReader,
	tupleCount int,
	columns []ColumnMetaData,
	stmtType int,
) [][]interface{} {
	isCallType := stmtType == StmtCallSP
	if !reader.checkCount(tupleCount, minRowHeaderSize+SizeInt*len(columns), "tuple count") {
		return nil
	}
	rows := make([][]interface{}, 0, tupleCount)
	for i := 0; i < tupleCount && reader.err == nil; i++ {
		reader.parseInt()             // row index
		reader.parseRawBytes(SizeOID) // OID

		row := make([]interface{}, len(columns))
		for j, col := range columns {
			size := int(reader.parseInt())
			if size == cellSizeNull {
				row[j] = nil
				continue
			}
			colType := col.ColumnType
			if isCallType || colType == TypeNull {
				// The cell starts with the value's own type byte. A cell
				// with nothing after it is read as NULL, as before.
				if size <= 0 {
					reader.take(size) // a negative size is malformed
					row[j] = nil
					continue
				}
				colType = int(reader.parseByte())
				size--
				if size == 0 {
					row[j] = nil
					continue
				}
			}
			row[j] = readCell(reader, colType, size, j)
		}
		rows = append(rows, row)
	}
	return rows
}

// ─── Handshake ────────────────────────────────────────────────────────────────

// WriteClientInfoExchange returns the 10-byte handshake request (no header).
func WriteClientInfoExchange() []byte {
	buf := make([]byte, 0, 10)
	buf = append(buf, []byte(MagicString)...)
	buf = append(buf, ClientJDBC)
	buf = append(buf, CASVersion)
	buf = append(buf, 0x00, 0x00, 0x00) // padding
	return buf
}

// ParseClientInfoExchange parses the 4-byte handshake response.
func ParseClientInfoExchange(data []byte) int {
	return int(int32(binary.BigEndian.Uint32(data[:4]))) // #nosec G115 -- the broker reply is a signed INT (two's complement); negative values are broker error codes
}

// ─── Open / Close Database ────────────────────────────────────────────────────

// WriteOpenDatabase returns the 628-byte open-database request (no header).
func WriteOpenDatabase(database, user, password string) []byte {
	w := newPacketWriter()
	w.writeFixedString(database, 32)
	w.writeFixedString(user, 32)
	w.writeFixedString(password, 32)
	w.writeFiller(512) // extended info
	w.writeFiller(20)  // reserved
	return w.toBytes()
}

// OpenDatabaseResult holds the parsed open-database response.
type OpenDatabaseResult struct {
	CASInfo         [SizeCASInfo]byte
	ProtocolVersion int
	SessionID       int
}

// ParseOpenDatabase parses the open-database response.
// data must start at byte 0 of the response (including CAS_INFO).
func ParseOpenDatabase(data []byte) (*OpenDatabaseResult, error) {
	reader := newPacketReader(data)

	var casInfo [SizeCASInfo]byte
	copy(casInfo[:], reader.parseRawBytes(SizeCASInfo))

	responseCode := reader.parseInt()
	if reader.err != nil {
		return nil, reader.err
	}
	if responseCode < 0 {
		remaining := len(data) - SizeCASInfo - SizeInt
		return nil, raiseError(reader, responseCode, remaining)
	}

	brokerBytes := reader.parseRawBytes(SizeBrokerInfo)
	sessionID := int(reader.parseInt())
	if reader.err != nil {
		return nil, reader.err
	}
	protoVersion := int(brokerBytes[4]) & 0x3F

	return &OpenDatabaseResult{
		CASInfo:         casInfo,
		ProtocolVersion: protoVersion,
		SessionID:       sessionID,
	}, nil
}

// WriteConClose returns the CON_CLOSE request packet.
func WriteConClose(casInfo [SizeCASInfo]byte) []byte {
	w := newPacketWriter()
	w.writeByte(FuncConClose)
	payload := w.toBytes()
	return append(buildProtocolHeader(len(payload), casInfo), payload...)
}

// ─── Transaction ─────────────────────────────────────────────────────────────

// WriteEndTran returns a COMMIT or ROLLBACK request packet.
func WriteEndTran(txType byte, casInfo [SizeCASInfo]byte) []byte {
	w := newPacketWriter()
	w.writeByte(FuncEndTran)
	w.addByte(txType)
	payload := w.toBytes()
	return append(buildProtocolHeader(len(payload), casInfo), payload...)
}

// ParseSimpleResponse parses a response that only contains a result code.
func ParseSimpleResponse(data []byte) error {
	reader := newPacketReader(data)
	reader.parseRawBytes(SizeCASInfo)
	code := reader.parseInt()
	if reader.err != nil {
		return reader.err
	}
	if code < 0 {
		return raiseError(reader, code, len(data)-SizeCASInfo-SizeInt)
	}
	return nil
}

// ─── PrepareAndExecute ───────────────────────────────────────────────────────

// WritePrepareAndExecute returns a PREPARE_AND_EXECUTE request packet.
func WritePrepareAndExecute(sql string, autoCommit bool, casInfo [SizeCASInfo]byte) []byte {
	w := newPacketWriter()
	w.writeByte(FuncPrepareAndExecute)
	w.addInt(3) // arg count
	w.writeNullTermString(sql)
	w.addByte(PrepareNormal)
	if autoCommit {
		w.addByte(1)
	} else {
		w.addByte(0)
	}
	w.addByte(ExecuteQueryAll)
	w.addInt(0)          // max_col_size
	w.addInt(0)          // max_row_size
	w.writeInt(0)        // NULL (bind params)
	w.writeInt(SizeLong) // cache time length
	w.writeInt(0)        // cache time sec
	w.writeInt(0)        // cache time usec
	w.addInt(0)          // query timeout
	payload := w.toBytes()
	return append(buildProtocolHeader(len(payload), casInfo), payload...)
}

// PrepareAndExecuteResult holds the result of a PREPARE_AND_EXECUTE response.
type PrepareAndExecuteResult struct {
	QueryHandle     int
	StatementType   int
	BindCount       int
	Columns         []ColumnMetaData
	TotalTupleCount int
	ResultInfos     []ResultInfo
	TupleCount      int
	Rows            [][]interface{}
}

// ParsePrepareAndExecute parses a PREPARE_AND_EXECUTE response.
func ParsePrepareAndExecute(data []byte, protoVersion int) (*PrepareAndExecuteResult, error) {
	reader := newPacketReader(data)
	reader.parseRawBytes(SizeCASInfo)

	responseCode := reader.parseInt()
	if reader.err != nil {
		return nil, reader.err
	}
	if responseCode < 0 {
		return nil, raiseError(reader, responseCode, len(data)-SizeCASInfo-SizeInt)
	}

	res := &PrepareAndExecuteResult{QueryHandle: int(responseCode)}
	reader.parseInt()                           // result cache lifetime
	res.StatementType = int(reader.parseByte()) // statement type
	res.BindCount = int(reader.parseInt())      // bind count
	reader.parseByte()                          // is_updatable
	colCount := int(reader.parseInt())
	res.Columns = parseColumnMetadata(reader, colCount)

	res.TotalTupleCount = int(reader.parseInt())
	reader.parseByte() // cache_reusable
	resultCount := int(reader.parseInt())
	res.ResultInfos = parseResultInfos(reader, resultCount)

	if protoVersion > 1 {
		reader.parseByte() // includes_column_info
	}
	if protoVersion > 4 {
		reader.parseInt() // shard_id
	}

	// The inline fetch section (fetch_code, tuple count, rows) is read
	// whenever any bytes are left; a reply that ends inside it is malformed,
	// not a result with zero rows.
	if res.StatementType == StmtSelect && reader.bytesRemaining() > 0 {
		reader.parseInt() // fetch_code
		res.TupleCount = int(reader.parseInt())
		if res.TupleCount < 0 {
			reader.fail("negative tuple count %d", res.TupleCount)
		} else if res.TupleCount > 0 {
			res.Rows = parseRowData(reader, res.TupleCount, res.Columns, res.StatementType)
		}
	}
	if reader.err != nil {
		return nil, reader.err
	}

	return res, nil
}

// ─── Fetch ────────────────────────────────────────────────────────────────────

// WriteFetch returns a FETCH request packet.
func WriteFetch(queryHandle, currentTupleCount, fetchSize int, casInfo [SizeCASInfo]byte) []byte {
	w := newPacketWriter()
	w.writeByte(FuncFetch)
	w.addInt(int32(queryHandle))           // #nosec G115 -- query handles are issued by the CAS as signed INTs (parsed with parseInt), so they fit int32
	w.addInt(int32(currentTupleCount + 1)) // #nosec G115 -- rows.fetch only runs while fetchedCount < totalCount, and totalCount is a CAS INT, so the cursor position fits int32
	w.addInt(int32(fetchSize))             // #nosec G115 -- internal callers pass defaultFetchSize (a small constant); external callers of the exported WriteFetch own this value
	w.addByte(0)                           // case_sensitive
	w.addInt(0)                            // resultset_index
	payload := w.toBytes()
	return append(buildProtocolHeader(len(payload), casInfo), payload...)
}

// FetchResult holds fetched rows.
type FetchResult struct {
	TupleCount int
	Rows       [][]interface{}
}

// ParseFetch parses a FETCH response.
func ParseFetch(data []byte, columns []ColumnMetaData, stmtType int) (*FetchResult, error) {
	reader := newPacketReader(data)
	reader.parseRawBytes(SizeCASInfo)
	responseCode := reader.parseInt()
	if reader.err != nil {
		return nil, reader.err
	}
	if responseCode < 0 {
		return nil, raiseError(reader, responseCode, len(data)-SizeCASInfo-SizeInt)
	}
	res := &FetchResult{}
	res.TupleCount = int(reader.parseInt())
	if res.TupleCount < 0 {
		reader.fail("negative tuple count %d", res.TupleCount)
	} else if res.TupleCount > 0 {
		// Parsed even without columns: rows.Next serves the first of
		// TupleCount rows, so they must all be here.
		res.Rows = parseRowData(reader, res.TupleCount, columns, stmtType)
	}
	if reader.err != nil {
		return nil, reader.err
	}
	return res, nil
}

// ─── Close Query Handle ───────────────────────────────────────────────────────

// WriteCloseReqHandle returns a CLOSE_REQ_HANDLE request packet.
func WriteCloseReqHandle(queryHandle int, casInfo [SizeCASInfo]byte) []byte {
	w := newPacketWriter()
	w.writeByte(FuncCloseReqHandle)
	w.addInt(int32(queryHandle)) // #nosec G115 -- query handles are issued by the CAS as signed INTs (parsed with parseInt), so they fit int32
	payload := w.toBytes()
	return append(buildProtocolHeader(len(payload), casInfo), payload...)
}

// ─── DB Version ──────────────────────────────────────────────────────────────

// WriteGetDbVersion returns a GET_DB_VERSION request packet.
func WriteGetDbVersion(autoCommit bool, casInfo [SizeCASInfo]byte) []byte {
	w := newPacketWriter()
	w.writeByte(FuncGetDbVersion)
	if autoCommit {
		w.addByte(1)
	} else {
		w.addByte(0)
	}
	payload := w.toBytes()
	return append(buildProtocolHeader(len(payload), casInfo), payload...)
}

// ParseGetDbVersion parses a GET_DB_VERSION response.
func ParseGetDbVersion(data []byte) (string, error) {
	reader := newPacketReader(data)
	reader.parseRawBytes(SizeCASInfo)
	code := reader.parseInt()
	if reader.err != nil {
		return "", reader.err
	}
	if code < 0 {
		return "", raiseError(reader, code, len(data)-SizeCASInfo-SizeInt)
	}
	versionLen := len(data) - SizeCASInfo - SizeInt
	version := reader.parseNullTermString(versionLen)
	if reader.err != nil {
		return "", reader.err
	}
	return version, nil
}

// ─── Check CAS (FC=32) ───────────────────────────────────────────────────────

// DB parameter ids for GET_DB_PARAMETER / SET_DB_PARAMETER.
const dbParamIsolationLevel = 1

// CUBRID isolation level values carried by the isolation parameter. Only the
// levels the driver honors are listed: CUBRID 11.x serializable (6) behaves
// as repeatable read, so sql.LevelSerializable is rejected, not mapped.
const (
	cubridIsolationReadCommitted  = 4 // TRAN_REP_CLASS_COMMIT_INSTANCE
	cubridIsolationRepeatableRead = 5 // TRAN_REP_CLASS_REP_INSTANCE
)

// writeGetDbParameter returns a GET_DB_PARAMETER request packet.
func writeGetDbParameter(param int32, casInfo [SizeCASInfo]byte) []byte {
	w := newPacketWriter()
	w.writeByte(FuncGetDbParameter)
	w.addInt(param)
	payload := w.toBytes()
	return append(buildProtocolHeader(len(payload), casInfo), payload...)
}

// parseGetDbParameter parses a GET_DB_PARAMETER reply: the result code,
// then the parameter's value as an INT.
func parseGetDbParameter(data []byte) (int32, error) {
	reader := newPacketReader(data)
	reader.parseRawBytes(SizeCASInfo)
	code := reader.parseInt()
	if reader.err != nil {
		return 0, reader.err
	}
	if code < 0 {
		return 0, raiseError(reader, code, len(data)-SizeCASInfo-SizeInt)
	}
	value := reader.parseInt()
	if reader.err != nil {
		return 0, reader.err
	}
	return value, nil
}

// writeSetDbParameter returns a SET_DB_PARAMETER request packet.
func writeSetDbParameter(param, value int32, casInfo [SizeCASInfo]byte) []byte {
	w := newPacketWriter()
	w.writeByte(FuncSetDbParameter)
	w.addInt(param)
	w.addInt(value)
	payload := w.toBytes()
	return append(buildProtocolHeader(len(payload), casInfo), payload...)
}

// WriteCheckCas returns a CHECK_CAS request packet (FC=32, no arguments).
func WriteCheckCas(casInfo [SizeCASInfo]byte) []byte {
	w := newPacketWriter()
	w.writeByte(FuncCheckCas)
	payload := w.toBytes()
	return append(buildProtocolHeader(len(payload), casInfo), payload...)
}

// ParseCheckCas parses a CHECK_CAS response. A successful reply may carry
// an empty body or a non-negative code; a negative code is an error.
func ParseCheckCas(data []byte) error {
	if len(data) < SizeCASInfo+SizeInt {
		return nil
	}
	return ParseSimpleResponse(data)
}

// ─── Last Insert ID ───────────────────────────────────────────────────────────

// WriteGetLastInsertId returns a GET_LAST_INSERT_ID request packet.
func WriteGetLastInsertId(casInfo [SizeCASInfo]byte) []byte {
	w := newPacketWriter()
	w.writeByte(FuncGetLastInsertId)
	payload := w.toBytes()
	return append(buildProtocolHeader(len(payload), casInfo), payload...)
}

// ParseGetLastInsertId parses a GET_LAST_INSERT_ID response.
func ParseGetLastInsertId(data []byte) (string, error) {
	reader := newPacketReader(data)
	reader.parseRawBytes(SizeCASInfo)
	code := reader.parseInt()
	if reader.err != nil {
		return "", reader.err
	}
	if code < 0 {
		return "", raiseError(reader, code, len(data)-SizeCASInfo-SizeInt)
	}
	if code > 0 {
		id := reader.parseNullTermString(int(code))
		if reader.err != nil {
			return "", reader.err
		}
		return id, nil
	}
	return "", nil
}

// ─── Prepare (FC=2) ──────────────────────────────────────────────────────────

// WritePrepare returns a PREPARE request packet (FC=2).
// The server parses the SQL, validates it, and returns a reusable query handle.
func WritePrepare(sql string, autoCommit bool, casInfo [SizeCASInfo]byte) []byte {
	w := newPacketWriter()
	w.writeByte(FuncPrepare)
	w.writeNullTermString(sql)
	w.addByte(PrepareNormal)
	if autoCommit {
		w.addByte(1)
	} else {
		w.addByte(0)
	}
	payload := w.toBytes()
	return append(buildProtocolHeader(len(payload), casInfo), payload...)
}

// PrepareResult holds the parsed PREPARE response.
type PrepareResult struct {
	QueryHandle   int
	StatementType int
	BindCount     int
	Columns       []ColumnMetaData
}

// ParsePrepare parses a PREPARE response.
func ParsePrepare(data []byte) (*PrepareResult, error) {
	reader := newPacketReader(data)
	reader.parseRawBytes(SizeCASInfo)

	responseCode := reader.parseInt()
	if reader.err != nil {
		return nil, reader.err
	}
	if responseCode < 0 {
		return nil, raiseError(reader, responseCode, len(data)-SizeCASInfo-SizeInt)
	}

	res := &PrepareResult{QueryHandle: int(responseCode)}
	reader.parseInt()                           // result cache lifetime
	res.StatementType = int(reader.parseByte()) // statement type
	res.BindCount = int(reader.parseInt())      // number of ? placeholders
	reader.parseByte()                          // is_updatable
	colCount := int(reader.parseInt())
	res.Columns = parseColumnMetadata(reader, colCount)
	if reader.err != nil {
		return nil, reader.err
	}
	return res, nil
}

// ─── Execute (FC=3) ───────────────────────────────────────────────────────────

// WriteExecute returns an EXECUTE request packet (FC=3).
// Typed bind parameters are encoded and sent over the wire — no SQL interpolation.
func WriteExecute(
	queryHandle int,
	stmtType int,
	args []driver.Value,
	autoCommit bool,
	casInfo [SizeCASInfo]byte,
) []byte {
	fetchFlag := byte(0)
	if stmtType == StmtSelect {
		fetchFlag = 1
	}
	w := newPacketWriter()
	w.writeByte(FuncExecute)
	w.addInt(int32(queryHandle)) // #nosec G115 -- query handles are issued by the CAS as signed INTs (parsed with parseInt), so they fit int32
	w.addByte(ExecuteNormal)
	w.addInt(0) // max_col_size
	w.addInt(0) // max_row_size

	// Bind-parameter block: int32(size) + packed params, or int32(0) for none.
	bindData := encodeBindParams(args)
	if len(bindData) > 0 {
		w.addBytes(bindData)
	} else {
		w.writeInt(0) // NULL — no bind params
	}

	// Fetch / commit / cursor options (raw, not length-prefixed).
	w.writeInt(1)          // bind_mode_count
	w.writeByte(fetchFlag) // fetch inline rows for SELECT
	w.addByte(func() byte {
		if autoCommit {
			return 1
		}
		return 0
	}())
	w.addByte(1) // forward_only
	w.addCacheTime()
	w.addInt(0) // query timeout

	payload := w.toBytes()
	return append(buildProtocolHeader(len(payload), casInfo), payload...)
}

// ExecuteResult holds the parsed EXECUTE response.
type ExecuteResult struct {
	TotalTupleCount int
	ResultInfos     []ResultInfo
	TupleCount      int
	Rows            [][]interface{}
}

// ParseExecute parses an EXECUTE response.
// columns must be the column metadata returned by ParsePrepare.
func ParseExecute(
	data []byte,
	columns []ColumnMetaData,
	stmtType int,
	protoVersion int,
) (*ExecuteResult, error) {
	reader := newPacketReader(data)
	reader.parseRawBytes(SizeCASInfo)

	responseCode := reader.parseInt()
	if reader.err != nil {
		return nil, reader.err
	}
	if responseCode < 0 {
		return nil, raiseError(reader, responseCode, len(data)-SizeCASInfo-SizeInt)
	}

	res := &ExecuteResult{TotalTupleCount: int(responseCode)}
	reader.parseByte() // cache_reusable
	resultCount := int(reader.parseInt())
	res.ResultInfos = parseResultInfos(reader, resultCount)

	if protoVersion > 1 {
		reader.parseByte() // includes_column_info
	}
	if protoVersion > 4 {
		reader.parseInt() // shard_id
	}

	// The inline fetch section (fetch_code, tuple count, rows) is read
	// whenever any bytes are left; a reply that ends inside it is malformed,
	// not a result with zero rows.
	if stmtType == StmtSelect && reader.bytesRemaining() > 0 {
		reader.parseInt() // fetch_code
		res.TupleCount = int(reader.parseInt())
		if res.TupleCount < 0 {
			reader.fail("negative tuple count %d", res.TupleCount)
		} else if res.TupleCount > 0 {
			// Parsed even without columns, as in ParseFetch: the count
			// must fit the bytes the reply holds.
			res.Rows = parseRowData(reader, res.TupleCount, columns, stmtType)
		}
	}
	if reader.err != nil {
		return nil, reader.err
	}

	return res, nil
}

// ─── Bind-parameter encoding ──────────────────────────────────────────────────

// encodeBindParams packs []driver.Value into the CUBRID CAS wire format.
//
// Each parameter is encoded as:
//
//	int32  size   — number of bytes to follow; 0 means SQL NULL
//	byte   type   — CUBRIDDataType (omitted when size == 0)
//	bytes  value  — type-specific raw bytes (size-1 bytes)
//
// The returned slice is the concatenation of all parameter encodings.
// The caller prepends the total length via addBytes().
func encodeBindParams(args []driver.Value) []byte {
	if len(args) == 0 {
		return nil
	}
	w := newPacketWriter()
	for _, arg := range args {
		encodeOneParam(w, arg)
	}
	return w.toBytes()
}

func encodeOneParam(w *PacketWriter, arg driver.Value) {
	if arg == nil {
		w.writeInt(0) // SQL NULL
		return
	}
	switch v := arg.(type) {
	case bool:
		w.writeInt(1 + SizeShort) // type + int16
		w.writeByte(TypeShort)
		if v {
			w.writeShort(1)
		} else {
			w.writeShort(0)
		}
	case int64:
		w.writeInt(1 + SizeLong) // type + int64
		w.writeByte(TypeBigInt)
		w.writeLong(v)
	case float64:
		w.writeInt(1 + SizeDouble) // type + float64
		w.writeByte(TypeDouble)
		w.writeDouble(v)
	case string:
		encoded := []byte(v)
		w.writeInt(int32(1 + len(encoded) + 1)) // #nosec G115 -- type + utf8 + null byte; the string is part of the request payload, which conn.roundTrip caps at MaxInt32 bytes (checkRequestLength) before anything is sent
		w.writeByte(TypeString)
		w.writeRawBytes(encoded)
		w.writeByte(0x00)
	case []byte:
		w.writeInt(int32(1 + len(v))) // #nosec G115 -- type + raw bytes; v is part of the request payload, which conn.roundTrip caps at MaxInt32 bytes (checkRequestLength) before anything is sent
		w.writeByte(TypeVarBit)
		w.writeRawBytes(v)
	case time.Time:
		v = v.UTC()
		w.writeInt(1 + SizeDatetime) // type + 7×int16
		w.writeByte(TypeDatetime)
		w.writeShort(int16(v.Year()))             // #nosec G115 -- CUBRID DATE/DATETIME years are 1..9999 and fit int16; internal callers interpolate time.Time args into SQL client-side (stmt.sqlForExecLocked) and call WriteExecute with nil args; external callers of the exported WriteExecute can still send an out-of-range year (wrong date, not memory-unsafe)
		w.writeShort(int16(v.Month()))            // #nosec G115 -- time.Time.Month() is 1..12
		w.writeShort(int16(v.Day()))              // #nosec G115 -- time.Time.Day() is 1..31
		w.writeShort(int16(v.Hour()))             // #nosec G115 -- time.Time.Hour() is 0..23
		w.writeShort(int16(v.Minute()))           // #nosec G115 -- time.Time.Minute() is 0..59
		w.writeShort(int16(v.Second()))           // #nosec G115 -- time.Time.Second() is 0..59
		w.writeShort(int16(v.Nanosecond() / 1e6)) // #nosec G115 -- time.Time.Nanosecond() is 0..999999999, so milliseconds are 0..999
	default:
		// Fallback: stringify unknown types.
		s := fmt.Sprintf("%v", v)
		encoded := []byte(s)
		w.writeInt(int32(1 + len(encoded) + 1)) // #nosec G115 -- the string is part of the request payload, which conn.roundTrip caps at MaxInt32 bytes (checkRequestLength) before anything is sent
		w.writeByte(TypeString)
		w.writeRawBytes(encoded)
		w.writeByte(0x00)
	}
}

// Ensure imports are used.
var _ = fmt.Sprintf
var _ time.Time
