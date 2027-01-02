package dialector

import (
	"database/sql"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"

	"gorm.io/gorm"
	"gorm.io/gorm/migrator"
)

// This file answers GORM's questions about the schema. CUBRID has no
// information_schema, so they go to its catalog views db_class, db_attribute
// and db_index, which hold every name in lower case.

// CurrentDatabase returns the name of the current database.
func (m *Migrator) CurrentDatabase() (name string) {
	m.report("CurrentDatabase", m.lookup(&name, "SELECT DATABASE()"))
	return name
}

// GetTables returns the names of the tables of the current user, in lower case as
// CUBRID keeps them. Views and system tables are left out. db_class has the
// owner on every version, unlike the views that namesArePerOwner is about.
func (m *Migrator) GetTables() (tables []string, err error) {
	err = m.lookup(&tables, "SELECT class_name FROM db_class "+
		"WHERE class_type = 'CLASS' AND is_system_class = 'NO' AND owner_name = CURRENT_USER ORDER BY class_name")
	return tables, err
}

// HasTable reports whether the table or view exists.
func (m *Migrator) HasTable(dst interface{}) bool {
	return m.has("HasTable", dst, func(stmt *gorm.Statement) (tableName, string, []interface{}) {
		return tableOf(stmt), "SELECT COUNT(*) FROM db_class WHERE class_name = ? AND is_system_class = 'NO'", nil
	})
}

// HasColumn reports whether the table has the column. columnName can also be the
// name of the field in the model.
func (m *Migrator) HasColumn(dst interface{}, columnName string) bool {
	return m.has("HasColumn", dst, func(stmt *gorm.Statement) (tableName, string, []interface{}) {
		if stmt.Schema != nil {
			if field := stmt.Schema.LookUpField(columnName); field != nil {
				columnName = field.DBName
			}
		}
		return tableOf(stmt), "SELECT COUNT(*) FROM db_attribute WHERE class_name = ? AND attr_name = ?",
			[]interface{}{strings.ToLower(columnName)}
	})
}

// HasIndex reports whether the table has the index. indexName can also be the
// name of a field with an index.
func (m *Migrator) HasIndex(dst interface{}, indexName string) bool {
	return m.has("HasIndex", dst, func(stmt *gorm.Statement) (tableName, string, []interface{}) {
		if stmt.Schema != nil {
			if index := stmt.Schema.LookIndex(indexName); index != nil {
				indexName = index.Name
			}
		}
		return tableOf(stmt), "SELECT COUNT(*) FROM db_index WHERE class_name = ? AND index_name = ?",
			[]interface{}{strings.ToLower(indexName)}
	})
}

// HasConstraint reports whether the table has the foreign key or the unique
// constraint. CUBRID keeps an index with the name of the constraint for both. It
// does not store CHECK constraints, so they are never found.
func (m *Migrator) HasConstraint(dst interface{}, name string) bool {
	return m.has("HasConstraint", dst, func(stmt *gorm.Statement) (tableName, string, []interface{}) {
		constraint, on := m.GuessConstraintInterfaceAndTable(stmt, name)
		if constraint != nil {
			name = constraint.GetName()
		}
		table := tableOf(stmt)
		if on != "" && on != stmt.Table {
			table = parseTableName(on) // the foreign key of a has-one or has-many relation
		}
		return table, "SELECT COUNT(*) FROM db_index WHERE class_name = ? AND index_name = ?",
			[]interface{}{strings.ToLower(name)}
	})
}

// ColumnTypes returns the columns of the table. GORM's own version leaves out
// the owner of the table. It also compares the names with those in the model
// exactly, while CUBRID returns them in lower case, so they get the spelling of
// the model here.
func (m *Migrator) ColumnTypes(dst interface{}) (columns []gorm.ColumnType, err error) {
	err = m.RunWithValue(dst, func(stmt *gorm.Statement) error {
		table := tableOf(stmt)
		if columns, err = m.Migrator.ColumnTypes(table.String()); err != nil || stmt.Schema == nil {
			return err
		}
		for i := range columns {
			column, ok := columns[i].(migrator.ColumnType)
			if !ok {
				continue
			}
			for _, name := range stmt.Schema.DBNames {
				if strings.EqualFold(name, column.Name()) {
					column.NameValue = sql.NullString{String: name, Valid: true}
					columns[i] = column
				}
			}
		}
		return nil
	})
	return columns, err
}

