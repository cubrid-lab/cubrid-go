//go:build integration

package dialector

import (
	"errors"
	"testing"

	cubrid "github.com/cubrid-lab/cubrid-go"
	"gorm.io/gorm/clause"
)

func TestForeignKeyMigrationActiveIntegration(t *testing.T) {
	for _, tc := range []struct {
		name      string
		model     interface{}
		makeChild func(uint32) interface{}
	}{
		{"active_only", &activeAssociationControl{}, func(id uint32) interface{} { return &activeAssociationControl{KeyID: id} }},
		{"ignored_first", &ignoredAssociationChild{}, func(id uint32) interface{} { return &ignoredAssociationChild{KeyID: id} }},
		{"ignored_last", &ignoredAssociationReversed{}, func(id uint32) interface{} { return &ignoredAssociationReversed{KeyID: id} }},
		{"constraint_disabled_first", &noConstraintChild{}, func(id uint32) interface{} { return &noConstraintChild{KeyID: id} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := openLive(t)
			dropLiveTables(t, db, tc.model, &activeGeneratedKeyParent{}, &ignoredGeneratedKeyParent{})
			if err := db.AutoMigrate(&ignoredGeneratedKeyParent{}, &activeGeneratedKeyParent{}, tc.model); err != nil {
				t.Fatalf("AutoMigrate: %v", err)
			}
			if got, want := liveColumns(t, db, &activeGeneratedKeyParent{}), "id BIGINT"; got != want {
				t.Errorf("active parent columns = %s, want %s", got, want)
			}
			if got, want := liveColumns(t, db, tc.model), "id BIGINT, key_id BIGINT"; got != want {
				t.Errorf("child columns = %s, want %s", got, want)
			}
			parent := &activeGeneratedKeyParent{}
			if err := db.Create(parent).Error; err != nil {
				t.Fatal(err)
			}
			if parent.ID == 0 {
				t.Fatal("active ID was not generated")
			}
			if err := db.Omit(clause.Associations).Create(tc.makeChild(uint32(parent.ID))).Error; err != nil {
				t.Fatalf("active parent link rejected: %v", err)
			}
			if err := db.AutoMigrate(&ignoredGeneratedKeyParent{}, &activeGeneratedKeyParent{}, tc.model); err != nil {
				t.Fatalf("repeat AutoMigrate: %v", err)
			}
			var violation *cubrid.IntegrityError
			if err := db.Omit(clause.Associations).Create(tc.makeChild(uint32(parent.ID) + 1)).Error; !errors.As(err, &violation) {
				t.Errorf("missing active parent error = %v, want IntegrityError", err)
			}
		})
	}
}
