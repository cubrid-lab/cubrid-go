package dialector

import (
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/schema"
)

type keyUser struct {
	ID        string `gorm:"type:char(36);primaryKey"`
	Code      string `gorm:"type:varchar(20);unique"`
	ManagerID *string
	Manager   *keyUser
	Orders    []keyOrder
	Profile   keyProfile
	Notes     []keyNote `gorm:"polymorphic:Owner"`
	Groups    []keyGroup
	Teams     []keyTeam  `gorm:"many2many:key_user_teams"`
	Friends   []*keyUser `gorm:"many2many:key_user_friends"`
}

type keyOrder struct {
	ID        int
	KeyUserID string // has many: only the user knows the relation
	BuyerCode string
	Buyer     keyUser `gorm:"foreignKey:BuyerCode;references:Code"`
	TeamID    int64
	Team      keyTeam
	DeptID    int64
	Dept      keyDept
	OtherID   string `gorm:"type:varchar(99)"` // the key wins over the field's own tag
	Other     keyUser
	PlainID   string
	Plain     keyPlain
	NamedID   jsonText
	Named     keyNamed
	RegionNo  string
	RegionOf  string
	Region    keyRegion `gorm:"foreignKey:RegionNo,RegionOf;references:No,Country"`
}

type keyProfile struct {
	KeyUserID string `gorm:"primaryKey"`
	Pictures  []keyPicture
}

// keyPicture refers to a key that is itself a foreign key.
type keyPicture struct {
	ID                  int
	KeyProfileKeyUserID string
}

type keyNote struct {
	ID        int
	OwnerID   string
	OwnerType string
}

type keyGroup struct {
	ID        int
	KeyUserID string `gorm:"index"`
}

type keyTeam struct {
	ID int64 `gorm:"type:INTEGER;primaryKey;autoIncrement"`
}

type keyDept struct {
	ID      int64     `gorm:"type:integer auto_increment;primaryKey"`
	Offices []keyTeam `gorm:"many2many:key_dept_offices"`
}

type keyPlain struct {
	ID string `gorm:"size:36;primaryKey"`
}

// keyNamed has a tag that says the same as GormDataType.
type keyNamed struct {
	ID jsonText `gorm:"type:json;primaryKey"`
}

type keyRegion struct {
	No      string `gorm:"type:numeric(10,0);primaryKey"`
	Country string `gorm:"type:char(2);primaryKey"`
}

// CUBRID refuses a foreign key whose type is not the type of the key that it
// refers to. GORM copies the type to the field of the foreign key, but no tag.
func TestForeignKeyHasTheTypeOfItsKey(t *testing.T) {
	db := openPool(t, &recordingPool{}, gorm.Config{})
	parse := func(model interface{}) *schema.Schema {
		stmt := &gorm.Statement{DB: db}
		if err := stmt.Parse(model); err != nil {
			t.Fatal(err)
		}
		return stmt.Schema
	}
	user, dept := parse(&keyUser{}), parse(&keyDept{})
	for _, tc := range []struct {
		schema *schema.Schema
		column string
		want   string
	}{
		{user, "manager_id", "char(36)"},
		{parse(&keyOrder{}), "key_user_id", "char(36)"},
		{parse(&keyOrder{}), "buyer_code", "varchar(20)"},
		{parse(&keyOrder{}), "team_id", "INTEGER"},
		{parse(&keyOrder{}), "dept_id", "integer"},
		{parse(&keyOrder{}), "other_id", "char(36)"},
		{parse(&keyOrder{}), "plain_id", "VARCHAR(36)"},
		{parse(&keyOrder{}), "named_id", "json"},
		{parse(&keyOrder{}), "region_no", "numeric(10,0)"},
		{parse(&keyOrder{}), "region_of", "char(2)"},
		{parse(&keyProfile{}), "key_user_id", "char(36)"},
		{parse(&keyPicture{}), "key_profile_key_user_id", "char(36)"},
		{parse(&keyNote{}), "owner_id", "char(36)"},
		{parse(&keyNote{}), "owner_type", "VARCHAR(256)"},
		{parse(&keyGroup{}), "key_user_id", "char(36)"},
		{user.Relationships.Relations["Teams"].JoinTable, "key_user_id", "char(36)"},
		{user.Relationships.Relations["Teams"].JoinTable, "key_team_id", "INTEGER"},
		{user.Relationships.Relations["Friends"].JoinTable, "key_user_id", "char(36)"},
		{user.Relationships.Relations["Friends"].JoinTable, "friend_id", "char(36)"},
		{dept.Relationships.Relations["Offices"].JoinTable, "key_dept_id", "integer"},
		{dept.Relationships.Relations["Offices"].JoinTable, "key_team_id", "INTEGER"},
	} {
		field := tc.schema.LookUpField(tc.column)
		if field == nil {
			t.Fatalf("%s has no column %s", tc.schema.Table, tc.column)
		}
		if got := db.Dialector.DataTypeOf(field); got != tc.want {
			t.Errorf("%s.%s: %s, want %s", tc.schema.Table, tc.column, got, tc.want)
		}
	}
}