// has runs a count for the table of dst that query names. The name of the table
// is the first parameter. The method can only return a bool, so a failed lookup
// is logged. It would else look like a missing object.
func (m *Migrator) has(method string, dst interface{},
	query func(*gorm.Statement) (table tableName, sql string, args []interface{})) bool {
	var count int64
	m.report(method, m.RunWithValue(dst, func(stmt *gorm.Statement) error {
		table, sql, args := query(stmt)
		args = append([]interface{}{strings.ToLower(table.name)}, args...)
		perOwner, err := m.namesArePerOwner()
		if err != nil {
			return err
		}
		switch {
		case !perOwner:
		case table.owner == "":
			sql += " AND owner_name = CURRENT_USER"
		default:
			sql += " AND owner_name = UPPER(?)"
			args = append(args, table.owner)
		}
		return m.lookup(&count, sql, args...)
	}))
	return count > 0
}

// lookup reads one value, or a list of names, into dest. It only reads, so it also runs on a handle
// that prints its changes (DryRun) or keeps the error of an earlier statement.
func (m *Migrator) lookup(dest interface{}, sql string, args ...interface{}) error {
	tx := m.DB.Session(&gorm.Session{})
	tx.Error, tx.DryRun = nil, false
	return tx.Raw(sql, args...).Scan(dest).Error
}

func (m *Migrator) report(method string, err error) {
	if err != nil {
		m.DB.Logger.Error(m.DB.Statement.Context, "cubrid: %s failed, its answer is not known: %v", method, err)
	}
}

// What Dialector.owners says about the server.
const (
	ownersUnknown   int32 = iota
	ownersPerTable        // before 11.2: a name belongs to one table, whoever owns it
	ownersPerSchema       // since 11.2: each user can have a table of the same name
)

// namesArePerOwner reports whether two users can have tables of the same name.
// Only then do all catalog views have the column owner_name, and a name without
// an owner means a table of the current user. The answer is kept, because the
// version of the server does not change.
func (m *Migrator) namesArePerOwner() (bool, error) {
	d, ok := m.Dialector.(*Dialector)
	if md, migrating := m.Dialector.(*migrationDialector); migrating {
		d, ok = md.Dialector, true
	}
	if ok {
		if owners := atomic.LoadInt32(&d.owners); owners != ownersUnknown {
			return owners == ownersPerSchema, nil
		}
	}
	var version string
	if err := m.lookup(&version, "SELECT VERSION()"); err != nil {
		return false, err
	}
	var major, minor int
	owners := ownersPerSchema
	if n, _ := fmt.Sscanf(version, "%d.%d", &major, &minor); n == 2 && (major < 11 || major == 11 && minor < 2) {
		owners = ownersPerTable
	}
	if ok {
		atomic.StoreInt32(&d.owners, owners)
	}
	return owners == ownersPerSchema, nil
}

// tableName is the name of a table and its owner, or "" if none is given.
type tableName struct{ owner, name string }

func (t tableName) String() string {
	if t.owner == "" {
		return t.name
	}
	return t.owner + "." + t.name
}

func parseTableName(name string) tableName {
	if dot := strings.LastIndexByte(name, '.'); dot >= 0 {
		return tableName{name[:dot], name[dot+1:]}
	}
	return tableName{"", name}
}

// quotedOwner matches the SQL that GORM keeps for a table with an owner.
var quotedOwner = regexp.MustCompile(`^"([^"]+)"\."([^"]+)"$`)

// tableOf returns the table of a statement. For a model or a db.Table call that
// names an owner, GORM keeps only the table in stmt.Table, and both in
// stmt.TableExpr.
func tableOf(stmt *gorm.Statement) tableName {
	table := parseTableName(stmt.Table)
	if stmt.TableExpr != nil {
		if both := quotedOwner.FindStringSubmatch(stmt.TableExpr.SQL); both != nil && both[2] == table.name {
			table.owner = both[1]
		}
	}
	return table
}
