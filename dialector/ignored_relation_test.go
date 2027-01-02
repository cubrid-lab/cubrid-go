package dialector

import (
	"strings"
	"testing"
)

type ignoredGeneratedKeyParent struct {
	ID uint32 `gorm:"primaryKey;autoIncrement"`
}
type activeGeneratedKeyParent struct {
	ID uint64 `gorm:"primaryKey;autoIncrement"`
}
type ignoredAssociationChild struct {
	ID      int64
	KeyID   uint32
	AUnused ignoredGeneratedKeyParent `gorm:"foreignKey:KeyID;references:ID;-:migration"`
	ZActual activeGeneratedKeyParent  `gorm:"foreignKey:KeyID;references:ID"`
}
type activeAssociationControl struct {
	ID      int64
	KeyID   uint32
	ZActual activeGeneratedKeyParent `gorm:"foreignKey:KeyID;references:ID"`
}

func TestIgnoredRelationIndependent(t *testing.T) {
	for _, tc := range []struct {
		name  string
		model interface{}
	}{
		{"active_only", &activeAssociationControl{}}, {"ignored_and_active", &ignoredAssociationChild{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ddl := createTableSQL(t, tc.model)
			t.Logf("%s", ddl)
			if !strings.Contains(ddl, `"key_id" BIGINT,`) {
				t.Errorf("wanted active BIGINT key")
			}
			if !strings.Contains(ddl, `FOREIGN KEY ("key_id") REFERENCES "active_generated_key_parents"`) {
				t.Errorf("wanted active FK")
			}
			if strings.Contains(ddl, `REFERENCES "ignored_generated_key_parents"`) {
				t.Errorf("ignored association still creates constraint")
			}
		})
	}
}

type ignoredAssociationReversed struct {
	ID      int64
	KeyID   uint32
	AActual activeGeneratedKeyParent  `gorm:"foreignKey:KeyID;references:ID"`
	ZUnused ignoredGeneratedKeyParent `gorm:"foreignKey:KeyID;references:ID;-:migration"`
}
type ignoredOnlyChild struct {
	ID      int64
	KeyID   uint32
	AUnused ignoredGeneratedKeyParent `gorm:"foreignKey:KeyID;references:ID;-:migration"`
}
type noConstraintChild struct {
	ID      int64
	KeyID   uint32
	AUnused ignoredGeneratedKeyParent `gorm:"foreignKey:KeyID;references:ID;constraint:-"`
	ZActual activeGeneratedKeyParent  `gorm:"foreignKey:KeyID;references:ID"`
}
type activeManualKeyParent struct {
	ID uint32 `gorm:"primaryKey;autoIncrement:false"`
}
type manualActiveChild struct {
	ID      int64
	KeyID   uint32
	AUnused ignoredGeneratedKeyParent `gorm:"foreignKey:KeyID;references:ID;-:migration"`
	ZActual activeManualKeyParent     `gorm:"foreignKey:KeyID;references:ID"`
}
type conflictingActiveChild struct {
	ID      int64
	KeyID   uint32
	AFirst  ignoredGeneratedKeyParent `gorm:"foreignKey:KeyID;references:ID"`
	ZSecond activeGeneratedKeyParent  `gorm:"foreignKey:KeyID;references:ID"`
}

func TestGeneratedFallbackMigrationOrder(t *testing.T) {
	tests := []struct {
		name            string
		model           interface{}
		expect, missing string
	}{
		{"active_first", &ignoredAssociationReversed{}, `"key_id" BIGINT,`, `REFERENCES "ignored_generated_key_parents"`},
		{"ignored_only", &ignoredOnlyChild{}, `"key_id" INTEGER,`, "FOREIGN KEY"},
		{"explicit_constraint_off", &noConstraintChild{}, `"key_id" BIGINT,`, `REFERENCES "ignored_generated_key_parents"`},
		{"active_manual", &manualActiveChild{}, `"key_id" BIGINT,`, `REFERENCES "ignored_generated_key_parents"`},
		{"two_conflicting_active_refs_keep_lexical_fallback", &conflictingActiveChild{}, `"key_id" INTEGER,`, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ddl := createTableSQL(t, tt.model)
			t.Log(ddl)
			if !strings.Contains(ddl, tt.expect) || (tt.missing != "" && strings.Contains(ddl, tt.missing)) {
				t.Errorf("want %s, must not contain %s", tt.expect, tt.missing)
			}
		})
	}
}
