package syncstore

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.1.3
func TestReplaceLocalState_ReplacesWholeSnapshot(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	require.NoError(t, store.ReplaceLocalStateForTest(ctx, []syncdomain.LocalStateRow{
		{
			Path:     "alpha.txt",
			ItemType: syncdomain.ItemTypeFile,
			Hash:     "hash-a",
			Size:     1,
			Mtime:    11,
		},
		{
			Path:     "folder",
			ItemType: syncdomain.ItemTypeFolder,
		},
	}))

	require.NoError(t, store.ReplaceLocalStateForTest(ctx, []syncdomain.LocalStateRow{
		{
			Path:     "beta.txt",
			ItemType: syncdomain.ItemTypeFile,
			Hash:     "hash-b",
			Size:     2,
			Mtime:    22,
		},
	}))

	rows, err := store.ListLocalState(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "beta.txt", rows[0].Path)
	assert.Equal(t, "hash-b", rows[0].Hash)
}

// Validates: R-2.8.16
func TestScannedLocalHash_IsThatOfTheLastScan(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	require.NoError(t, store.ReplaceLocalStateForTest(t.Context(), []syncdomain.LocalStateRow{
		{Path: "read.txt", ItemType: syncdomain.ItemTypeFile, Hash: "hash-a", Size: 1},
		{Path: "unreadable.txt", ItemType: syncdomain.ItemTypeFile, Size: 1},
	}))

	for path, want := range map[string]string{"read.txt": "hash-a", "unreadable.txt": "", "new.txt": ""} {
		hash, err := store.ScannedLocalHash(t.Context(), path)
		require.NoError(t, err, path)
		assert.Equal(t, want, hash, path)
	}

	require.NoError(t, store.Close(t.Context()))
	_, err := store.ScannedLocalHash(t.Context(), "read.txt")
	assert.Error(t, err)
}

// Validates: R-2.1.3
func TestReplaceLocalState_PersistsFilesystemIdentity(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	require.NoError(t, store.ReplaceLocalStateForTest(ctx, []syncdomain.LocalStateRow{
		{
			Path:             "folder",
			ItemType:         syncdomain.ItemTypeFolder,
			LocalDevice:      101,
			LocalInode:       202,
			LocalHasIdentity: true,
		},
		{
			Path:             "folder/file.txt",
			ItemType:         syncdomain.ItemTypeFile,
			Hash:             "hash-a",
			Size:             12,
			Mtime:            34,
			LocalDevice:      303,
			LocalInode:       404,
			LocalBirthTime:   505,
			LocalHasIdentity: true,
		},
	}))

	rows, err := store.ListLocalState(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, syncdomain.LocalStateRow{
		Path:             "folder",
		ItemType:         syncdomain.ItemTypeFolder,
		LocalDevice:      101,
		LocalInode:       202,
		LocalHasIdentity: true,
	}, rows[0])
	assert.Equal(t, syncdomain.LocalStateRow{
		Path:             "folder/file.txt",
		ItemType:         syncdomain.ItemTypeFile,
		Hash:             "hash-a",
		Size:             12,
		Mtime:            34,
		LocalDevice:      303,
		LocalInode:       404,
		LocalBirthTime:   505,
		LocalHasIdentity: true,
	}, rows[1])
}

// changeLocalStateForTest deletes what is at and below each of gone and writes
// rows, as a step does with what it changed on disk.
func changeLocalStateForTest(t *testing.T, store *SyncStore, rows []syncdomain.LocalStateRow, gone []string) {
	t.Helper()

	tx, err := beginPerfTx(t.Context(), store.db)
	require.NoError(t, err)
	for _, path := range gone {
		require.NoError(t, deleteLocalStatePrefixTx(t.Context(), tx, path))
	}
	for i := range rows {
		require.NoError(t, upsertLocalStateRowTx(t.Context(), tx, rows[i]))
	}
	require.NoError(t, tx.Commit())
}