type keyOffice struct {
	KeyUserID string `gorm:"primaryKey"`
	KeyDeptID int64  `gorm:"primaryKey"`
	Since     int
}

type keyMember struct {
	ID    string    `gorm:"type:char(36);primaryKey"`
	Depts []keyDept `gorm:"many2many:key_offices;joinForeignKey:KeyUserID"`
}

// An application can bring its own model for a join table.
func TestOwnJoinTableHasTheTypesOfItsKeys(t *testing.T) {
	pool := &recordingPool{}
	db := openPool(t, pool, gorm.Config{})
	if err := db.SetupJoinTable(&keyMember{}, "Depts", &keyOffice{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Migrator().CreateTable(&keyOffice{}); err != nil {
		t.Fatal(err)
	}
	want := `CREATE TABLE "key_offices" ("key_user_id" char(36),"key_dept_id" integer,"since" BIGINT,`
	if got := strings.Join(pool.sent, "\n"); !strings.HasPrefix(got, want) {
		t.Errorf("\n got %s\nwant %s...", got, want)
	}
}

// Two keys can refer to each other. The lookup must still end.
func TestKeysThatReferToEachOther(t *testing.T) {
	type loopB struct {
		ID int64 `gorm:"type:INTEGER;primaryKey;autoIncrement:false"`
	}
	type loopA struct {
		ID int64 `gorm:"type:INTEGER;primaryKey;autoIncrement:false"`
		B  loopB `gorm:"foreignKey:ID;references:ID"`
	}
	a := parseModel(t, &loopA{})
	b := a.Relationships.Relations["B"].FieldSchema
	b.Relationships.Relations["A"] = &schema.Relationship{Name: "A", Type: schema.BelongsTo, Schema: b, FieldSchema: a,
		References: []*schema.Reference{{PrimaryKey: a.LookUpField("ID"), ForeignKey: b.LookUpField("ID")}}}
	a.Relationships.Relations["_loop"] = &schema.Relationship{Name: "_loop", Type: schema.BelongsTo, Schema: a, FieldSchema: b,
		References: []*schema.Reference{{PrimaryKey: b.LookUpField("ID"), ForeignKey: a.LookUpField("ID")}}}
	for _, s := range []*schema.Schema{a, b} {
		if got := (&Dialector{}).DataTypeOf(s.LookUpField("ID")); got != "INTEGER" {
			t.Errorf("%s: %s, want INTEGER", s.Name, got)
		}
	}
}

type wordyUser struct {
	ID    string      `gorm:"type:varchar(20) NOT NULL DEFAULT 'none' COMMENT 'it''s UNIQUE';primaryKey"`
	Code  string      `gorm:"type:varchar(30) not null\tunique"`
	Kind  string      `gorm:"type:ENUM('NOT NULL', 'DEFAULT', 'it''s') NULL"`
	Serie int64       `gorm:"type:numeric(9,0) Primary Key"`
	Name  string      `gorm:"type:varchar(40) COLLATE utf8_en_ci CONSTRAINT u UNIQUE"`
	Stamp string      `gorm:"type:timestamp with time zone DEFAULT CURRENT_TIMESTAMP ON UPDATE CURRENT_TIMESTAMP"`
	Notes []wordyNote `gorm:"polymorphic:Owner"`
	Teams []wordyTeam `gorm:"many2many:wordy_user_teams"`
}

type wordyTeam struct {
	ID int64 `gorm:"type:INTEGER AUTO_INCREMENT(10, 5) UNIQUE;primaryKey"`
}

type wordyNote struct {
	ID        int
	OwnerID   string
	OwnerType string
}

type wordyPet struct {
	ID         int
	OwnerID    string
	Owner      *wordyUser
	BuyerCode  *string
	Buyer      *wordyUser `gorm:"foreignKey:BuyerCode;references:Code"`
	OwnerKind  string
	KindOf     *wordyUser `gorm:"foreignKey:OwnerKind;references:Kind"`
	OwnerSerie int64
	SerieOf    *wordyUser `gorm:"foreignKey:OwnerSerie;references:Serie"`
	OwnerName  string
	NameOf     *wordyUser `gorm:"foreignKey:OwnerName;references:Name"`
	OwnerStamp string
	StampOf    *wordyUser `gorm:"foreignKey:OwnerStamp;references:Stamp"`
}

// A type tag can hold more than the type. NOT NULL, UNIQUE and the like are
// rules for the key. In the foreign key, they would refuse a second pet of the
// same user, or a pet without one.
func TestForeignKeyGetsOnlyTheTypeFromTheTag(t *testing.T) {
	db := openPool(t, &recordingPool{}, gorm.Config{})
	parse := func(model interface{}) *schema.Schema {
		stmt := &gorm.Statement{DB: db}
		if err := stmt.Parse(model); err != nil {
			t.Fatal(err)
		}
		return stmt.Schema
	}
	user, pet, note := parse(&wordyUser{}), parse(&wordyPet{}), parse(&wordyNote{})
	teams := user.Relationships.Relations["Teams"].JoinTable
	for _, tc := range []struct {
		schema *schema.Schema
		column string
		want   string
	}{
		{pet, "owner_id", "varchar(20)"},
		{pet, "buyer_code", "varchar(30)"},
		{pet, "owner_kind", "ENUM('NOT NULL', 'DEFAULT', 'it''s')"},
		{pet, "owner_serie", "numeric(9,0)"},
		{pet, "owner_name", "varchar(40) COLLATE utf8_en_ci"},
		{pet, "owner_stamp", "timestamp with time zone"},
		{note, "owner_id", "varchar(20)"},
		{teams, "wordy_user_id", "varchar(20)"},
		{teams, "wordy_team_id", "INTEGER"},
		// The key keeps what its tag says.
		{user, "id", "varchar(20) NOT NULL DEFAULT 'none' COMMENT 'it''s UNIQUE'"},
		{user, "code", "varchar(30) not null\tunique"},
	} {
		if got := (&Dialector{}).DataTypeOf(tc.schema.LookUpField(tc.column)); got != tc.want {
			t.Errorf("%s.%s: %s, want %s", tc.schema.Table, tc.column, got, tc.want)
		}
	}
}

type uint32GeneratedParent struct {
	ID uint32 `gorm:"primaryKey;autoIncrement"`
}

type uint32GeneratedChild struct {
	ID        int64
	ParentID  uint32
	Parent    uint32GeneratedParent
	Unrelated uint32
}

func TestForeignKeyMatchesUntaggedUint32GeneratedKey(t *testing.T) {
	pool := &recordingPool{}
	db := openPool(t, pool, gorm.Config{})
	parse := func(model interface{}) *schema.Schema {
		t.Helper()
		stmt := &gorm.Statement{DB: db}
		if err := stmt.Parse(model); err != nil {
			t.Fatal(err)
		}
		return stmt.Schema
	}
	parent, child := parse(&uint32GeneratedParent{}), parse(&uint32GeneratedChild{})
	d := &Dialector{}
	parentType, childType := d.DataTypeOf(parent.FieldsByName["ID"]), d.DataTypeOf(child.FieldsByName["ParentID"])
	t.Logf("parent key = %s; child foreign key = %s", parentType, childType)
	if parentType != "INTEGER AUTO_INCREMENT" {
		t.Errorf("parent key = %q, want INTEGER AUTO_INCREMENT", parentType)
	}
	if childType != "INTEGER" {
		t.Errorf("child foreign key = %q, want INTEGER", childType)
	}
	if got := d.DataTypeOf(child.FieldsByName["Unrelated"]); got != "BIGINT" {
		t.Errorf("unrelated uint32 = %q, want BIGINT", got)
	}
	if err := db.Migrator().CreateTable(&uint32GeneratedParent{}, &uint32GeneratedChild{}); err != nil {
		t.Fatal(err)
	}
	sql := strings.Join(pool.sent, "\n")
	for _, want := range []string{`"id" INTEGER AUTO_INCREMENT`, `"parent_id" INTEGER,`, `"unrelated" BIGINT`, `FOREIGN KEY ("parent_id") REFERENCES`} {
		if !strings.Contains(sql, want) {
			t.Errorf("DDL missing %s:\n%s", want, sql)
		}
	}
}

func TestForeignKeyGeneratedFallbackKeepsTaggedKeyPrecedence(t *testing.T) {
	type taggedParent struct {
		ID uint32 `gorm:"type:BIGINT;primaryKey;autoIncrement"`
	}
	type sharedChild struct {
		ID         int64
		KeyID      uint32
		AGenerated uint32GeneratedParent `gorm:"foreignKey:KeyID;references:ID;-:migration"`
		ZTagged    taggedParent          `gorm:"foreignKey:KeyID;references:ID"`
	}
	parsed := parseModel(t, &sharedChild{})
	field := parsed.FieldsByName["KeyID"]
	keys := referredKeys(field)
	if len(keys) != 2 || !keys[0].AutoIncrement || ownTagType(keys[0]) != "" || ownTagType(keys[1]) != "BIGINT" {
		t.Fatalf("unexpected references: %+v", keys)
	}
	if got := (&Dialector{}).DataTypeOf(field); got != "BIGINT" {
		t.Errorf("tagged key must take precedence over generated fallback: got %q, want BIGINT", got)
	}
}

type generatedWidthParent[T int16 | uint8 | uint64] struct {
	ID T `gorm:"primaryKey;autoIncrement"`
}

type generatedWidthChild[T int16 | uint8 | uint64] struct {
	ID       int64
	ParentID T
	Parent   generatedWidthParent[T] `gorm:"foreignKey:ParentID;references:ID"`
}

func TestForeignKeyGeneratedWidths(t *testing.T) {
	for _, tc := range []struct {
		name          string
		parent, child interface{}
		base          string
	}{
		{"int16", &generatedWidthParent[int16]{}, &generatedWidthChild[int16]{}, "INTEGER"},
		{"uint8", &generatedWidthParent[uint8]{}, &generatedWidthChild[uint8]{}, "INTEGER"},
		{"uint64", &generatedWidthParent[uint64]{}, &generatedWidthChild[uint64]{}, "BIGINT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &Dialector{}
			parent := parseModel(t, tc.parent).FieldsByName["ID"]
			child := parseModel(t, tc.child).FieldsByName["ParentID"]
			if got := d.DataTypeOf(parent); got != tc.base+" AUTO_INCREMENT" {
				t.Errorf("parent type = %q", got)
			}
			if got := d.DataTypeOf(child); got != tc.base {
				t.Errorf("foreign key type = %q, want %s", got, tc.base)
			}
		})
	}
}
