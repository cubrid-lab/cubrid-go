package dialector

import (
	"regexp"
	"sort"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// taggedType returns the SQL type that a `type` tag asks for: the tag of the
// field or, for a foreign key, that of the key it refers to. It is "" if no tag
// names a type.
func taggedType(field *schema.Field) string {
	sqlType := tagOrKeyType(field, nil)
	if sqlType != "" && field.AutoIncrement && !strings.Contains(strings.ToUpper(sqlType), "AUTO_INCREMENT") {
		sqlType += " AUTO_INCREMENT"
	}
	return sqlType
}

// tagOrKeyType looks up the keys that field refers to, because CUBRID refuses a
// foreign key with another type than its key. GORM copies the type to the
// foreign key, but not in every case: not when the tag has AUTO_INCREMENT, and
// not always when the key is a foreign key itself. seen holds the fields that
// were looked at on the way here.
func tagOrKeyType(field *schema.Field, seen []*schema.Field) string {
	for _, earlier := range seen {
		if earlier == field {
			return ownTagType(field)
		}
	}
	keys := referredKeys(field)
	for _, key := range keys {
		if sqlType := tagOrKeyType(key, append(seen, field)); sqlType != "" {
			return keyOnly.ReplaceAllString(sqlType, "")
		}
	}
	if len(keys) > 0 {
		return ""
	}
	return ownTagType(field)
}

// keyOnly matches what a type tag can say about a key, but not about the
// foreign keys that refer to it.
var keyOnly = regexp.MustCompile(`(?i)\s+(AUTO_INCREMENT(\s*\([^)]*\))?|PRIMARY\s+KEY)`)

// referredKeys returns the keys that field refers to as a foreign key, in a
// fixed order. GORM does not note a polymorphic relation at the foreign key;
// there, ownTagType finds the type that GORM copied.
func referredKeys(field *schema.Field) []*schema.Field {
	if field.Schema == nil {
		return nil
	}
	relationships := &field.Schema.Relationships
	relationships.Mux.RLock()
	defer relationships.Mux.RUnlock()
	names := make([]string, 0, len(relationships.Relations))
	for name := range relationships.Relations {
		names = append(names, name)
	}
	sort.Strings(names)
	var keys []*schema.Field
	for _, name := range names {
		rel := relationships.Relations[name]
		for _, ref := range rel.References {
			// The relations of a join table that the application brings still
			// name the fields of the one that GORM made.
			foreign := ref.ForeignKey == field ||
				rel.Schema == field.Schema && !ref.OwnPrimaryKey && ref.ForeignKey.DBName == field.DBName
			if foreign && ref.PrimaryKey != nil && ref.PrimaryKey != field {
				keys = append(keys, ref.PrimaryKey)
			}
		}
	}
	return keys
}

// ownTagType returns the type tag of the field, or the one that GORM copied to
// it, or "". GORM reads the words bool, int, uint, float, string, time and
// bytes, in any case, as its own type names, not as SQL types; DataTypeOf maps
// those. The name that a Go type gives itself in GormDataType is no tag either.
func ownTagType(field *schema.Field) string {
	switch field.DataType {
	case schema.Bool, schema.Int, schema.Uint, schema.Float, schema.String, schema.Time, schema.Bytes:
		return ""
	}
	sqlType := string(field.DataType)
	if sqlType != field.TagSettings["TYPE"] && field.DataType == field.GORMDataType {
		return ""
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
