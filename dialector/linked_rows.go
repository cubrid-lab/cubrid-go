package dialector

import (
	"errors"
	"fmt"
	"reflect"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

// An upsert can meet an existing row through a unique key while the primary key
// of the struct is zero. The driver cannot tell the key of that row, so the
// struct keeps zero, and GORM would copy it into the foreign key of the rows
// that point to the struct. The callbacks here note, before anything is saved,
// which structs GORM will copy a generated key from; createRow returns an error
// for such a struct instead. Other duplicates are left alone.

// linkedRowsKey is where a statement keeps its linkedRows. GORM hands the
// settings of a statement on to the statements that save its associations.
const linkedRowsKey = "cubrid:linked_rows"

// linkedRows maps a pointer to a struct to the association that uses its key.
type linkedRows struct {
	owner *gorm.Statement
	links map[interface{}]string
}

func registerLinkedRows(db *gorm.DB) error {
	create, update := db.Callback().Create(), db.Callback().Update()
	return errors.Join(
		create.Before("gorm:save_before_associations").Register("cubrid:note_linked_rows", noteLinkedRows(true)),
		create.After("gorm:save_after_associations").Register("cubrid:forget_linked_rows", forgetLinkedRows),
		update.Before("gorm:save_before_associations").Register("cubrid:note_linked_rows", noteLinkedRows(false)),
		update.After("gorm:save_after_associations").Register("cubrid:forget_linked_rows", forgetLinkedRows),
	)
}

// noteLinkedRows selects the associations as GORM's own callbacks do.
func noteLinkedRows(create bool) func(*gorm.DB) {
	return func(db *gorm.DB) {
		stmt := db.Statement
		if db.Error != nil || stmt.Schema == nil || len(stmt.Schema.Relationships.Relations) == 0 {
			return
		}
		var rows []reflect.Value
		switch stmt.ReflectValue.Kind() {
		case reflect.Struct:
			rows = append(rows, stmt.ReflectValue)
		case reflect.Slice, reflect.Array:
			for i := 0; i < stmt.ReflectValue.Len(); i++ {
				if row := reflect.Indirect(stmt.ReflectValue.Index(i)); row.Kind() == reflect.Struct {
					rows = append(rows, row)
				}
			}
		}

		stored, _ := stmt.Settings.LoadOrStore(linkedRowsKey, &linkedRows{owner: stmt, links: map[interface{}]string{}})
		linked := stored.(*linkedRows)
		selected, restricted := stmt.SelectAndOmitColumns(create, !create)
		relationships := &stmt.Schema.Relationships
		for _, rels := range [][]*schema.Relationship{
			relationships.BelongsTo, relationships.HasOne, relationships.HasMany, relationships.Many2Many,
		} {
			for _, rel := range rels {
				if v, ok := selected[rel.Name]; (ok && !v) || (!ok && restricted) {
					continue
				}
				for _, row := range rows {
					related := relatedRows(stmt, rel, row)
					if len(related) == 0 {
						continue
					}
					name := stmt.Schema.Name + "." + rel.Name
					if copiesGeneratedKey(rel, true) {
						linked.add(row, name)
					}
					if copiesGeneratedKey(rel, false) {
						for _, other := range related {
							linked.add(other, name)
						}
					}
				}
			}
		}
	}
}

// forgetLinkedRows clears the note, because a chained statement can be reused.
func forgetLinkedRows(db *gorm.DB) {
	if linked, ok := loadLinkedRows(db.Statement); ok && linked.owner == db.Statement {
		db.Statement.Settings.Delete(linkedRowsKey)
	}
}

func loadLinkedRows(stmt *gorm.Statement) (*linkedRows, bool) {
	stored, _ := stmt.Settings.Load(linkedRowsKey)
	linked, ok := stored.(*linkedRows)
	return linked, ok
}

func (l *linkedRows) add(row reflect.Value, name string) {
	if row.CanAddr() {
		l.links[row.Addr().Interface()] = name
	}
}

// checkNotLinked returns an error if GORM would copy the key of row, which is a
// duplicate without a known key, into another row.
func checkNotLinked(stmt *gorm.Statement, row reflect.Value) error {
	linked, ok := loadLinkedRows(stmt)
	if !ok || !row.CanAddr() {
		return nil
	}
	name, ok := linked.links[row.Addr().Interface()]
	if !ok {
		return nil
	}
	return fmt.Errorf("cubrid: a new row for %s has the same unique key as an existing row, whose primary key is not known, "+
		"so %s cannot be linked; load the existing row and link that", stmt.Table, name)
}

// relatedRows returns the structs that the association rel of row holds.
func relatedRows(stmt *gorm.Statement, rel *schema.Relationship, row reflect.Value) []reflect.Value {
	if _, zero := rel.Field.ValueOf(stmt.Context, row); zero {
		return nil
	}
	value := reflect.Indirect(rel.Field.ReflectValueOf(stmt.Context, row))
	switch value.Kind() {
	case reflect.Struct:
		return []reflect.Value{value}
	case reflect.Slice, reflect.Array:
		related := make([]reflect.Value, 0, value.Len())
		for i := 0; i < value.Len(); i++ {
			if elem := reflect.Indirect(value.Index(i)); elem.Kind() == reflect.Struct {
				related = append(related, elem)
			}
		}
		return related
	}
	return nil
}

// copiesGeneratedKey reports whether rel fills a foreign key from the primary
// key that createRow can take back: of the struct that has the association
// (own), or of the related one.
func copiesGeneratedKey(rel *schema.Relationship, own bool) bool {
	for _, ref := range rel.References {
		if ref.OwnPrimaryKey == own && ref.PrimaryKey != nil && ref.PrimaryKey == ref.PrimaryKey.Schema.PrioritizedPrimaryField {
			return true
		}
	}
	return false
}
