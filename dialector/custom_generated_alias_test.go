package dialector

import (
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

type aliasGeneratedID uint32

func (*aliasGeneratedID) GormDBDataType(db *gorm.DB, field *schema.Field) string {
	if db.Name() != "cubrid" || !field.AutoIncrement {
		return ""
	}
	if v, ok := db.Get("custom_generated_alias_ddl"); ok {
		return v.(string)
	}
	return "BIGINT AUTOINCREMENT"
}

type aliasGeneratedParent struct {
	ID aliasGeneratedID `gorm:"primaryKey;autoIncrement"`
}

type aliasGeneratedChild struct {
	ID        int64
	ParentID  uint32
	Parent    aliasGeneratedParent
	Unrelated uint32
}

func TestForeignKeyCustomGeneratedAlias(t *testing.T) {
	for _, tc := range []struct {
		name, ddl, parentDDL string
	}{
		{"canonical", "BIGINT AUTO_INCREMENT", "BIGINT AUTO_INCREMENT"},
		{"alias", "BIGINT AUTOINCREMENT", "BIGINT AUTO_INCREMENT"},
		{"alias_with_sequence", "BIGINT AUTOINCREMENT(10, 5)", "BIGINT AUTO_INCREMENT(10, 5)"},
		{"alias_comment", "BIGINT /* AUTOINCREMENT */ AUTOINCREMENT", "BIGINT /* AUTO_INCREMENT */ AUTO_INCREMENT"},
		{"canonical_mixed_case", "BIGINT\tAuTo_InCrEmEnT(10, 5) NOT NULL", "BIGINT\tAuTo_InCrEmEnT(10, 5) NOT NULL"},
		{"alias_mixed_case", "BIGINT\tAuToInCrEmEnT(10, 5) NOT NULL", "BIGINT\tAuToInCrEmEnT(10, 5) NOT NULL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := &recordingPool{}
			db := openPool(t, pool, gorm.Config{}).Set("custom_generated_alias_ddl", tc.ddl)
			if err := db.Migrator().CreateTable(&aliasGeneratedParent{}, &aliasGeneratedChild{}); err != nil {
				t.Fatal(err)
			}
			ddl := strings.Join(pool.sent, "\n")
			t.Logf("actual GORM DDL:\n%s", ddl)
			if !strings.Contains(ddl, `"id" `+tc.parentDDL) {
				t.Errorf("parent should keep its generator: %s", tc.parentDDL)
			}
			if !strings.Contains(ddl, `"parent_id" BIGINT,`) {
				t.Errorf("DDL missing plain foreign key (parent_id BIGINT)")
			}
			if !strings.Contains(ddl, `"unrelated" BIGINT,`) || !strings.Contains(ddl, `FOREIGN KEY ("parent_id") REFERENCES`) {
				t.Error("unrelated uint32 or FK constraint changed")
			}
		})
	}
}

func TestTypeOnlyGeneratedAlias(t *testing.T) {
	for _, tc := range []struct{ tag, want string }{
		{"BIGINT AUTOINCREMENT", "BIGINT"},
		{"BIGINT autoIncrement", "BIGINT"},
		{"BIGINT\n AUTOINCREMENT(10, 5) UNIQUE", "BIGINT"},
		{"BIGINT AUTO_INCREMENT(10, 5) NOT NULL", "BIGINT"},
		{"BIGINT\t auto_increment", "BIGINT"},
		{"ENUM('AUTOINCREMENT', 'AUTO_INCREMENT', 'it''s AUTOINCREMENT') NOT NULL", "ENUM('AUTOINCREMENT', 'AUTO_INCREMENT', 'it''s AUTOINCREMENT')"},
		{"MY_AUTOINCREMENT_TYPE", "MY_AUTOINCREMENT_TYPE"},
		{`"AUTOINCREMENT" NOT NULL`, `"AUTOINCREMENT"`},
	} {
		if got := typeOnly(tc.tag); got != tc.want {
			t.Errorf("typeOnly(%q) = %q; want %q", tc.tag, got, tc.want)
		}
	}
}

func TestForeignKeyCustomGeneratedExplicitTagAlias(t *testing.T) {
	type explicitAliasParent struct {
		ID uint32 `gorm:"type:BIGINT AUTOINCREMENT;primaryKey;autoIncrement:false"`
	}
	type child struct {
		ID       int64
		ParentID uint32
		Parent   explicitAliasParent
	}
	pool := &recordingPool{}
	db := openPool(t, pool, gorm.Config{})
	if err := db.Migrator().CreateTable(&explicitAliasParent{}, &child{}); err != nil {
		t.Fatal(err)
	}
	ddl := strings.Join(pool.sent, "\n")
	if !strings.Contains(ddl, `"id" BIGINT AUTO_INCREMENT`) || !strings.Contains(ddl, `"parent_id" BIGINT,`) {
		t.Errorf("explicit type tag should retain its generated parent but not inherit generator to child:\n%s", ddl)
	}
}

func TestGeneratedAliasLexicalBaseType(t *testing.T) {
	for _, tc := range []struct{ tag, want string }{
		{"BIGINT /* AUTOINCREMENT */ AUTO_INCREMENT(10, 5)", "BIGINT"},
		{"[AUTOINCREMENT] NOT NULL", "[AUTOINCREMENT]"},
		{"`AUTOINCREMENT` NOT NULL", "`AUTOINCREMENT`"},
		{"BIGINT -- AUTOINCREMENT\n AUTO_INCREMENT", "BIGINT"},
		{"BIGINT // AUTOINCREMENT\n AUTOINCREMENT", "BIGINT"},
		{"MY#AUTOINCREMENT", "MY#AUTOINCREMENT"},
		{"VARCHAR(20) DEFAULT 'it''s AUTOINCREMENT'", "VARCHAR(20)"},
	} {
		if got := typeOnly(tc.tag); got != tc.want {
			t.Errorf("typeOnly(%q) = %q, want %q", tc.tag, got, tc.want)
		}
	}
}

// Direct column definitions must not be changed by the inherited-type fix.
// In particular a lower-case identifier named autoincrement is not the
// driver's canonical AUTO_INCREMENT keyword.
func TestGeneratedAliasPreservesDirectIdentifierContext(t *testing.T) {
	type model struct {
		Reference  int64 `gorm:"type:BIGINT REFERENCES autoincrement(id);autoIncrement"`
		Qualified  int64 `gorm:"type:BIGINT REFERENCES owner.autoincrement(id);autoIncrement"`
		SchemaName int64 `gorm:"type:BIGINT REFERENCES autoincrement.parent(id);autoIncrement"`
		Constraint int64 `gorm:"type:BIGINT CONSTRAINT autoincrement UNIQUE;autoIncrement"`
		Canonical  int64 `gorm:"type:BIGINT auto_increment;autoIncrement"`
	}
	db := openPool(t, &recordingPool{}, gorm.Config{})
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(&model{}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"Reference":  "BIGINT REFERENCES autoincrement(id) AUTO_INCREMENT",
		"Qualified":  "BIGINT REFERENCES owner.autoincrement(id) AUTO_INCREMENT",
		"SchemaName": "BIGINT REFERENCES autoincrement.parent(id) AUTO_INCREMENT",
		"Constraint": "BIGINT CONSTRAINT autoincrement UNIQUE AUTO_INCREMENT",
		"Canonical":  "BIGINT auto_increment",
	} {
		if got := db.Migrator().FullDataTypeOf(stmt.Schema.FieldsByName[name]).SQL; got != want {
			t.Errorf("direct field %s: got %q; want %q", name, got, want)
		}
	}
}
