package syncstore

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.5.6, R-2.3.2
func TestNewSyncStore_CreatesCanonicalSchema(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	tables, err := listUserTables(ctx, store.db)
	require.NoError(t, err)
	want := []string{
		"items",
		"block_scopes",
		"delete_ledger",
		"held_deletes",
		"kept_local_folders",
		"local_hash_cache",
		"local_state",
		"lost_items",
		"observation_issues",
		"observation_state",
		"remote_tree",
		"retry_work",
		"store_metadata",
		"unread_folders",
		"waiting_work",
	}

	assert.ElementsMatch(t, want, tables)

	var columns []string
	rows, err := store.db.QueryContext(ctx, `SELECT name FROM pragma_table_info('observation_state')`)
	require.NoError(t, err)
	defer rows.Close()
	for rows.Next() {
		var name string
		require.NoError(t, rows.Scan(&name))
		columns = append(columns, name)
	}
	require.NoError(t, rows.Err())
	assert.ElementsMatch(t, []string{
		"content_drive_id",
		"cursor",
		"next_full_remote_refresh_at",
		"sync_root_bound",
		"sync_root_device",
		"sync_root_inode",
		"sync_root_fsid",
		"sync_root_birth_time",
		"sync_root_token",
		"sync_root_rebind",
		"undecided_refresh_streak",
		"releasing",
	}, columns)

	state, err := store.ReadObservationState(ctx)
	require.NoError(t, err)
	require.NotNil(t, state)
	assert.Zero(t, state.NextFullRemoteRefreshAt)
}

// requireNewSyncStoreRefusesSchema writes ddl into a fresh database file and
// asserts that opening it as a sync store refuses it as an incompatible
// schema rather than adopting or rewriting it.
func requireNewSyncStoreRefusesSchema(t *testing.T, ddl string) {
	t.Helper()

	dbPath := filepath.Join(t.TempDir(), "other.db")
	db, err := sql.Open("sqlite", SqliteFileURI(dbPath, nil))
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), ddl)
	require.NoError(t, err)
	require.NoError(t, db.Close())

	store, err := NewSyncStore(t.Context(), dbPath, synctest.TestLogger(t))
	require.Error(t, err)
	require.Nil(t, store)
	require.ErrorIs(t, err, errIncompatibleSchema)
}

// Validates: R-2.5.6
func TestNewSyncStore_RejectsNonCanonicalSchema(t *testing.T) {
	t.Parallel()

	requireNewSyncStoreRefusesSchema(t, `
		CREATE TABLE synced (
			item_id TEXT NOT NULL,
			path TEXT NOT NULL PRIMARY KEY
		);
		CREATE TABLE unknown_table (
			path TEXT NOT NULL PRIMARY KEY,
			value TEXT NOT NULL
		)`)
}

