package dialector

import (
	"strings"
	"testing"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type linkOwner struct {
	gorm.Model
	Code string `gorm:"unique"`
}

type linkTag struct {
	ID   uint
	Code string `gorm:"unique"`
}

type linkNote struct {
	ID        uint
	LinkRowID uint
}

type linkRow struct {
	ID        uint
	Name      string
	OwnerID   uint
	Owner     *linkOwner
	OwnerCode string
	ByCode    *linkOwner `gorm:"foreignKey:OwnerCode;references:Code"`
	Notes     []linkNote
	Tags      []linkTag `gorm:"many2many:link_row_tags"`
}

var (
	// A clash with a unique key: the server counts 2 rows, and the driver returns
	// no ID. Drivers up to v0.3.0 return one that belongs to no row.
	duplicateRow    = execReply{affected: 2}
	duplicateRowOld = execReply{insertID: 12, affected: 2}
	newRow          = execReply{insertID: 7, affected: 1}
)

// A row that clashes on a unique key while its primary key is zero has no known
// key. GORM would copy that zero into the rows that point to it.
func TestDuplicateWithoutKeyIsNotLinked(t *testing.T) {
	upsert := func(db *gorm.DB) *gorm.DB { return db.Clauses(clause.OnConflict{UpdateAll: true}) }
	for name, tc := range map[string]struct {
		replies []execReply
		write   func(db *gorm.DB) error
		sent    []string // the start of each statement that may be sent
		link    string
	}{
		"belongs to": {[]execReply{duplicateRow}, func(db *gorm.DB) error {
			return db.Create(&linkRow{Owner: &linkOwner{Code: "a"}}).Error
		}, []string{`INSERT INTO "link_owners"`}, "linkRow.Owner"},
		"belongs to, driver v0.3.0": {[]execReply{duplicateRowOld}, func(db *gorm.DB) error {
			return db.Create(&linkRow{Owner: &linkOwner{Code: "a"}}).Error
		}, []string{`INSERT INTO "link_owners"`}, "linkRow.Owner"},
		"belongs to, second of a slice": {[]execReply{newRow, duplicateRow}, func(db *gorm.DB) error {
			return db.Create(&[]linkRow{{Owner: &linkOwner{Code: "a"}}, {Owner: &linkOwner{Code: "b"}}}).Error
		}, []string{`INSERT INTO "link_owners"`, `INSERT INTO "link_owners"`}, "linkRow.Owner"},
		"belongs to, on an update": {[]execReply{duplicateRow}, func(db *gorm.DB) error {
			return db.Save(&linkRow{ID: 1, Owner: &linkOwner{Code: "a"}}).Error
		}, []string{`INSERT INTO "link_owners"`}, "linkRow.Owner"},
		"belongs to, FullSaveAssociations": {[]execReply{duplicateRow}, func(db *gorm.DB) error {
			return db.Session(&gorm.Session{FullSaveAssociations: true}).Create(&linkRow{Owner: &linkOwner{Code: "a"}}).Error
		}, []string{`INSERT INTO "link_owners"`}, "linkRow.Owner"},
		"many to many": {[]execReply{newRow, duplicateRow}, func(db *gorm.DB) error {
			return db.Create(&linkRow{Tags: []linkTag{{Code: "a"}}}).Error
		}, []string{`INSERT INTO "link_rows"`, `INSERT INTO "link_tags"`}, "linkRow.Tags"},
		"Append to a many to many": {[]execReply{newRow, duplicateRow}, func(db *gorm.DB) error {
			return db.Model(&linkRow{ID: 1}).Association("Tags").Append(&linkTag{Code: "a"}, &linkTag{Code: "b"})
		}, []string{`INSERT INTO "link_tags"`, `INSERT INTO "link_tags"`}, "linkRow.Tags"},
		"parent of a has many": {[]execReply{duplicateRow}, func(db *gorm.DB) error {
			return upsert(db).Create(&linkRow{Notes: []linkNote{{}}}).Error
		}, []string{`INSERT INTO "link_rows"`}, "linkRow.Notes"},
		"parent of a many to many": {[]execReply{duplicateRow}, func(db *gorm.DB) error {
			return upsert(db).Create(&linkRow{Tags: []linkTag{{ID: 3}}}).Error
		}, []string{`INSERT INTO "link_rows"`}, "linkRow.Tags"},
	} {
		t.Run(name, func(t *testing.T) {
			pool := &recordingPool{replies: tc.replies}
			err := tc.write(openPool(t, pool, gorm.Config{}))
			if err == nil || !strings.HasPrefix(err.Error(), "cubrid: ") || !strings.Contains(err.Error(), tc.link) {
				t.Errorf("error %v, want one that names %s", err, tc.link)
			}
			if len(pool.sent) != len(tc.sent) {
				t.Fatalf("sent %q, want %d statements", pool.sent, len(tc.sent))
			}
			for i, want := range tc.sent {
				if !strings.HasPrefix(pool.sent[i], want) {
					t.Errorf("statement %d: %s, want %s", i+1, pool.sent[i], want)
				}
			}
		})
	}
}

// A duplicate whose key goes nowhere is no error, nor is one that brought its key.
func TestDuplicateThatIsNotLinkedByItsKey(t *testing.T) {
	for name, tc := range map[string]struct {
		replies []execReply
		write   func(db *gorm.DB) error
		sent    int
	}{
		"belongs to with its key": {[]execReply{duplicateRow}, func(db *gorm.DB) error {
			return db.Create(&linkRow{Owner: &linkOwner{Model: gorm.Model{ID: 5}, Code: "a"}}).Error
		}, 2},
		"belongs to through another column": {[]execReply{duplicateRow}, func(db *gorm.DB) error {
			return db.Create(&linkRow{ByCode: &linkOwner{Code: "a"}}).Error
		}, 2},
		"child of a has many": {[]execReply{newRow, duplicateRow}, func(db *gorm.DB) error {
			return db.Create(&linkRow{Notes: []linkNote{{}}}).Error
		}, 2},
		"Append of a row with its key": {[]execReply{duplicateRow}, func(db *gorm.DB) error {
			return db.Model(&linkRow{ID: 1}).Association("Tags").Append(&linkTag{ID: 3, Code: "a"})
		}, 2},
		"parent with omitted associations": {[]execReply{duplicateRow}, func(db *gorm.DB) error {
			return db.Clauses(clause.OnConflict{UpdateAll: true}).Omit(clause.Associations).
				Create(&linkRow{Notes: []linkNote{{}}, Tags: []linkTag{{Code: "a"}}}).Error
		}, 1},
		"parent with empty associations": {[]execReply{duplicateRow}, func(db *gorm.DB) error {
			return db.Clauses(clause.OnConflict{UpdateAll: true}).Create(&linkRow{Notes: []linkNote{}, Tags: []linkTag{}}).Error
		}, 1},
		"linked earlier in the same chain": {[]execReply{newRow, newRow, duplicateRow}, func(db *gorm.DB) error {
			tx := db.Clauses(clause.OnConflict{DoNothing: true})
			owner := &linkOwner{Code: "a"}
			if err := tx.Create(&linkRow{Owner: owner}).Error; err != nil {
				return err
			}
			*owner = linkOwner{Code: "a"}
			return tx.Model(owner).Create(owner).Error
		}, 3},
	} {
		t.Run(name, func(t *testing.T) {
			pool := &recordingPool{replies: tc.replies}
			if err := tc.write(openPool(t, pool, gorm.Config{})); err != nil || len(pool.sent) != tc.sent {
				t.Fatalf("error %v, sent %q, want %d statements", err, pool.sent, tc.sent)
			}
		})
	}
}
