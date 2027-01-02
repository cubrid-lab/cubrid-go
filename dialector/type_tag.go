package dialector

import (
	"fmt"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/migrator"
	"gorm.io/gorm/schema"
)

// taggedType returns the SQL type from a field's tag or the key it refers to.
// It also recognizes the base type of an untagged auto-increment key. It is ""
// if the field should use default type mapping.
func taggedType(field *schema.Field, db *gorm.DB) string {
	sqlType, generated := tagOrKeyType(field, nil, db)
	if sqlType == "" {
		sqlType = generated
	}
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
func tagOrKeyType(field *schema.Field, seen []*schema.Field, db *gorm.DB) (tag, generated string) {
	for _, earlier := range seen {
		if earlier == field {
			return ownTagType(field), ""
		}
	}
	keys, active := referredKeysWithMigration(field)
	var ignoredGenerated string
	var hasActive bool
	for i, key := range keys {
		hasActive = hasActive || active[i]
		keyTag, keyGenerated := tagOrKeyType(key, append(seen, field), db)
		if key.AutoIncrement {
			if custom := customGeneratedKeyType(key, db); custom != "" {
				// GORM checks the hook before mapping a key, even if it has a tag.
				if keyTag != "" {
					keyTag = custom
				} else {
					keyGenerated = custom
				}
			}
		}
		if keyTag != "" {
			return typeOnly(keyTag), ""
		}
		// Keep the first fallback within each group. A relation that does
		// not migrate its constraint must not override a migrated relation.
		// Keep looking for an explicit tag, which still has precedence.
		fallback := &ignoredGenerated
		if active[i] {
			fallback = &generated
		}
		if *fallback == "" {
			*fallback = keyGenerated
			if *fallback == "" && key.AutoIncrement {
				*fallback = autoIncrementType(key)
			}
		}
	}
	if len(keys) > 0 {
		if !hasActive {
			generated = ignoredGenerated
		}
		return "", generated
	}
	return ownTagType(field), ""
}

// customGeneratedKeyType mirrors GORM's type hook for a referenced generated key.
// Use the migration session and the key, not the foreign field.
func customGeneratedKeyType(key *schema.Field, db *gorm.DB) string {
	if db == nil || key.IndirectFieldType == nil {
		return ""
	}
	if dataTyper, ok := reflect.New(key.IndirectFieldType).Interface().(migrator.GormDataTypeInterface); ok {
		return typeOnly(dataTyper.GormDBDataType(db, key))
	}
	return ""
}

// typeOnly returns the type from a type tag without what follows it, such as NOT
// NULL, UNIQUE, DEFAULT or COMMENT. These say something about the key, but not
// about the foreign keys that refer to it.
func typeOnly(tag string) string {
	depth, end := 0, 0
	for _, loc := range typeTokenPattern.FindAllStringIndex(tag, -1) {
		token := tag[loc[0]:loc[1]]
		if strings.HasPrefix(token, "/*") || strings.HasPrefix(token, "--") || strings.HasPrefix(token, "//") {
			continue
		}
		if depth == 0 {
			switch strings.ToUpper(token) {
			case "AUTO_INCREMENT", "AUTOINCREMENT", "NOT", "NULL", "UNIQUE", "PRIMARY", "FOREIGN", "REFERENCES", "CONSTRAINT", "CHECK", "DEFAULT", "SHARED", "COMMENT", "ON":
				return strings.TrimSpace(tag[:end])
			}
		}
		if token == "(" {
			depth++
		} else if token == ")" && depth > 0 {
			depth--
		}
		end = loc[1]
	}
	return strings.TrimSpace(tag[:end])
}

// Recognize the same default SQL quote, comment and word boundaries as the
// driver's statement scanner. In particular, # and non-ASCII bytes can be
// part of an identifier, and quoted identifiers need not use double quotes.
// The type's parenthesized arguments are not column modifiers.
var typeTokenPattern = regexp.MustCompile(
	`(?s)'(?:''|[^'])*(?:'|$)|"(?:""|[^"])*(?:"|$)|` +
		"`(?:``|[^`])*(?:`|$)|" +
		`\[[^\]]*(?:\]|$)|/\*.*?(?:\*/|$)|(?:--|//)[^\r\n]*|[A-Za-z0-9_#\x{80}-\x{10FFFF}]+|[^\s]`)

// referredKeys returns the keys that field refers to as a foreign key, in a
// fixed order. GORM does not note a polymorphic relation at the foreign key;
// there, ownTagType finds the type that GORM copied.
func referredKeys(field *schema.Field) []*schema.Field {
	keys, _ := referredKeysWithMigration(field)
	return keys
}

// referredKeysWithMigration also records which associations are eligible to
// produce a migrated foreign-key constraint. An ignored association still
// supplies type metadata when there are no active associations.
func referredKeysWithMigration(field *schema.Field) ([]*schema.Field, []bool) {
	if field.Schema == nil {
		return nil, nil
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
	var active []bool
	for _, name := range names {
		rel := relationships.Relations[name]
		for _, ref := range rel.References {
			// The relations of a join table that the application brings still
			// name the fields of the one that GORM made.
			foreign := ref.ForeignKey == field ||
				rel.Schema == field.Schema && !ref.OwnPrimaryKey && ref.ForeignKey.DBName == field.DBName
			if foreign && ref.PrimaryKey != nil && ref.PrimaryKey != field {
				keys = append(keys, ref.PrimaryKey)
				active = append(active, rel.Field == nil ||
					(!rel.Field.IgnoreMigration && rel.Field.TagSettings["CONSTRAINT"] != "-"))
			}
		}
	}
	return keys, active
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
	if sqlType == field.TagSettings["TYPE"] {
		return sqlType
	}
	if field.DataType == field.GORMDataType {
		return ""
	}
	return typeOnly(sqlType) // GORM copied the tag of a key
}

// MigrateColumn compares an existing column with its field, for AutoMigrate. The
// column stays as it is: the SQL that GORM sends to change one, ALTER COLUMN ...
// TYPE, is a syntax error on CUBRID, and changing a type can fail or lose data,
// so that is left to the application. AutoMigrate logs a warning if the column
// is not what the model says. A field with a type tag often differs in a table
// of an earlier release, which ignored the tag and created a VARCHAR(256). The
// default is not compared, because the driver cannot tell that of a column.
func (m *Migrator) MigrateColumn(dst interface{}, field *schema.Field, column gorm.ColumnType) error {
	if field.IgnoreMigration {
		return nil
	}
	is, want := describeColumn(column), m.DataTypeOf(field)
	differs := differsFrom(column, want)
	if nullable, known := column.Nullable(); known && !field.PrimaryKey {
		inType := notNullInType.MatchString(quotedText.ReplaceAllString(want, "''"))
		if nullable && (field.NotNull || inType) {
			is, differs = is+" without NOT NULL", true
			if !inType {
				want += " NOT NULL"
			}
		} else if !nullable && !field.NotNull && !inType {
			is, differs = is+" NOT NULL", true
		}
	}
	if !differs {
		return nil
	}
	return m.RunWithValue(dst, func(stmt *gorm.Statement) error {
		m.DB.Logger.Warn(m.DB.Statement.Context,
			"cubrid: column %q.%q is %s, but the model says %s; AutoMigrate does not change it",
			stmt.Table, field.DBName, is, want)
		return nil
	})
}

// notNullInType finds a type tag that makes the column NOT NULL by itself. Words
// inside quotes, as in ENUM('NOT NULL'), do not count, so quotedText is taken out
// first.
var (
	notNullInType = regexp.MustCompile(`(?i)\b(?:NOT\s+NULL|PRIMARY\s+KEY)\b`)
	quotedText    = regexp.MustCompile(`'[^']*'`)
)

// describeColumn returns the type of a column as the server reports it.
func describeColumn(column gorm.ColumnType) string {
	text := column.DatabaseTypeName()
	if precision, scale, ok := column.DecimalSize(); ok {
		return fmt.Sprintf("%s(%d,%d)", text, precision, scale)
	}
	if length, ok := column.Length(); ok {
		return fmt.Sprintf("%s(%d)", text, length)
	}
	return text
}

// differsFrom reports whether an existing column has another type, length or
// decimal size than sqlType, the type tag or what DataTypeOf chose. It says no if
// it cannot tell, for example for a type that it does not know. Only a
// VARCHAR(256) column is then reported, because that is what earlier releases
// created for any tag.
func differsFrom(column gorm.ColumnType, sqlType string) bool {
	name := column.DatabaseTypeName()
	length, hasLength := column.Length()
	want := typeInTag.FindStringSubmatch(strings.Join(strings.Fields(strings.ToLower(sqlType)), " "))
	if want != nil && want[1] == "string" {
		want[1], want[2] = "varchar", "1073741823" // the server does not tell them apart
	}
	if want == nil || serverTypeNames[want[1]] == "" || strings.Contains(want[4], "time zone") ||
		want[2] == "" && serverTypeNames[want[1]] == "VARCHAR" ||
		want[2] != "" && serverTypeNames[want[1]] == "FLOAT" { // FLOAT(n) can be a DOUBLE
		return name == "VARCHAR" && length == 256
	}
	if name == "" || name == "UNKNOWN" {
		return false
	}
	if name != serverTypeNames[want[1]] {
		return true
	}
	if want[2] == "" {
		return false
	}
	size, _ := strconv.ParseInt(want[2], 10, 64)
	if precision, scale, ok := column.DecimalSize(); ok {
		wantScale, _ := strconv.ParseInt(want[3], 10, 64) // NUMERIC(10) is NUMERIC(10,0)
		return precision != size || scale != wantScale
	}
	return hasLength && length != size
}

// typeInTag splits a type, in lower case and with single spaces, into its name,
// its length or precision, its scale, and the rest.
var typeInTag = regexp.MustCompile(`^([a-z]+(?: varying| precision)?) ?(?:\( ?(\d+) ?(?:, ?(\d+) ?)?\))?(.*)$`)

// serverTypeNames maps the names of types in SQL to those that the driver
// reports.
var serverTypeNames = map[string]string{
	"char": "CHAR", "character": "CHAR",
	"varchar": "VARCHAR", "char varying": "VARCHAR", "character varying": "VARCHAR",
	"bit": "BIT", "bit varying": "BIT VARYING",
	"smallint": "SMALLINT", "short": "SMALLINT", "int": "INTEGER", "integer": "INTEGER", "bigint": "BIGINT",
	"numeric": "NUMERIC", "decimal": "NUMERIC", "dec": "NUMERIC",
	"float": "FLOAT", "real": "FLOAT", "double": "DOUBLE", "double precision": "DOUBLE", "monetary": "MONETARY",
	"date": "DATE", "time": "TIME", "timestamp": "TIMESTAMP", "datetime": "DATETIME",
	"blob": "BLOB", "clob": "CLOB",
}