// Validates: R-2.5.6
func TestApplySchema_SeedsTheObservationStateRow(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "state.db")
	db, err := sql.Open("sqlite", SqliteFileURI(dbPath, nil))
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, db.Close())
	})

	require.NoError(t, applySchema(context.Background(), db))

	var rows int
	err = db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM observation_state`).Scan(&rows)
	require.NoError(t, err)
	assert.Equal(t, 1, rows)
}

// The stored generation decides before the shape does: a store of an older
// version is older, whatever its tables.
//
// Validates: R-2.5.6, R-2.5.9
func TestApplySchema_AnOlderGenerationIsNamedOlderWhateverItsShape(t *testing.T) {
	t.Parallel()

	db, err := sql.Open("sqlite", SqliteFileURI(filepath.Join(t.TempDir(), "state.db"), nil))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	_, err = db.ExecContext(t.Context(), CanonicalSchemaSQLForTest()+`; DROP TABLE kept_local_folders`)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), sqlEnsureStoreMetadataRow, 28)
	require.NoError(t, err)

	err = applySchema(t.Context(), db)
	require.ErrorIs(t, err, errIncompatibleSchema)
	var generationErr *storeGenerationError
	require.ErrorAs(t, err, &generationErr)
	assert.True(t, generationErr.IsOlder(), "the engine rebuilds it")
	assert.Contains(t, err.Error(), "generation 28")
}

// A store stamped with a generation this version does not know yet was
// written by a newer onedrive-go, whatever its columns.
//
// Validates: R-2.5.9
func TestApplySchema_NewerGenerationIsNamedNewer(t *testing.T) {
	t.Parallel()

	db, err := sql.Open("sqlite", SqliteFileURI(filepath.Join(t.TempDir(), "state.db"), nil))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	_, err = db.ExecContext(t.Context(), CanonicalSchemaSQLForTest()+`; CREATE TABLE future_table (path TEXT)`)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), sqlEnsureStoreMetadataRow, currentSyncStoreGeneration+1)
	require.NoError(t, err)

	err = applySchema(t.Context(), db)
	require.ErrorIs(t, err, errIncompatibleSchema)
	var generationErr *storeGenerationError
	require.ErrorAs(t, err, &generationErr)
	assert.False(t, generationErr.IsOlder())
	assert.Equal(t, currentSyncStoreGeneration+1, generationErr.stored)
}

// A store at the current generation whose shape does not match was written by
// a build that changed the schema without a new generation: neither older nor
// newer, so it is refused for an explicit reset.
//
// Validates: R-2.5.6, R-2.5.9
func TestApplySchema_CurrentGenerationWithAnotherShapeIsNotAGenerationMismatch(t *testing.T) {
	t.Parallel()

	db, err := sql.Open("sqlite", SqliteFileURI(filepath.Join(t.TempDir(), "state.db"), nil))
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, db.Close()) })

	_, err = db.ExecContext(t.Context(), CanonicalSchemaSQLForTest()+`; CREATE TABLE future_table (path TEXT)`)
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), sqlEnsureStoreMetadataRow, currentSyncStoreGeneration)
	require.NoError(t, err)

	err = applySchema(t.Context(), db)
	require.ErrorIs(t, err, errIncompatibleSchema)
	var generationErr *storeGenerationError
	assert.NotErrorAs(t, err, &generationErr)
}

// schemaFingerprintByGeneration returns the canonical schema each store
// generation shipped with, from generation 30 on. An entry is never edited:
// a schema change adds the next generation's entry and raises
// currentSyncStoreGeneration with it. A changed schema under an old
// generation is what let a build's store read as current to another build of
// the same generation and be refused for a reset instead of rebuilt (R-2.5.9).
func schemaFingerprintByGeneration() map[int]string {
	return map[int]string{
		30: "b4fc9a85d8878b55dc94b2548af3941ef962d87e37e7e6708502974a6c8dbfa9",
		31: "76a0b8f4d00627f153cf0492a42f5232451d5c9c882a9004f9c71b337d2ecbaf",
		32: "09cc54149d1abf3e5b84d803007c2b29974a3c664f7785160df5a9072b128a38",
		33: "59a5c94f6738915e86f42aeceeb835cf692c969bc4f430a3e06250d32958771d",
		34: "56f72984413a04282bdc90ff7d4fe70c858115a900de6a981bc727a0209b415e",
		35: "1d3e3c0ff593e0a82bb59a1f3829d7e2d2569e1bbe6f7b649e589c795bbf6c61",
		36: "ccacdd762e00e9d96846a178af9e0d152c02b073b3316191c596793b91543996",
		37: "7481d1c174734a0b35414eade5791d5b0c2a40904fb9bba5de6c0f66bcc5cd90",
		38: "fc7a09321f37b57389b0f9e716fc5d466a692041cb447e676bdcd8786d2208dc",
		39: "e1cdb5c3736ebdd87f3073e85b3de1bf1a00141d25b177bd8c53e9adc202cf23",
		40: "8a273022e353e7af671238d49649431449407f4db4d52ead28a67b62a13c3ba1",
		41: "2a9b1367d0452183895d35dae95ab3aac64b0af1fad928ee645b166d02468960",
		42: "17fa4159a18b399a075794ef7088ede61ecf3a8dad9db7e47a0b6a1555c244b6",
		43: "59f163502460cb7154f849b776a1ff668ae121b8a7decb3deabd7dbfddd418c0",
		44: "701e0fd0b8ea8b7662a4fe654da988dbdca76ebf3ef32f6877898b3f41f602bd",
		45: "b2c5a46d9dce0c7700d1bb219f10de1758584cae18b71222152f0a6d1163e5d1",
		46: "e744883b2a24371a01cdd1611363080043b698dfef36bb739f74e79ab2def000",
		47: "56283bfc872900aa57ec187e7bd5d2572fa4f8b9c119f92b90c215f45e3c9f28",
		48: "6277ca9aed7e413e4959f980f4e7c2969e7ddc33f5c529782d97e502c8026ab3",
		49: "bc4d66488198c798df8dc58deccf62cafafbdc5f86f841e3a496abfbd9ca7163",
		50: "cdfc892c28202d7c9ba480165c2465dfb3a4728d7ec21e726c8d028fdb1d1763",
		51: "1cb83d502dce0304cfa34512d1baf8e476c06f0deb8852506357c6199e813405",
		53: "b54443dd69e05da2ef506d099116fea69e7fc9bc0aeef6ab87fe502779787c4d",
		52: "34e9ee43f99616507cbc9569fbf7b1858bd9a70444ed1cef6600128466b551a2",
		54: "fc6f43d3d8e6fa5aaae1474ea2db3d8f9cb7c49bec7431eb196d5b90ff625781",
		55: "eaba0c3b4b1638c23ecad3dbd76f7a35c348b720605e6c0690a52b520d4f7c05",
		56: "213275608bcbbca19439dd19c349b3fe554dd551d75602e4c408ca541a6db574",
		57: "83c241c48a84931c82d43a961c8b3ab140101dbf1ba30279e2e6e2da7506b6c6",
		58: "ada1eaff85cd6aad72488df94143079895e4fe779f9aea338d4108ca38a84839",
		59: "d59de4f2378b2daeea262213515cd1c1a8f3b0be8cb345cecbee6120e88524ba",
		60: "3f2f3f01b6a19ce36b29e63ec16402f533e403257155b3b3b6a5b2e03344818b",
		61: "0cbd551f9c457cf43bd985289a5503c75f538d1ce3476b29675b48b1b65d381b",
		62: "27e3e9d3425dced9693de893a0aa9b9d6d0a449bd71a113593f086a8920df209",
		63: "c6ecd326feacf9cea83879cd8df9250b756c6f766a90ccd70b54aa6f761ce50c",
		64: "73badd11ad31b158ed5ae7bb7186e3e26105bc3105ab1974bc5268939a4513c1",
		65: "fa02859a0c22d43584c6ea0531254cc097c64f753c2714f4b718de72ecd8888d",
	}
}

// schemaFingerprint is the SHA-256 of the schema with its whitespace folded,
// so reformatting the DDL is not a schema change.
func schemaFingerprint(ddl string) string {
	sum := sha256.Sum256([]byte(strings.Join(strings.Fields(ddl), " ")))
	return hex.EncodeToString(sum[:])
}

// A schema change raises the store generation. The engine rebuilds a store
// from an older generation and refuses one from a newer generation, so the
// generation is only a contract while every distinct schema has its own.
//
// Validates: R-2.5.6, R-2.5.9
func TestCanonicalSchema_EverySchemaChangeRaisesTheGeneration(t *testing.T) {
	t.Parallel()

	fingerprints := schemaFingerprintByGeneration()
	want, recorded := fingerprints[currentSyncStoreGeneration]
	got := schemaFingerprint(CanonicalSchemaSQLForTest())
	require.True(t, recorded,
		"generation %d has no recorded schema: add %q to schemaFingerprintByGeneration",
		currentSyncStoreGeneration, got)
	assert.Equal(t, want, got,
		"the canonical schema changed under generation %d: raise currentSyncStoreGeneration "+
			"and record the new schema as the next generation's entry; never edit an existing one",
		currentSyncStoreGeneration)

	seen := make(map[string]int, len(fingerprints))
	for generation, fingerprint := range fingerprints {
		assert.LessOrEqual(t, generation, currentSyncStoreGeneration, "no schema is recorded ahead of the current generation")
		if earlier, ok := seen[fingerprint]; ok {
			assert.Failf(t, "two generations share a schema", "generations %d and %d", earlier, generation)
		}
		seen[fingerprint] = generation
	}
}
