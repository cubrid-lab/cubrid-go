// Package cubrid implements the CUBRID CAS broker protocol.
// Packet structures mirror pycubrid's protocol.py.
package cubrid

import (
	"bytes"
	"database/sql/driver"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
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
	// not-null flag(1) default length(4) seven flag bytes(7); the strings may be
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
		colType, _ := parseTypeCode(reader)
		scale := int(reader.parseShort())
		precision := int(reader.parseInt())

		nameLen := int(reader.parseInt())
		name := reader.parseNullTermString(nameLen)
		realNameLen := int(reader.parseInt())
		realName := reader.parseNullTermString(realNameLen)
		tableNameLen := int(reader.parseInt())
		tableName := reader.parseNullTermString(tableNameLen)

		isNullable := reader.parseByte() != 1 // the byte is 1 for NOT NULL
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

// parseTypeCode reads a CAS type code and returns it with the number of
// bytes it took. Bit 0x80 of the first byte means a second type byte
// follows. For a collection, bits 0x60 of the first byte hold the collection
// kind and the second byte is only its element type, so the kind must be
// kept: recording the element type would decode the collection's cells as
// that type.
func parseTypeCode(reader *PacketReader) (int, int) {
	first := int(reader.parseByte())
	if first&0x80 == 0 {
		return first, 1
	}
	colType := int(reader.parseByte())
	switch first & 0x60 {
	case 0x20:
		colType = TypeSet
	case 0x40:
		colType = TypeMultiset
	case 0x60:
		colType = TypeSequence
	}
	return colType, 2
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

// isZeroDate reports whether the next value, of type colType, is CUBRID's zero
// date (0000-00-00, a value of its own, not NULL). time.Date would turn its
// year, month and day of 0 into a real date in the year before year 0. It does
// not consume anything.
func isZeroDate(reader *PacketReader, colType int) bool {
	switch colType {
	case TypeDate, TypeDatetime, TypeTimestamp,
		TypeTimestampTZ, TypeTimestampLTZ, TypeDatetimeTZ, TypeDatetimeLTZ:
	default:
		return false
	}
	const size = 3 * SizeShort // year, month, day
	return reader.err == nil && reader.bytesRemaining() >= size &&
		bytes.Equal(reader.buf[reader.offset:reader.offset+size], make([]byte, size))
}

// readValue reads and returns a single typed column value.
func readValue(reader *PacketReader, colType int, size int) interface{} {
	if isZeroDate(reader, colType) {
		reader.take(size)
		return undecodableValue("the zero date 0000-00-00 has no time.Time value; " +
			"select CAST(column AS VARCHAR), or NULLIF(column, DATE'0000-00-00') to read it as NULL")
	}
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
	case TypeTimestampTZ, TypeTimestampLTZ:
		return reader.parseZoned(false)
	case TypeDatetimeTZ, TypeDatetimeLTZ:
		return reader.parseZoned(true)
	case TypeBit, TypeVarBit:
		return reader.parseRawBytes(size)
	case TypeBlob, TypeClob:
		// The cell holds the LOB locator, not the content, which the driver
		// does not read yet.
		reader.take(size)
		name := typeName(colType)
		return undecodableValue(name + " content cannot be read yet; select " +
			map[int]string{TypeBlob: "BLOB_TO_BIT", TypeClob: "CLOB_TO_CHAR"}[colType] + "(column) instead")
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
				// The cell starts with the value's own type code, one or
				// two bytes (see parseTypeCode): a column whose type the
				// server cannot know at PREPARE, such as SELECT ?, sends
				// each value's type with it. A cell with nothing after the
				// type is read as NULL, as before.
				if size <= 0 {
					reader.take(size) // a negative size is malformed
					row[j] = nil
					continue
				}
				var typeLen int
				colType, typeLen = parseTypeCode(reader)
				size -= typeLen
				if size < 0 {
					reader.fail("column %d has a %d-byte value shorter than its type code", j, size+typeLen)
					return nil
				}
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
	return writePrepareAndExecute(sql, execMode{autoCommit: autoCommit}, casInfo)
}

func writePrepareAndExecute(sql string, mode execMode, casInfo [SizeCASInfo]byte) []byte {
	w := newPacketWriter()
	w.writeByte(FuncPrepareAndExecute)
	w.addInt(3) // arg count
	w.writeNullTermString(sql)
	w.addByte(PrepareNormal)
	if mode.autoCommit {
		w.addByte(1)
	} else {
		w.addByte(0)
	}
	w.addByte(ExecuteQueryAll | mode.executeFlag())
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

	if protoVersion > 1 && reader.parseByte() == 1 {
		res.StatementType, res.BindCount, res.Columns = parseColumnInfo(reader)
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

// ─── Generated keys (FC=34) ───────────────────────────────────────────────────

// writeGetGeneratedKeys returns a GET_GENERATED_KEYS request packet for the
// last execution of queryHandle. The CAS answers only if that execution was
// sent with ExecuteReturnGeneratedKeys and its transaction is still open.
func writeGetGeneratedKeys(queryHandle int, casInfo [SizeCASInfo]byte) []byte {
	w := newPacketWriter()
	w.writeByte(FuncGetGeneratedKeys)
	w.addInt(int32(queryHandle)) // #nosec G115 -- query handles are issued by the CAS as signed INTs (parsed with parseInt), so they fit int32
	payload := w.toBytes()
	return append(buildProtocolHeader(len(payload), casInfo), payload...)
}

// generatedKeys is what the driver uses of a GET_GENERATED_KEYS reply.
type generatedKeys struct {
	// value is the AUTO_INCREMENT value of the first row that got one, or nil
	// if no row did. With several such columns it is the first of them.
	value interface{}
	// fromCAS says that the CAS inserted row by row instead of the database
	// server. The row count of the EXECUTE reply is then wrong if the
	// statement has more than one row. value is not set.
	fromCAS bool
}

// errKeysUnreadable reports a reply that counts generated keys without their
// values.
var errKeysUnreadable = errors.New("cubrid: the server returned the generated keys without their values")

// parseGeneratedKeys parses a GET_GENERATED_KEYS reply (cas_execute.c
// ux_get_generated_keys): a result set with one row for each inserted row that
// got a generated value, and the AUTO_INCREMENT columns of the table. A column
// is described only by its type, scale, precision and name. Without rows there
// are no columns either.
//
// The CAS reads the rows back to send their values. If it cannot read a row,
// it leaves out the value, and if that is the first row, the description of the
// columns too, which makes the rest of the reply undecodable. That happens for
// a user without the SELECT privilege, and now and then while other sessions
// change the schema. The number of rows is right even then, so such a reply is
// errKeysUnreadable, not a malformed one.
func parseGeneratedKeys(data []byte) (*generatedKeys, error) {
	reader := newPacketReader(data)
	reader.parseRawBytes(SizeCASInfo)
	code := reader.parseInt()
	if reader.err != nil {
		return nil, reader.err
	}
	if code < 0 {
		return nil, raiseError(reader, code, len(data)-SizeCASInfo-SizeInt)
	}
	keys := &generatedKeys{fromCAS: reader.parseByte() == StmtInsert}
	total := int(reader.parseInt())
	if !reader.checkCount(total, minRowHeaderSize, "tuple count") {
		return nil, reader.err
	}
	if total == 0 || keys.fromCAS {
		return keys, nil
	}
	reader.parseByte() // is_updatable
	colCount := int(reader.parseInt())
	if !reader.checkCount(colCount, SizeByte+SizeShort+2*SizeInt, "column count") {
		return nil, errKeysUnreadable
	}
	columns := make([]ColumnMetaData, 0, colCount)
	for i := 0; i < colCount; i++ {
		colType, _ := parseTypeCode(reader)
		reader.parseShort() // scale
		reader.parseInt()   // precision
		reader.parseNullTermString(int(reader.parseInt()))
		if colType == TypeNull {
			return nil, errKeysUnreadable // not a description of a column
		}
		columns = append(columns, ColumnMetaData{ColumnType: colType})
	}
	reader.parseInt() // number of rows in this reply, all of them
	if first := parseRowData(reader, 1, columns, StmtInsert); len(first) == 1 && colCount > 0 {
		keys.value = first[0][0]
	}
	if reader.err != nil || keys.value == nil {
		return nil, errKeysUnreadable
	}
	return keys, nil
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

// WriteExecute returns an EXECUTE request packet (FC=3) that runs the
// prepared statement queryHandle with args bound as typed parameters (see
// writeExecute for the layout and addBindValue for the accepted types). The
// SQL text is never changed: the values travel next to it.
//
// WriteExecute cannot report an argument it has no verified encoding for (a
// type other than nil, bool, int64, float64, string, []byte or time.Time; a
// NaN or infinite float64; a time.Time whose UTC year is outside 1..9999). It
// returns nil for such arguments instead of guessing a representation.
func WriteExecute(
	queryHandle int,
	stmtType int,
	args []driver.Value,
	autoCommit bool,
	casInfo [SizeCASInfo]byte,
) []byte {
	binds, err := encodeBindArgs(args)
	if err != nil {
		return nil
	}
	return writeExecute(queryHandle, stmtType, binds, execMode{autoCommit: autoCommit}, casInfo)
}

// writeExecute returns an EXECUTE request packet (FC=3) for queryHandle with
// the bound values binds, as encodeBindArgs returns them.
//
// The CAS reads EXECUTE as a list of length-prefixed arguments (cas_function.c
// fn_execute_internal, protocol version 1 or later): query handle, execute
// flag, max column size, max row count, parameter modes (NULL unless a CALL
// has OUT parameters), fetch flag, autocommit, forward-only, cache time and
// query timeout. Every argument after those ten is a bound value, sent as two
// arguments, its CCI type code and its bytes. The CAS rejects a request whose
// pair count differs from the statement's placeholder count (CAS_ER_NUM_BIND)
// before executing anything. TestBindWireProbeIntegration checks this layout
// against a real CUBRID server.
func writeExecute(
	queryHandle int,
	stmtType int,
	binds []byte,
	mode execMode,
	casInfo [SizeCASInfo]byte,
) []byte {
	fetchFlag := byte(0)
	if stmtType == StmtSelect {
		fetchFlag = 1
	}
	autoCommitFlag := byte(0)
	if mode.autoCommit {
		autoCommitFlag = 1
	}
	w := newPacketWriter()
	w.writeByte(FuncExecute)
	w.addInt(int32(queryHandle)) // #nosec G115 -- query handles are issued by the CAS as signed INTs (parsed with parseInt), so they fit int32
	w.addByte(ExecuteNormal | mode.executeFlag())
	w.addInt(0) // max_col_size
	w.addInt(0) // max_row_size
	w.addNull() // parameter modes: none (no OUT parameters)
	w.addByte(fetchFlag)
	w.addByte(autoCommitFlag)
	w.addByte(1) // forward_only
	w.addCacheTime()
	w.addInt(0) // query timeout
	w.writeRawBytes(binds)
	payload := w.toBytes()
	return append(buildProtocolHeader(len(payload), casInfo), payload...)
}

// ExecuteResult holds the parsed EXECUTE response.
type ExecuteResult struct {
	TotalTupleCount int
	ResultInfos     []ResultInfo
	TupleCount      int
	Rows            [][]interface{}
	// Columns and StatementType are set only when the reply carries its own
	// column information, which the CAS sends when the SQL text holds several
	// statements. They describe the first statement's result and replace what
	// ParsePrepare returned.
	Columns       []ColumnMetaData
	StatementType int
}

// parseColumnInfo reads the column-information block that follows a set
// includes_column_info byte. Its layout is that of the PREPARE reply after
// the query handle.
func parseColumnInfo(reader *PacketReader) (stmtType, bindCount int, columns []ColumnMetaData) {
	reader.parseInt() // result cache lifetime
	stmtType = int(reader.parseByte())
	bindCount = int(reader.parseInt())
	reader.parseByte() // is_updatable
	colCount := int(reader.parseInt())
	return stmtType, bindCount, parseColumnMetadata(reader, colCount)
}

// ParseExecute parses an EXECUTE response.
// columns must be the column metadata returned by ParsePrepare. A reply for
// several statements carries its own, returned in ExecuteResult.Columns.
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

	if protoVersion > 1 && reader.parseByte() == 1 {
		res.StatementType, _, res.Columns = parseColumnInfo(reader)
		columns, stmtType = res.Columns, res.StatementType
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

// encodeBindArgs returns args encoded as EXECUTE bind arguments (see
// addBindValue), or an error naming the first argument that has no verified
// encoding. Callers encode before sending anything, so a rejected argument
// never leaves a request half sent.
func encodeBindArgs(args []driver.Value) ([]byte, error) {
	w := newPacketWriter()
	for i, arg := range args {
		if err := addBindValue(w, arg); err != nil {
			return nil, fmt.Errorf("cubrid: parameter %d: %w", i+1, err)
		}
	}
	return w.toBytes(), nil
}

// addBindValue appends one bound parameter as the two CAS arguments the CAS
// reads for it (cas_execute.c netval_to_dbval): the CCI type code, then the
// value. Only the database/sql value types are accepted, each with the type
// the CAS stores it as:
//
//	nil        NULL (an empty value argument)
//	bool       SHORT, 1 or 0
//	int64      BIGINT, 8 bytes
//	float64    DOUBLE, 8 bytes; NaN and infinities are rejected
//	string     STRING, the UTF-8 bytes and a terminating NUL
//	[]byte     VARBIT, the raw bytes
//	time.Time  DATETIME in UTC to the millisecond, seven SHORTs
//
// An empty []byte is sent as an empty STRING instead: the CAS reads a
// zero-length value as NULL, while an empty STRING is stored in a BIT VARYING
// column as X” and compares equal to X” (checked against CUBRID 11.4).
//
// Anything else returns an error: a value is never stringified or guessed.
func addBindValue(w *PacketWriter, arg driver.Value) error {
	switch v := arg.(type) {
	case nil:
		w.addByte(TypeNull)
		w.addNull()
	case bool:
		w.addByte(TypeShort)
		if v {
			w.addShort(1)
		} else {
			w.addShort(0)
		}
	case int64:
		w.addByte(TypeBigInt)
		w.addLong(v)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return &ProgrammingError{CubridError{Code: -1,
				Message: "non-finite float64 parameters (NaN or infinity) are not supported"}}
		}
		w.addByte(TypeDouble)
		w.addDouble(v)
	case string:
		w.addByte(TypeString)
		w.writeNullTermString(v)
	case []byte:
		if len(v) == 0 {
			w.addByte(TypeString)
			w.writeNullTermString("")
			break
		}
		w.addByte(TypeVarBit)
		w.addBytes(v)
	case time.Time:
		v = v.UTC()
		if y := v.Year(); y < 1 || y > 9999 {
			return &ProgrammingError{CubridError{Code: -1,
				Message: fmt.Sprintf("time.Time parameter has year %d (UTC); CUBRID DATETIME supports years 1 to 9999", y)}}
		}
		w.addByte(TypeDatetime)
		w.addDatetime(v)
	default:
		return fmt.Errorf("unsupported parameter type %T", arg)
	}
	return nil
}

// CAS error indicator and the CAS_ER_STMT_POOLING code, in the current
// numbering and in the older one (code + 9000) that the CAS sends to clients
// that did not announce the renewed error codes, as this driver does not.
const (
	casErrorIndicator      = -1
	casErStmtPooling       = -10024
	casErStmtPoolingLegacy = -1024
)

// isStmtPoolingReply reports whether resp is the CAS's CAS_ER_STMT_POOLING
// error reply: the CAS no longer has a valid plan for the handle and did not
// run the statement. The error indicator distinguishes it from a database
// error with the same number.
func isStmtPoolingReply(resp []byte) bool {
	reader := newPacketReader(resp)
	reader.parseRawBytes(SizeCASInfo)
	indicator := reader.parseInt()
	code := reader.parseInt()
	return reader.err == nil && indicator == casErrorIndicator &&
		(code == casErStmtPooling || code == casErStmtPoolingLegacy)
}