// Validates: R-2.8.8
func TestScopedLocalStateMutation_UpsertReadAndDeleteExactPath(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	require.NoError(t, store.ReplaceLocalStateForTest(ctx, []syncdomain.LocalStateRow{{
		Path:     "kept.txt",
		ItemType: syncdomain.ItemTypeFile,
		Hash:     "old",
		Size:     1,
	}}))

	changeLocalStateForTest(t, store, []syncdomain.LocalStateRow{
		{
			Path:             "kept.txt",
			ItemType:         syncdomain.ItemTypeFile,
			Hash:             "new",
			Size:             2,
			Mtime:            22,
			LocalDevice:      33,
			LocalInode:       44,
			LocalHasIdentity: true,
		},
		{
			Path:     "added.txt",
			ItemType: syncdomain.ItemTypeFile,
			Hash:     "added",
			Size:     3,
		},
	}, nil)

	rows, err := store.ListLocalState(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, syncdomain.LocalStateRow{
		Path:             "kept.txt",
		ItemType:         syncdomain.ItemTypeFile,
		Hash:             "new",
		Size:             2,
		Mtime:            22,
		LocalDevice:      33,
		LocalInode:       44,
		LocalHasIdentity: true,
	}, rows[1])

	changeLocalStateForTest(t, store, nil, []string{"kept.txt"})

	rows, err = store.ListLocalState(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "added.txt", rows[0].Path)
}

// Validates: R-2.8.8
func TestDeleteLocalStatePrefix_DeletesDirectoryAndDescendantsOnly(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	require.NoError(t, store.ReplaceLocalStateForTest(ctx, []syncdomain.LocalStateRow{
		{Path: "docs", ItemType: syncdomain.ItemTypeFolder},
		{Path: "docs/a.txt", ItemType: syncdomain.ItemTypeFile},
		{Path: "docs/nested", ItemType: syncdomain.ItemTypeFolder},
		{Path: "docs/nested/b.txt", ItemType: syncdomain.ItemTypeFile},
		{Path: "Docs", ItemType: syncdomain.ItemTypeFolder},
		{Path: "Docs/a.txt", ItemType: syncdomain.ItemTypeFile},
		{Path: "docs sibling.txt", ItemType: syncdomain.ItemTypeFile},
		{Path: "docs2/a.txt", ItemType: syncdomain.ItemTypeFile},
	}))

	changeLocalStateForTest(t, store, nil, []string{"docs"})

	rows, err := store.ListLocalState(ctx)
	require.NoError(t, err)
	assert.Equal(t, []syncdomain.LocalStateRow{
		{Path: "Docs", ItemType: syncdomain.ItemTypeFolder},
		{Path: "Docs/a.txt", ItemType: syncdomain.ItemTypeFile},
		{Path: "docs sibling.txt", ItemType: syncdomain.ItemTypeFile},
		{Path: "docs2/a.txt", ItemType: syncdomain.ItemTypeFile},
	}, rows)
}

// Validates: R-2.8.8
func TestDeleteLocalStatePrefix_EscapesSQLWildcards(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	require.NoError(t, store.ReplaceLocalStateForTest(ctx, []syncdomain.LocalStateRow{
		{Path: `100%_done`, ItemType: syncdomain.ItemTypeFolder},
		{Path: `100%_done/file.txt`, ItemType: syncdomain.ItemTypeFile},
		{Path: `100xxdone/file.txt`, ItemType: syncdomain.ItemTypeFile},
		{Path: `100%_done_else/file.txt`, ItemType: syncdomain.ItemTypeFile},
		{Path: `slash\folder`, ItemType: syncdomain.ItemTypeFolder},
		{Path: `slash\folder/file.txt`, ItemType: syncdomain.ItemTypeFile},
		{Path: `slashXfolder/file.txt`, ItemType: syncdomain.ItemTypeFile},
	}))

	changeLocalStateForTest(t, store, nil, []string{`100%_done`})
	changeLocalStateForTest(t, store, nil, []string{`slash\folder`})

	rows, err := store.ListLocalState(ctx)
	require.NoError(t, err)
	assert.Equal(t, []syncdomain.LocalStateRow{
		{Path: `100%_done_else/file.txt`, ItemType: syncdomain.ItemTypeFile},
		{Path: `100xxdone/file.txt`, ItemType: syncdomain.ItemTypeFile},
		{Path: `slashXfolder/file.txt`, ItemType: syncdomain.ItemTypeFile},
	}, rows)
}

