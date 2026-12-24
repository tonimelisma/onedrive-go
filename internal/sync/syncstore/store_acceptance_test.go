package syncstore

import (
	"database/sql"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Which existing databases engine startup trusts, rebuilds and refuses, and
// with what reason. Only a marker says which version wrote a database, so one
// that has none, or whose shape is not the one its marker names, is refused
// with the reset guidance and left as it is.
//
// Validates: R-2.5.5, R-2.5.9
func TestOpenEngineSyncStore_WhichStoresItAccepts(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		change string
		reason stateStoreIncompatibleReason
	}{
		"as this version made it":    {change: `SELECT 1`},
		"an older version's":         {change: `UPDATE store_metadata SET schema_generation = 6`},
		"a newer version's":          {`UPDATE store_metadata SET schema_generation = 9999`, StateStoreIncompatibleReasonNewerVersion},
		"no marker":                  {`DELETE FROM store_metadata`, StateStoreIncompatibleReasonIncompatibleSchema},
		"no table for a marker":      {`DROP TABLE store_metadata`, StateStoreIncompatibleReasonIncompatibleSchema},
		"a marker of another form":   {`ALTER TABLE store_metadata RENAME COLUMN schema_generation TO version`, StateStoreIncompatibleReasonIncompatibleSchema},
		"a table this version lacks": {`CREATE TABLE stranger (path TEXT)`, StateStoreIncompatibleReasonIncompatibleSchema},
		"a table is missing":         {`DROP TABLE mount_boundaries`, StateStoreIncompatibleReasonIncompatibleSchema},
		"a column is missing":        {`ALTER TABLE local_hash_cache DROP COLUMN mtime`, StateStoreIncompatibleReasonIncompatibleSchema},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			ctx, dbPath := t.Context(), filepath.Join(t.TempDir(), "state.db")
			hooks := Hooks{Items: storeByItemInTests(t.Name())}
			open := func() (*SyncStore, error) {
				return OpenEngineSyncStore(ctx, dbPath, slog.New(slog.DiscardHandler), nil, hooks)
			}
			store, err := open()
			require.NoError(t, err)
			require.NoError(t, store.Close(ctx))
			db, err := sql.Open(SqliteDriverName, SqliteFileURI(dbPath, nil))
			require.NoError(t, err)
			_, err = db.ExecContext(ctx, tc.change)
			require.NoError(t, err)
			require.NoError(t, db.Close())

			store, err = open()
			if tc.reason == "" {
				require.NoError(t, err)
				require.NoError(t, store.Close(ctx))

				return
			}
			var refused *StateStoreIncompatibleError
			require.ErrorAs(t, err, &refused)
			assert.Equal(t, tc.reason, refused.Reason, "%v", refused.Cause)
			assert.FileExists(t, dbPath)
		})
	}
}
