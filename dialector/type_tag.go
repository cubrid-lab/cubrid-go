package dialector

import (
	"regexp"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// taggedType returns the SQL type that the `type` tag of the field asks for, or
// "" if it names none. GORM reads the words bool, int, uint, float, string, time
// and bytes, in any case, as its own type names, not as SQL types; DataTypeOf
// maps those.
func taggedType(field *schema.Field) string {
	switch field.DataType {
	case schema.Bool, schema.Int, schema.Uint, schema.Float, schema.String, schema.Time, schema.Bytes:
		return ""
	}
	sqlType := string(field.DataType)
	if sqlType == "" || sqlType != field.TagSettings["TYPE"] {
		return ""
	}
	if field.AutoIncrement && !strings.Contains(strings.ToUpper(sqlType), "AUTO_INCREMENT") {
		sqlType += " AUTO_INCREMENT"
	}
	return sqlType
}

// varchar256 matches the ways to write VARCHAR(256) in a tag.
var varchar256 = regexp.MustCompile(`(?i)^\s*(VARCHAR|CHAR(ACTER)?\s+VARYING)\s*\(\s*256\s*\)`)

// MigrateColumn compares an existing column with its field, for AutoMigrate. A
// column whose field has a type tag stays as it is: the SQL that GORM sends to
// change a type is a syntax error on CUBRID, and changing a type can fail or
// lose data, so that is left to the application. Earlier releases ignored the
// tag and created such columns as VARCHAR(256). AutoMigrate logs a warning for
// a column that still looks like that.
func (m *Migrator) MigrateColumn(dst interface{}, field *schema.Field, column gorm.ColumnType) error {
	if taggedType(field) == "" {
		return m.Migrator.MigrateColumn(dst, field, column)
	}
	want := m.DataTypeOf(field)
	length, _ := column.Length()
	if field.IgnoreMigration || length != 256 || !strings.EqualFold(column.DatabaseTypeName(), "VARCHAR") || varchar256.MatchString(want) {
		return nil
	}
	return m.RunWithValue(dst, func(stmt *gorm.Statement) error {
		m.DB.Logger.Warn(m.DB.Statement.Context,
			"cubrid: column %q.%q is VARCHAR(256), but its type tag says %s; AutoMigrate does not change it",
			stmt.Table, field.DBName, want)
		return nil
	})
}
