package syncstore

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// installLocalStateWriteCounter counts every row written to or deleted from
// local_state, across all pooled connections, through ordinary triggers.
func installLocalStateWriteCounter(t *testing.T, store *SyncStore) func() int {
	t.Helper()

	ctx := t.Context()
	for _, stmt := range []string{
		`CREATE TABLE test_local_state_writes (n INTEGER NOT NULL)`,
		`INSERT INTO test_local_state_writes (n) VALUES (0)`,
		`CREATE TRIGGER test_count_local_state_insert AFTER INSERT ON local_state
			BEGIN UPDATE test_local_state_writes SET n = n + 1; END`,
		`CREATE TRIGGER test_count_local_state_update AFTER UPDATE ON local_state
			BEGIN UPDATE test_local_state_writes SET n = n + 1; END`,
		`CREATE TRIGGER test_count_local_state_delete AFTER DELETE ON local_state
			BEGIN UPDATE test_local_state_writes SET n = n + 1; END`,
	} {
		_, err := store.db.ExecContext(ctx, stmt)
		require.NoError(t, err, stmt)
	}

	return func() int {
		var n int
		require.NoError(t, store.db.QueryRowContext(context.Background(),
			`SELECT n FROM test_local_state_writes`).Scan(&n))
		return n
	}
}

func localSnapshotRows() []syncdomain.LocalStateRow {
	return []syncdomain.LocalStateRow{
		{Path: "docs", ItemType: syncdomain.ItemTypeFolder, LocalDevice: 1, LocalInode: 10, LocalHasIdentity: true},
		{Path: "docs/a.txt", ItemType: syncdomain.ItemTypeFile, Hash: "ha", Size: 3, Mtime: 1_700_000_000_000_000_000, LocalDevice: 1, LocalInode: 11, LocalHasIdentity: true},
		{Path: "docs/b.txt", ItemType: syncdomain.ItemTypeFile, Hash: "hb", Size: 4, Mtime: 1_700_000_001_000_000_000, LocalDevice: 1, LocalInode: 12, LocalHasIdentity: true},
		{Path: "empty.txt", ItemType: syncdomain.ItemTypeFile, Size: 0},
	}
}

// Validates: R-2.8.17
func TestReplaceLocalState_UnchangedSnapshotWritesNoRows(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	require.NoError(t, store.ReplaceLocalStateForTest(ctx, localSnapshotRows()))
	writes := installLocalStateWriteCounter(t, store)

	result, err := store.CommitLocalSnapshot(ctx, &LocalSnapshotCommit{Rows: localSnapshotRows()})
	require.NoError(t, err)

	assert.False(t, result.RowsChanged)
	assert.Zero(t, writes(), "an idle safety scan must not rewrite local_state")
}

// Validates: R-2.8.17
func TestReplaceLocalState_WritesOnlyTheDifference(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	require.NoError(t, store.ReplaceLocalStateForTest(ctx, localSnapshotRows()))
	writes := installLocalStateWriteCounter(t, store)

	next := localSnapshotRows()
	next[1].Hash = "ha2" // changed
	next = next[:3]      // empty.txt removed
	next = append(next, syncdomain.LocalStateRow{Path: "new.txt", ItemType: syncdomain.ItemTypeFile, Hash: "hn", Size: 1})

	result, err := store.CommitLocalSnapshot(ctx, &LocalSnapshotCommit{Rows: next})
	require.NoError(t, err)
	assert.True(t, result.RowsChanged)
	// One REPLACE (counted as one insert; SQLite fires delete triggers for
	// REPLACE only with recursive_triggers), one insert, one delete.
	assert.LessOrEqual(t, writes(), 4, "only the changed, added and removed rows are written")

	got, err := store.ListLocalState(ctx)
	require.NoError(t, err)
	assert.ElementsMatch(t, next, got, "the stored snapshot equals the new one")
}

// Validates: R-2.8.17
func TestReplaceLocalState_RestoringCompleteTruthReportsChange(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	require.NoError(t, store.ReplaceLocalStateForTest(ctx, localSnapshotRows()))
	require.NoError(t, store.MarkLocalTruthSuspect(ctx, syncdomain.LocalTruthRecoveryWatcherError))

	result, err := store.CommitLocalSnapshot(ctx, &LocalSnapshotCommit{Rows: localSnapshotRows()})
	require.NoError(t, err)
	assert.True(t, result.RowsChanged, "work held while local truth was suspect must replan once truth is complete again")

	state, err := store.ReadObservationState(ctx)
	require.NoError(t, err)
	assert.True(t, state.LocalTruthComplete)

	result, err = store.CommitLocalSnapshot(ctx, &LocalSnapshotCommit{Rows: localSnapshotRows()})
	require.NoError(t, err)
	assert.False(t, result.RowsChanged, "an unchanged snapshot over complete truth is still no change")
}

// Validates: R-2.8.17
// Over random snapshots, in any order, local_state becomes the snapshot and
// only the rows that differ are written: the store compares the two in one
// pass in path order, whose edges are rows added or gone at either end.
func TestReplaceLocalState_RandomSnapshotsLeaveTheSnapshot(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	writes := installLocalStateWriteCounter(t, store)
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: a reproducible test sequence
	stored := map[string]syncdomain.LocalStateRow{}
	for range 60 {
		next := map[string]syncdomain.LocalStateRow{}
		differ := 0
		for i := range 12 {
			if rng.IntN(2) == 0 {
				continue
			}
			row := syncdomain.LocalStateRow{Path: fmt.Sprintf("f%02d", i), ItemType: syncdomain.ItemTypeFile, Hash: "h", Size: int64(rng.IntN(2))}
			next[row.Path] = row
			if stored[row.Path] != row {
				differ++
			}
		}
		for path := range stored {
			if _, kept := next[path]; !kept {
				differ++
			}
		}
		before := writes()
		// The rows come in the map's order: random.
		rows := slices.Collect(maps.Values(next))
		result, err := store.CommitLocalSnapshot(ctx, &LocalSnapshotCommit{Rows: rows})
		require.NoError(t, err)
		assert.Equal(t, differ, writes()-before)
		got, err := store.ListLocalState(ctx)
		require.NoError(t, err)
		require.ElementsMatch(t, rows, got)
		if differ > 0 {
			assert.True(t, result.RowsChanged)
		}
		stored = next
	}
}