// Validates: R-2.8.8
func TestDeleteLocalStatePrefix_UsesCharacterLengthForUnicodePrefix(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	require.NoError(t, store.ReplaceLocalStateForTest(ctx, []syncdomain.LocalStateRow{
		{Path: "é", ItemType: syncdomain.ItemTypeFolder},
		{Path: "é/docs", ItemType: syncdomain.ItemTypeFolder},
		{Path: "é/docs/file.txt", ItemType: syncdomain.ItemTypeFile},
		{Path: "é/docs/nested", ItemType: syncdomain.ItemTypeFolder},
		{Path: "é/docs/nested/file.txt", ItemType: syncdomain.ItemTypeFile},
		{Path: "é/docs2/file.txt", ItemType: syncdomain.ItemTypeFile},
		{Path: "e/docs/file.txt", ItemType: syncdomain.ItemTypeFile},
	}))

	changeLocalStateForTest(t, store, nil, []string{"é/docs"})

	rows, err := store.ListLocalState(ctx)
	require.NoError(t, err)
	paths := make([]string, 0, len(rows))
	for _, row := range rows {
		paths = append(paths, row.Path)
	}
	assert.ElementsMatch(t, []string{
		"é",
		"é/docs2/file.txt",
		"e/docs/file.txt",
	}, paths)
}

// Validates: R-2.8.8
func TestReplaceLocalState_MarksLocalTruthComplete(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	require.NoError(t, store.MarkLocalTruthSuspect(ctx, syncdomain.LocalTruthRecoveryDroppedEvents))
	state := readObservationStateForTest(t, store, ctx)
	assert.False(t, state.LocalTruthComplete)

	require.NoError(t, store.ReplaceLocalStateForTest(ctx, []syncdomain.LocalStateRow{{
		Path:     "fresh.txt",
		ItemType: syncdomain.ItemTypeFile,
	}}))

	state = readObservationStateForTest(t, store, ctx)
	assert.True(t, state.LocalTruthComplete)
}

// Validates: R-2.8.8
func TestDeleteLocalStatePrefix_SeeksThePrimaryKey(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	plan := queryPlanText(t, store.db, sqlDeleteLocalStateSubtree, localStateSubtreeArgs("docs")...)

	assert.Regexp(t, `SEARCH local_state USING COVERING INDEX sqlite_autoindex_local_state_\d+ \(path=\?\)`, plan,
		"the delete must find the path itself by the primary key; query plan:\n%s", plan)
	assert.Regexp(t, `SEARCH local_state USING COVERING INDEX sqlite_autoindex_local_state_\d+ \(path>\? AND path<\?\)`, plan,
		"the delete must range-scan the rows below the path; query plan:\n%s", plan)
	assert.NotContains(t, plan, "SCAN local_state", "the delete must not read every row; query plan:\n%s", plan)
}

// queryPlanText is how SQLite says it will run query.
func queryPlanText(t *testing.T, tx sqlTxRunner, query string, args ...any) string {
	t.Helper()

	rows, err := tx.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
	require.NoError(t, err)
	defer rows.Close()

	var plan strings.Builder
	for rows.Next() {
		var id, parent, notUsed int
		var detail string
		require.NoError(t, rows.Scan(&id, &parent, &notUsed, &detail))
		fmt.Fprintf(&plan, "%d/%d %s\n", id, parent, detail)
	}
	require.NoError(t, rows.Err())

	return plan.String()
}
