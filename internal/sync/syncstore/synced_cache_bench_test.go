package syncstore

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// benchSyncedItems is a drive-scale synced state.
const benchSyncedItems = 100_000

const benchFilesPerFolder = 100

// BenchmarkSyncedLookups times what a pass asks the `synced` view at drive scale: a lookup by path and by item ID for
// every entry, one full iteration, and a case-variant lookup per folder. The
// view returns entries by value, so this is the price of that copy.
//
// Run with: go test ./internal/sync/syncstore -run '^$' -bench BenchmarkSyncedLookups
func BenchmarkSyncedLookups(b *testing.B) {
	entries := make([]*syncdomain.SyncedEntry, 0, benchSyncedItems)
	paths := make([]string, 0, benchSyncedItems)
	for i := range benchSyncedItems {
		path := fmt.Sprintf("folder-%04d/file-%03d.txt", i/benchFilesPerFolder, i%benchFilesPerFolder)
		paths = append(paths, path)
		entries = append(entries, &syncdomain.SyncedEntry{
			Path: path, ItemID: fmt.Sprintf("id-%d", i), ItemType: syncdomain.ItemTypeFile,
			LocalSize: int64(i), LocalHash: "h", RemoteHash: "h", ETag: "e",
		})
	}
	view := newSyncedCache(indexSyncedEntries(entries))

	b.ResetTimer()
	for b.Loop() {
		var sum int64
		for i, path := range paths {
			byPath, _ := view.GetByPath(path)
			sum += byPath.LocalSize
			byID, _ := view.GetByID(entries[i].ItemID)
			sum += byID.LocalSize
		}
		view.ForEachPath(func(_ string, entry syncdomain.SyncedEntry) { sum += entry.LocalSize })
		require.NotZero(b, sum, "the lookups found nothing")
	}
}
