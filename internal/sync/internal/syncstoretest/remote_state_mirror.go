package syncstoretest

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// ReadRemoteStateRow is what the store has of an item on OneDrive, nil when it
// has none.
func ReadRemoteStateRow(t *testing.T, store *syncstore.SyncStore, itemID string) *syncstore.RemoteItemForTest {
	t.Helper()

	rows, err := store.ListRemoteStateForTest(t.Context())
	require.NoError(t, err)
	for i := range rows {
		if rows[i].ItemID == itemID {
			return &rows[i]
		}
	}

	return nil
}
