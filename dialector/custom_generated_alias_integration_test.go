//go:build integration

package dialector

import (
	"errors"
	"testing"

	cubrid "github.com/cubrid-lab/cubrid-go"
	"gorm.io/gorm"
)

func TestForeignKeyCustomGeneratedAliasIntegration(t *testing.T) {
	for _, tc := range []struct{ name, ddl string }{
		{"canonical", "BIGINT AUTO_INCREMENT"},
		{"alias", "BIGINT AUTOINCREMENT"},
		{"alias_with_sequence", "BIGINT AUTOINCREMENT(10, 5)"},
		{"canonical_mixed_case", "BIGINT\tAuTo_InCrEmEnT(10, 5)"},
		{"alias_comment", "BIGINT /* AUTOINCREMENT */ AUTOINCREMENT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openLive(t)
			// The hook setting belongs to a fresh migration session. Keep the
			// original DB unchained for the parent and child DML operations.
			dropLiveTables(t, db, &aliasGeneratedChild{}, &aliasGeneratedParent{})
			if err := db.Set("custom_generated_alias_ddl", tc.ddl).AutoMigrate(&aliasGeneratedParent{}, &aliasGeneratedChild{}); err != nil {
				t.Fatalf("alias migration: %v", err)
			}
			if got, want := liveColumns(t, db, &aliasGeneratedParent{}), "id BIGINT"; got != want {
				t.Errorf("parent columns %s, want %s", got, want)
			}
			if got, want := liveColumns(t, db, &aliasGeneratedChild{}), "id BIGINT, parent_id BIGINT, unrelated BIGINT"; got != want {
				t.Errorf("child columns %s, want %s", got, want)
			}
			parent := &aliasGeneratedParent{}
			if err := db.Create(parent).Error; err != nil {
				t.Fatal(err)
			}
			if parent.ID == 0 {
				t.Fatal("parent ID was not generated")
			}
			// Omitting a nullable foreign key must leave NULL. An accidental
			// generator would manufacture a reference instead (or violate FK).
			stmt := &gorm.Statement{DB: db}
			if err := stmt.Parse(&aliasGeneratedChild{}); err != nil {
				t.Fatal(err)
			}
			if err := db.Exec("INSERT INTO "+stmt.Table+" (unrelated) VALUES (?)", 17).Error; err != nil {
				t.Fatalf("omitted parent_id insert failed: %v", err)
			}
			var omitted int64
			if err := db.Table(stmt.Table).Where("unrelated = ? AND parent_id IS NULL", 17).Count(&omitted).Error; err != nil {
				t.Fatal(err)
			}
			if omitted != 1 {
				t.Fatalf("omitted parent_id was generated, want NULL")
			}
			child := &aliasGeneratedChild{ParentID: uint32(parent.ID), Unrelated: 1 << 31}
			if err := db.Create(child).Error; err != nil {
				t.Fatal(err)
			}
			if err := db.Set("custom_generated_alias_ddl", tc.ddl).AutoMigrate(&aliasGeneratedParent{}, &aliasGeneratedChild{}); err != nil {
				t.Fatalf("repeat alias migration: %v", err)
			}
			var read aliasGeneratedChild
			if err := db.First(&read, child.ID).Error; err != nil {
				t.Fatal(err)
			}
			if read.ParentID != child.ParentID || read.Unrelated != child.Unrelated {
				t.Errorf("read child %+v, want %+v", read, child)
			}
			var violation *cubrid.IntegrityError
			if err := db.Create(&aliasGeneratedChild{ParentID: uint32(parent.ID) + 1}).Error; !errors.As(err, &violation) {
				t.Errorf("child of missing parent: %v, want an IntegrityError", err)
			}
		})
	}
}
