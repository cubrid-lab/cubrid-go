//go:build integration

package dialector

import (
	"errors"
	"testing"

	cubrid "github.com/cubrid-lab/cubrid-go"
)

func TestForeignKeyToCustomGeneratedKeyIntegration(t *testing.T) {
	db := openLive(t)
	dropLiveTables(t, db, &customGeneratedChild{}, &customGeneratedParent{})
	if err := db.AutoMigrate(&customGeneratedParent{}, &customGeneratedChild{}); err != nil {
		t.Fatalf("AutoMigrate: %v", err)
	}
	if got, want := liveColumns(t, db, &customGeneratedParent{}), "id BIGINT"; got != want {
		t.Errorf("parent columns %s, want %s", got, want)
	}
	if got, want := liveColumns(t, db, &customGeneratedChild{}), "id BIGINT, parent_id BIGINT, unrelated BIGINT"; got != want {
		t.Errorf("child columns %s, want %s", got, want)
	}
	parent := &customGeneratedParent{}
	if err := db.Create(parent).Error; err != nil {
		t.Fatal(err)
	}
	if parent.ID == 0 {
		t.Fatal("parent ID was not generated")
	}
	child := &customGeneratedChild{ParentID: uint32(parent.ID), Unrelated: 1 << 31}
	if err := db.Create(child).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&customGeneratedParent{}, &customGeneratedChild{}); err != nil {
		t.Fatalf("repeat AutoMigrate: %v", err)
	}
	var read customGeneratedChild
	if err := db.First(&read, child.ID).Error; err != nil {
		t.Fatal(err)
	}
	if read.ParentID != child.ParentID || read.Unrelated != child.Unrelated {
		t.Errorf("read child %+v, want %+v", read, child)
	}
	var violation *cubrid.IntegrityError
	if err := db.Create(&customGeneratedChild{ParentID: uint32(parent.ID) + 1}).Error; !errors.As(err, &violation) {
		t.Errorf("child of missing parent: %v, want an IntegrityError", err)
	}
}
