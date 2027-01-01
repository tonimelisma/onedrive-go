package syncstore

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// BenchmarkCommitObservationWindow times one observation window on
// stores with 10,000 and 100,000 OneDrive items: 200 new items, as one page
// of a first sync's delta commits, and 2, as a watch's poll commits. A
// window's cost should not grow with the rows already stored: a statement
// that scans the table per window makes every poll pay for the drive's size.
//
// Run with: go test ./internal/sync/syncstore -run '^$' -bench BenchmarkCommitObservationWindow -benchtime 20x
func BenchmarkCommitObservationWindow(b *testing.B) {
	for _, shape := range []struct{ rows, window int }{
		{rows: 10_000, window: 200}, {rows: 100_000, window: 200}, {rows: 100_000, window: 2},
	} {
		rows, window := shape.rows, shape.window
		b.Run(fmt.Sprintf("rows=%d/window=%d", rows, window), func(b *testing.B) {
			store := newTestStore(b)
			ctx := b.Context()
			seedRemoteStateBench(b, store, rows)
			page := 0
			for b.Loop() {
				events := make([]syncdomain.ObservedItem, 0, window+1)
				folder := fmt.Sprintf("window-%06d", page)
				events = append(events, obsFolder("wf-"+folder, folder))
				for i := range window - 1 {
					events = append(events, obsFile(fmt.Sprintf("wi-%s-%03d", folder, i), fmt.Sprintf("%s/file-%03d.txt", folder, i)))
				}
				require.NoError(b, commitObservation(ctx, store, events, "", benchDriveID()))
				page++
			}
		})
	}
}

// seedRemoteStateBench stores rows remote items, folders of 100 files.
func seedRemoteStateBench(b *testing.B, store *SyncStore, rows int) {
	b.Helper()

	const perFolder = 100
	batch := make([]syncdomain.ObservedItem, 0, 5_000)
	flush := func() {
		require.NoError(b, commitObservation(b.Context(), store, batch, "", benchDriveID()))
		batch = batch[:0]
	}
	for i := 0; i < rows; i += perFolder + 1 {
		folder := fmt.Sprintf("seed-%05d", i/(perFolder+1))
		batch = append(batch, obsFolder("sf-"+folder, folder))
		for f := range perFolder {
			batch = append(batch, obsFile(fmt.Sprintf("si-%s-%03d", folder, f), fmt.Sprintf("%s/file-%03d.txt", folder, f)))
		}
		if len(batch) >= 5_000 {
			flush()
		}
	}
	if len(batch) > 0 {
		flush()
	}
}

func benchDriveID() driveid.ID {
	return driveid.New(syncfixture.TestDriveID)
}

// Validates: R-6.1.3
//
// The statements every observation commit runs on remote_state seek an index:
// a full scan made each window of a first sync cost more the more the drive
// already held (BenchmarkCommitObservationWindow).
func TestObservationCommit_ScansNoTablePerWindow(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)

	// i are the items: one scan of them for each item OneDrive holds makes
	// reading what it holds cost the square of the drive.
	assert.NotContains(t, strings.Split(queryPlan(t, store, `SELECT path FROM remote_state`), "\n"), "SCAN i")
	for _, query := range []string{sqlUpsertRemoteTree, sqlDeleteRemoteSubtree, sqlHasRemoteTwin} {
		for _, table := range []string{"SCAN remote_tree", "SCAN items", "SCAN r", "SCAN a", "SCAN b"} {
			assert.NotContains(t, strings.Split(queryPlan(t, store, query, make([]any, strings.Count(query, "?"))...), "\n"), table, query)
		}
	}
}

// The views that build a path from the names above it find what is in a folder by
// that folder's index in whatever statement they stand. SQLite takes an index of its
// own making on "is agreed" instead when it expects to read the view often, as below
// an OR, and then reads every item once for each item: with 100,000 files the first
// scan of a watch that had one cached hash took minutes.
//
// Validates: R-6.1.3
func TestPathViews_FindAFoldersItemsByIndex(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	prune := queryPlan(t, store, sqlPruneLocalHashCache)
	assert.Contains(t, prune, "SEARCH i USING COVERING INDEX idx_items_agreed_place (agreed_parent=?)")

	prune = queryPlan(t, store, strings.ReplaceAll(sqlPruneLocalHashCache, "synced", "remote_state"))
	assert.Contains(t, prune, "SEARCH r USING INDEX idx_remote_tree_place (parent_id=?)")
}

// What joins a side's table to one of these views by the path looks each path up. A
// path that is put together has no type of its own, and SQLite then read the whole
// view once for each row here: with 100,000 files status took more than 25 s.
//
// Validates: R-6.1.3
func TestPathViews_AreJoinedByPathThroughAnIndex(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	for _, query := range []string{
		sqlCountLocalDriftItems,
		`SELECT l.path FROM local_state l LEFT JOIN remote_state b ON b.path = l.path`,
	} {
		plan := strings.Split(queryPlan(t, store, query), "\n")
		assert.NotContains(t, plan, "SCAN b LEFT-JOIN", query)
		assert.Contains(t, plan, "SEARCH b USING AUTOMATIC COVERING INDEX (path=?) LEFT-JOIN", query)
	}
}

// queryPlan is SQLite's plan for query, one step a line.
func queryPlan(t *testing.T, store *SyncStore, query string, args ...any) string {
	t.Helper()

	rows, err := store.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
	require.NoError(t, err)
	defer func() { require.NoError(t, rows.Close()) }()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		require.NoError(t, rows.Scan(&id, &parent, &unused, &detail))
		plan = append(plan, detail)
	}
	require.NoError(t, rows.Err())

	return strings.Join(plan, "\n")
}

func TestPrefixBounds_HoldExactlyThePathsBelowThePrefix(t *testing.T) {
	t.Parallel()

	lo, hi := prefixBounds("a/")
	for p, below := range map[string]bool{"a/": true, "a/b": true, "a/\U0010FFFF": true, "a": false, "a0": false, "a.b": false, "b/": false, "a//": true} {
		assert.Equal(t, below, p >= lo && p < hi, p)
	}
	_, hi = prefixBounds("p/q:")
	assert.Equal(t, "p/q;", hi)
}
