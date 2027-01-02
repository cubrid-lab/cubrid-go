// Package dialector provides a GORM dialector for CUBRID databases.
//
// Usage:
//
//	import (
//	    "gorm.io/gorm"
//	    cubrid "github.com/cubrid-lab/cubrid-go/dialector"
//	)
//
//	db, err := gorm.Open(cubrid.Open("cubrid://dba:@localhost:33000/demodb"), &gorm.Config{})
package dialector

import (
	"database/sql"
	"fmt"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/callbacks"
	"gorm.io/gorm/clause"
	"gorm.io/gorm/logger"
	"gorm.io/gorm/migrator"
	"gorm.io/gorm/schema"

	// Register the cubrid driver with database/sql.
	_ "github.com/cubrid-lab/cubrid-go"
)

// Dialector is the GORM dialector for CUBRID.
type Dialector struct {
	DSN  string
	conn gorm.ConnPool

	owners int32 // see namesArePerOwner
}

// Open creates a new CUBRID dialector from a DSN string.
func Open(dsn string) gorm.Dialector {
	return &Dialector{DSN: dsn}
}

// OpenDB creates a new CUBRID dialector from an existing *sql.DB.
func OpenDB(db *sql.DB) gorm.Dialector {
	return &Dialector{conn: db}
}

// Name returns the dialector name used in GORM.
func (d *Dialector) Name() string { return "cubrid" }

// Initialize configures the GORM DB instance for CUBRID.
func (d *Dialector) Initialize(db *gorm.DB) error {
	if d.conn != nil {
		db.ConnPool = d.conn
	} else {
		sqlDB, err := sql.Open("cubrid", d.DSN)
		if err != nil {
			return err
		}
		db.ConnPool = sqlDB
	}

	// Register callbacks shared with MySQL-like databases.
	config := &callbacks.Config{
		LastInsertIDReversed: false,
		UpdateClauses:        updateClauses,
		DeleteClauses:        deleteClauses,
	}
	callbacks.RegisterDefaultCallbacks(db, config)
	if err := registerLimitChecks(db); err != nil {
		return fmt.Errorf("cubrid: register limit checks: %w", err)
	}
	if err := registerLinkedRows(db); err != nil {
		return fmt.Errorf("cubrid: register linked row callbacks: %w", err)
	}
	if err := registerRowError(db); err != nil {
		return fmt.Errorf("cubrid: register row error callback: %w", err)
	}
	if err := db.Callback().Create().Replace("gorm:create", createRowByRow(callbacks.Create(config))); err != nil {
		return fmt.Errorf("cubrid: register create callback: %w", err)
	}

	for k, v := range d.ClauseBuilders() {
		// Keep a builder that the application set in gorm.Config.
		if _, set := db.ClauseBuilders[k]; !set {
			db.ClauseBuilders[k] = v
		}
	}

	return nil
}

// ClauseBuilders returns CUBRID-specific clause builders.
func (d *Dialector) ClauseBuilders() map[string]clause.ClauseBuilder {
	return map[string]clause.ClauseBuilder{
		"ON CONFLICT": buildOnConflictClause,
		"LIMIT":       buildLimitClause,
		"FOR":         buildLockingClause,
		"INSERT": func(c clause.Clause, builder clause.Builder) {
			c.Build(builder)
		},
	}
}

// DefaultValueOf returns the value that asks the server for the default of a
// field. GORM needs it for a slice in which only some rows have a value for the
// field. For NULL, an AUTO_INCREMENT column gets a generated key.
func (d *Dialector) DefaultValueOf(field *schema.Field) clause.Expression {
	if field.AutoIncrement {
		return clause.Expr{SQL: "NULL"}
	}
	return clause.Expr{SQL: "DEFAULT"}
}

// BindVarTo writes a `?` placeholder.
func (d *Dialector) BindVarTo(writer clause.Writer, stmt *gorm.Statement, v interface{}) {
	_ = writer.WriteByte('?')
}

// QuoteTo writes a CUBRID-quoted identifier using double-quotes. A dot stands
// between an owner and a table, or between a table and a column, so the parts
// are quoted one by one.
func (d *Dialector) QuoteTo(writer clause.Writer, str string) {
	for i, part := range strings.Split(str, ".") {
		if i > 0 {
			_ = writer.WriteByte('.')
		}
		_, _ = writer.WriteString(`"` + strings.ReplaceAll(part, `"`, `""`) + `"`)
	}
}

