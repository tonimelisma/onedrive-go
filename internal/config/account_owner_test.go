package config

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// A drive and its state database have one owner when a personal and a work
// account share an address: the one on record, else the account of the
// drive's kind, and none for a shared folder without a record.
//
// Validates: R-3.5.2
func TestCatalog_ADriveAndItsStoreBelongToTheSameAccount(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	personal := driveid.MustCanonicalID("personal:both@example.com")
	work := driveid.MustCanonicalID("business:both@example.com")
	recorded := driveid.MustCanonicalID("shared:both@example.com:b!drive1:01ITEM1")
	catalog := &Catalog{Drives: map[string]CatalogDrive{
		recorded.String(): {CanonicalID: recorded.String(), OwnerAccountCanonical: work.String()},
	}}

	tests := []struct {
		drive          string
		personal, work bool
	}{
		{drive: personal.String(), personal: true},
		{drive: work.String(), work: true},
		{drive: "sharepoint:both@example.com:marketing:Docs", work: true},
		{drive: recorded.String(), work: true},
		{drive: "shared:both@example.com:b!drive2:01ITEM2"},
	}
	for _, tt := range tests {
		cid := driveid.MustCanonicalID(tt.drive)
		assert.Equal(t, tt.personal, catalog.DriveBelongsToAccount(cid, personal), tt.drive)
		assert.Equal(t, tt.work, catalog.DriveBelongsToAccount(cid, work), tt.drive)
		assert.Equal(t, tt.personal, catalog.StateDBBelongsToAccount(DriveStatePath(cid), personal), tt.drive)
		assert.Equal(t, tt.work, catalog.StateDBBelongsToAccount(DriveStatePath(cid), work), tt.drive)
	}
}
