package syncstoretest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// A test that needs a state no sync of its own made says what is synced, what
// OneDrive holds and what is here with these functions, so that it does not
// depend on how the store keeps it.

// Synced is an item both sides hold as they last agreed, with the facts each
// tells of it. The ID and the tag are OneDrive's facts.
type Synced struct {
	Path           string
	Type           syncdomain.ItemType
	Here, OneDrive syncdecide.Facts
}

// SyncedFile is a file with one hash and size on both sides.
func SyncedFile(path, itemID, hash string, size int64) Synced {
	return Synced{
		Path: path, Type: syncdomain.ItemTypeFile,
		Here: syncdecide.Facts{Hash: hash, Size: size}, OneDrive: syncdecide.Facts{ID: itemID, Hash: hash, Size: size},
	}
}

// SyncedFolder is a folder.
func SyncedFolder(path, itemID string) Synced {
	return Synced{Path: path, Type: syncdomain.ItemTypeFolder, OneDrive: syncdecide.Facts{ID: itemID}}
}

// SeedSynced records items as synced. A folder comes before what is in it.
func SeedSynced(t *testing.T, store *syncstore.SyncStore, items ...Synced) {
	t.Helper()

	for i := range items {
		item := &items[i]
		if item.Type != syncdomain.ItemTypeFile {
			item.Here.SizeUnknown, item.OneDrive.SizeUnknown = true, true
		}
		require.NoError(t, store.SeedItemForTest(t.Context(), item.Path, item.Type, &item.Here, &item.OneDrive),
			"seeding synced %s", item.Path)
	}
}

// CommitObservation saves items as what a change list says of driveID, and cursor as the
// position after them.
func CommitObservation(
	ctx context.Context, store *syncstore.SyncStore, items []syncdomain.ObservedItem, cursor string, driveID driveid.ID,
) error {
	_, err := store.CommitObservationWindow(ctx, &syncstore.ObservationWindow{
		Items: items, Cursor: cursor, DriveID: driveID, At: time.Now(),
	})
	if err != nil {
		return fmt.Errorf("commit an observation: %w", err)
	}

	return nil
}

// SeedOneDrive records items as what OneDrive was last seen to hold. A folder
// comes before what is in it.
func SeedOneDrive(t *testing.T, store *syncstore.SyncStore, items ...syncdomain.ObservedItem) {
	t.Helper()

	require.NoError(t, CommitObservation(t.Context(), store, items, "", driveid.New(syncfixture.EngineTestDriveID)), "seeding what OneDrive holds")
}

// ChangeRemembered changes what store remembers of the synced items as they
// were here, and requires that it changed any: change says whether it changed
// the facts it was given.
func ChangeRemembered(
	t *testing.T, store *syncstore.SyncStore, change func(path string, itemType syncdomain.ItemType, f *syncdecide.Facts) bool,
) {
	t.Helper()

	changed, err := store.ChangeLocalFactsForTest(t.Context(), change)
	require.NoError(t, err)
	require.Positive(t, changed, "no synced item was changed")
}

// ChangeRememberedAt is ChangeRemembered for the one item at path.
func ChangeRememberedAt(t *testing.T, store *syncstore.SyncStore, path string, change func(f *syncdecide.Facts)) {
	t.Helper()

	ChangeRemembered(t, store, func(at string, _ syncdomain.ItemType, f *syncdecide.Facts) bool {
		if at != path {
			return false
		}
		change(f)

		return true
	})
}
