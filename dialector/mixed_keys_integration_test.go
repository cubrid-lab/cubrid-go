//go:build integration

package dialector

import "testing"

type liveMixedKey struct {
	ID   int
	Name string
	Kind string `gorm:"default:(-)"`
}

// The rows of a slice that have no key get a generated one, and the slice then
// holds the key that is in the table.
func TestCreateWithAndWithoutKeysIntegration(t *testing.T) {
	db := openLive(t)
	createLiveTable(t, db, &liveMixedKey{}, "id BIGINT AUTO_INCREMENT PRIMARY KEY, name VARCHAR(16), kind VARCHAR(16) DEFAULT 'none'")
	rows := []liveMixedKey{{ID: 1000, Name: "a"}, {Name: "b", Kind: "k"}, {ID: 2000, Name: "c"}, {Name: "d"}}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	for i, want := range []liveMixedKey{{1000, "a", "none"}, {rows[1].ID, "b", "k"}, {2000, "c", "none"}, {rows[3].ID, "d", "none"}} {
		var got liveMixedKey
		if err := db.Where("name = ?", want.Name).First(&got).Error; err != nil || got.ID == 0 || got != want {
			t.Errorf("row %d: %+v, error %v, want %+v", i, got, err, want)
		}
	}
}
