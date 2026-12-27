package syncfixture

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-6.3.4
//
// A snapshot owns copies: neither the entries it was built from nor the
// values it hands out can change what it answers.
func TestSyncedSnapshot_HandsOutValuesItOwns(t *testing.T) {
	t.Parallel()

	source := &syncdomain.SyncedEntry{
		Path:      "docs/Readme.txt",
		DriveID:   driveid.New("drive1"),
		ItemID:    "item-1",
		ItemType:  syncdomain.ItemTypeFile,
		LocalHash: "hash-1",
	}
	snapshot := NewSyncedSnapshot([]*syncdomain.SyncedEntry{source})
	source.LocalHash = "changed by the caller"

	byPath, ok := snapshot.GetByPath("docs/Readme.txt")
	require.True(t, ok)
	assert.Equal(t, "hash-1", byPath.LocalHash)
	byPath.LocalHash = "changed by a reader"

	byID, ok := snapshot.GetByID("item-1")
	require.True(t, ok)
	assert.Equal(t, "hash-1", byID.LocalHash)

	var seen []string
	snapshot.ForEachPath(func(path string, entry syncdomain.SyncedEntry) {
		seen = append(seen, path+"="+entry.LocalHash)
	})
	assert.Equal(t, []string{"docs/Readme.txt=hash-1"}, seen)
	assert.Equal(t, 1, snapshot.Len())

	_, ok = snapshot.GetByPath("docs/missing.txt")
	assert.False(t, ok)
	_, ok = snapshot.GetByID("missing")
	assert.False(t, ok)
	assert.Equal(t, 0, NewSyncedSnapshot(nil).Len())
}
