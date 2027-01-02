package dialector

import (
	"reflect"
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

type customGeneratedID uint32

func (*customGeneratedID) GormDBDataType(db *gorm.DB, field *schema.Field) string {
	// The hook can depend on the actual migration context and the referenced field.
	if db.Name() == "cubrid" && field.AutoIncrement {
		if value, ok := db.Get("custom_generated_type"); ok {
			return value.(string) + " AUTO_INCREMENT"
		}
		return "BIGINT AUTO_INCREMENT"
	}
	return ""
}

type customGeneratedParent struct {
	ID customGeneratedID `gorm:"primaryKey;autoIncrement"`
}

type customGeneratedChild struct {
	ID        int64
	ParentID  uint32
	Parent    customGeneratedParent
	Unrelated uint32
}

func TestForeignKeyMatchesCustomGeneratedKey(t *testing.T) {
	pool := &recordingPool{}
	db := openPool(t, pool, gorm.Config{})
	if err := db.Migrator().CreateTable(&customGeneratedParent{}, &customGeneratedChild{}); err != nil {
		t.Fatal(err)
	}
	ddl := strings.Join(pool.sent, "\n")
	t.Logf("actual GORM DDL:\n%s", ddl)
	for _, want := range []string{`"id" BIGINT AUTO_INCREMENT`, `"parent_id" BIGINT,`, `"unrelated" BIGINT`, `FOREIGN KEY ("parent_id") REFERENCES`} {
		if !strings.Contains(ddl, want) {
			t.Errorf("DDL missing %s", want)
		}
	}
}

// A custom hook takes precedence over even a type tag on its own generated
// key, just as it does when GORM creates that key.
func TestForeignKeyCustomHookOverridesKeyTag(t *testing.T) {
	type taggedCustomParent struct {
		ID customGeneratedID `gorm:"type:INTEGER;primaryKey;autoIncrement"`
	}
	type child struct {
		ID       int64
		ParentID uint32
		Parent   taggedCustomParent
	}
	pool := &recordingPool{}
	db := openPool(t, pool, gorm.Config{})
	if err := db.Migrator().CreateTable(&taggedCustomParent{}, &child{}); err != nil {
		t.Fatal(err)
	}
	ddl := strings.Join(pool.sent, "\n")
	if !strings.Contains(ddl, `"id" BIGINT AUTO_INCREMENT`) || !strings.Contains(ddl, `"parent_id" BIGINT,`) {
		t.Errorf("hook didn't take precedence in both tables:\n%s", ddl)
	}
}

// The untagged generated fallback remains lower priority than a tag on
// another referenced key, e.g. when the earlier relation is migration-only ignored.
func TestForeignKeyCustomGeneratedFallbackKeepsTaggedKeyPrecedence(t *testing.T) {
	type taggedParent struct {
		ID uint32 `gorm:"type:INTEGER;primaryKey;autoIncrement"`
	}
	type sharedChild struct {
		ID      int64
		KeyID   uint32
		ACustom customGeneratedParent `gorm:"foreignKey:KeyID;references:ID;-:migration"`
		ZTagged taggedParent          `gorm:"foreignKey:KeyID;references:ID"`
	}
	pool := &recordingPool{}
	db := openPool(t, pool, gorm.Config{})
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(&sharedChild{}); err != nil {
		t.Fatal(err)
	}
	keys := referredKeys(stmt.Schema.FieldsByName["KeyID"])
	if len(keys) != 2 || ownTagType(keys[0]) != "" || ownTagType(keys[1]) != "INTEGER" {
		t.Fatalf("unexpected references %+v", keys)
	}
	if got := db.Migrator().FullDataTypeOf(stmt.Schema.FieldsByName["KeyID"]).SQL; got != "INTEGER" {
		t.Errorf("tag should still win over untagged generated fallback, got %s", got)
	}
}

type emptyGeneratedID uint32

func (*emptyGeneratedID) GormDBDataType(*gorm.DB, *schema.Field) string { return "" }

// An empty hook means fall back to ordinary mapping (as GORM does). A
// generated component of a composite key inherits its type independently.
func TestForeignKeyCustomGeneratedCompositeAndEmptyHook(t *testing.T) {
	type compositeParent struct {
		ID   customGeneratedID `gorm:"primaryKey;autoIncrement"`
		Code string            `gorm:"type:char(4);primaryKey"`
	}
	type emptyParent struct {
		ID emptyGeneratedID `gorm:"primaryKey;autoIncrement"`
	}
	type compositeChild struct {
		ID         int64
		ParentID   uint32
		ParentCode string
		Parent     compositeParent `gorm:"foreignKey:ParentID,ParentCode;references:ID,Code"`
		EmptyID    uint32
		Empty      emptyParent `gorm:"foreignKey:EmptyID;references:ID"`
		Unrelated  uint32
	}
	pool := &recordingPool{}
	db := openPool(t, pool, gorm.Config{})
	if err := db.Migrator().CreateTable(&compositeParent{}, &emptyParent{}, &compositeChild{}); err != nil {
		t.Fatal(err)
	}
	ddl := strings.Join(pool.sent, "\n")
	for _, want := range []string{`"parent_id" BIGINT,`, `"parent_code" char(4),`, `"empty_id" INTEGER,`, `"unrelated" BIGINT,`, `FOREIGN KEY ("parent_id","parent_code") REFERENCES`} {
		if !strings.Contains(ddl, want) {
			t.Errorf("DDL missing %s:\n%s", want, ddl)
		}
	}
}

func TestMalformedGeneratedKeyMetadataDoesNotPanic(t *testing.T) {
	db := openPool(t, &recordingPool{}, gorm.Config{})
	// Partially populated schema fields may lack IndirectFieldType. The
	// optional hook cannot resolve it; the standard size fallback remains.
	key := &schema.Field{DataType: schema.Uint, Size: 32, AutoIncrement: true}
	child := &schema.Field{DataType: schema.Uint, Size: 32, DBName: "parent_id", Schema: &schema.Schema{}, IndirectFieldType: reflect.TypeOf(uint32(0))}
	child.Schema.Relationships.Relations = map[string]*schema.Relationship{"Parent": {References: []*schema.Reference{{PrimaryKey: key, ForeignKey: child}}}}
	if got := db.Migrator().FullDataTypeOf(child).SQL; got != "INTEGER" {
		t.Errorf("missing reflective type metadata: %s, want INTEGER", got)
	}
}

// GORM sessions can share one dialector but supply different hook settings.
func TestForeignKeyCustomGeneratedUsesMigrationSession(t *testing.T) {
	db := openPool(t, &recordingPool{}, gorm.Config{})
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(&customGeneratedChild{}); err != nil {
		t.Fatal(err)
	}
	field := stmt.Schema.FieldsByName["ParentID"]
	for _, want := range []string{"BIGINT", "INTEGER"} {
		want := want
		t.Run(want, func(t *testing.T) {
			t.Parallel()
			session := db.Set("custom_generated_type", want)
			if got := session.Migrator().FullDataTypeOf(field).SQL; got != want {
				t.Errorf("foreign key type = %q, want %q", got, want)
			}
		})
	}
}