// Explain returns the SQL with arguments interpolated (for logging/debugging).
func (d *Dialector) Explain(sql string, vars ...interface{}) string {
	return logger.ExplainSQL(sql, nil, `'`, vars...)
}

// DataTypeOf maps a GORM schema field to a CUBRID SQL data type.
func (d *Dialector) DataTypeOf(field *schema.Field) string {
	return d.dataTypeOf(field, nil)
}

func (d *Dialector) dataTypeOf(field *schema.Field, db *gorm.DB) string {
	if tagged := taggedType(field, db); tagged != "" {
		return tagged
	}

	// AUTO_INCREMENT fields must use INTEGER or BIGINT.
	// We append AUTO_INCREMENT directly so FullDataTypeOf includes it in the DDL.
	if field.AutoIncrement {
		return autoIncrementType(field) + " AUTO_INCREMENT"
	}

	switch field.DataType {
	case schema.Bool:
		return "SMALLINT" // CUBRID has no native BOOLEAN in older versions
	case schema.Int:
		switch {
		case field.Size <= 16:
			return "SMALLINT"
		case field.Size <= 32:
			return "INTEGER"
		default:
			return "BIGINT"
		}
	case schema.Uint:
		switch {
		case field.Size <= 8:
			return "SMALLINT"
		case field.Size <= 16:
			return "INTEGER"
		case field.Size <= 32:
			return "BIGINT"
		default:
			return "BIGINT"
		}
	case schema.Float:
		if field.Size <= 32 {
			return "FLOAT"
		}
		return "DOUBLE"
	case schema.String:
		size := field.Size
		if size == 0 {
			size = 256
		}
		if size >= 1073741823 {
			return "STRING"
		}
		return fmt.Sprintf("VARCHAR(%d)", size)
	case schema.Time:
		if field.Precision > 0 {
			return fmt.Sprintf("DATETIME(%d)", field.Precision)
		}
		return "DATETIME"
	case schema.Bytes:
		return "BLOB"
	default:
		// A Go type that names its own type in GormDataType. It becomes text,
		// as in earlier releases, because the name need not be a CUBRID type,
		// such as uuid.
		return "VARCHAR(256)"
	}
}

// autoIncrementType is the base type of an untagged generated column.
func autoIncrementType(field *schema.Field) string {
	if field.Size > 32 {
		return "BIGINT"
	}
	return "INTEGER"
}

// Migrator returns a CUBRID-specific migrator.
func (d *Dialector) Migrator(db *gorm.DB) gorm.Migrator {
	return &Migrator{
		Migrator: migrator.Migrator{Config: migrator.Config{
			DB:                          db,
			Dialector:                   &migrationDialector{Dialector: d, db: db},
			CreateIndexAfterCreateTable: true,
		}},
	}
}

// migrationDialector carries the current GORM migration context to type mapping.
// The shared Dialector itself must not store a session or transaction.
type migrationDialector struct {
	*Dialector
	db *gorm.DB
}

func (d *migrationDialector) DataTypeOf(field *schema.Field) string {
	return d.Dialector.dataTypeOf(field, d.db)
}

// Migrator wraps the generic GORM migrator with CUBRID-specific overrides.
type Migrator struct {
	migrator.Migrator
}

// AutoMigrate creates or alters tables to match the provided model schemas.
func (m *Migrator) AutoMigrate(dst ...interface{}) error {
	return m.Migrator.AutoMigrate(dst...)
}

// CreateTable creates a table for each provided model.
func (m *Migrator) CreateTable(dst ...interface{}) error {
	for _, d := range dst {
		if err := m.Migrator.CreateTable(d); err != nil {
			return err
		}
	}
	return nil
}

// FullDataTypeOf returns the full column definition including constraints.
func (m *Migrator) FullDataTypeOf(field *schema.Field) clause.Expr {
	expr := m.Migrator.FullDataTypeOf(field)

	// CUBRID: replace AUTOINCREMENT keyword with AUTO_INCREMENT.
	sql := strings.ReplaceAll(expr.SQL, "AUTOINCREMENT", "AUTO_INCREMENT")
	// Remove empty DEFAULT clause that GORM base may add for auto-increment fields.
	sql = strings.TrimSuffix(sql, " DEFAULT ")
	expr.SQL = sql
	return expr
}
