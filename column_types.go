package cubrid

import (
	"database/sql/driver"
	"reflect"
	"regexp"
	"time"
)

var (
	_ driver.RowsColumnTypeDatabaseTypeName = (*rows)(nil)
	_ driver.RowsColumnTypeLength           = (*rows)(nil)
	_ driver.RowsColumnTypeNullable         = (*rows)(nil)
	_ driver.RowsColumnTypePrecisionScale   = (*rows)(nil)
	_ driver.RowsColumnTypeScanType         = (*rows)(nil)
)

var (
	scanTypeInt64   = reflect.TypeOf(int64(0))
	scanTypeFloat64 = reflect.TypeOf(float64(0))
	scanTypeString  = reflect.TypeOf("")
	scanTypeBytes   = reflect.TypeOf([]byte(nil))
	scanTypeTime    = reflect.TypeOf(time.Time{})
	scanTypeAny     = reflect.TypeOf((*interface{})(nil)).Elem()
)

func (r *rows) column(i int) (ColumnMetaData, bool) {
	if i < 0 || i >= len(r.columns) {
		return ColumnMetaData{}, false
	}
	return r.columns[i], true
}

// ColumnTypeLength returns the declared length of a character column in
// characters and of a BIT or BIT VARYING column in bits. ok is false for
// other types, and for an expression whose length the server does not know
// (it sends -1 or 0).
func (r *rows) ColumnTypeLength(i int) (length int64, ok bool) {
	col, found := r.column(i)
	if !found || col.Precision <= 0 {
		return 0, false
	}
	switch col.ColumnType {
	case TypeChar, TypeString, TypeNChar, TypeVarNChar, TypeBit, TypeVarBit:
		return int64(col.Precision), true
	default:
		return 0, false
	}
}

// mayAddNulls matches SQL whose result can hold NULL in a NOT NULL column: an
// outer join, written with JOIN or with CUBRID's (+) operator, and GROUP BY ...
// WITH ROLLUP. It also matches an inner join and such text in a literal or a
// comment, which only makes the answer "unknown".
var mayAddNulls = regexp.MustCompile(`(?is)\bjoin\b|\brollup\b|\+(\s|/\*.*?\*/|--[^\n]*\n)*\)`)

// ColumnTypeNullable reports whether the column can hold NULL. The server
// sends the declaration of the table column, not the nullability of the
// result: a NOT NULL column is marked as such on the optional side of an outer
// join too. So "not nullable" is reported only for a statement that cannot add
// NULLs of its own (see mayAddNulls). ok is false otherwise, and for
// expressions and derived columns, for which the server sends no table.
func (r *rows) ColumnTypeNullable(i int) (nullable, ok bool) {
	col, found := r.column(i)
	if !found || col.TableName == "" {
		return false, false
	}
	if col.IsNullable {
		return true, true
	}
	return false, !mayAddNulls.MatchString(r.query)
}

// ColumnTypePrecisionScale returns the precision and scale of a NUMERIC
// column. The server also sends a display width as the precision of other
// types (10 for INTEGER), which is not a decimal size.
func (r *rows) ColumnTypePrecisionScale(i int) (precision, scale int64, ok bool) {
	col, found := r.column(i)
	if !found || col.ColumnType != TypeNumeric || col.Precision <= 0 {
		return 0, 0, false
	}
	return int64(col.Precision), int64(col.Scale), true
}

// ColumnTypeScanType returns the Go type of the non-NULL values that Next
// returns for the column (see readValue). It is interface{} when the type is
// only known per value (a CALL result, or a column such as SELECT ?) and for
// types whose values the driver cannot read yet.
func (r *rows) ColumnTypeScanType(i int) reflect.Type {
	col, found := r.column(i)
	if !found || r.stmtType == StmtCallSP {
		return scanTypeAny
	}
	switch col.ColumnType {
	case TypeShort, TypeInt, TypeBigInt:
		return scanTypeInt64
	case TypeFloat, TypeDouble, TypeMonetary:
		return scanTypeFloat64
	case TypeChar, TypeString, TypeNChar, TypeVarNChar, TypeEnum, TypeNumeric:
		return scanTypeString
	case TypeBit, TypeVarBit:
		return scanTypeBytes
	case TypeDate, TypeTime, TypeTimestamp, TypeDatetime,
		TypeTimestampTZ, TypeTimestampLTZ, TypeDatetimeTZ, TypeDatetimeLTZ:
		return scanTypeTime
	default:
		return scanTypeAny
	}
}
