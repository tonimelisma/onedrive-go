package syncstore

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// BenchmarkCommitObservationWindow times one observation window on
// remote_state tables of 10,000 and 100,000 rows: 200 new items, as one page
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
				require.NoError(b, store.CommitObservation(ctx, events, "", benchDriveID()))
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
		require.NoError(b, store.CommitObservation(b.Context(), batch, "", benchDriveID()))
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
	return obsFile("x", "x").DriveID
}

// Validates: R-6.1.3
//
// The statements every observation commit runs on remote_state seek an index:
// a full scan made each window of a first sync cost more the more the drive
// already held (BenchmarkCommitObservationWindow).
func TestObservationCommit_ScansNoTablePerWindow(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	if store.ByItem() {
		// i are the items: one scan of them for each item OneDrive holds makes
		// reading what it holds cost the square of the drive.
		assert.NotContains(t, strings.Split(queryPlan(t, store, sqlListRemoteState), "\n"), "SCAN i")

		return
	}
	lo, hi := prefixBounds(remoteParkMarker)
	for name, query := range map[string]struct {
		sql  string
		args []any
		plan string
	}{
		// The partial index holds the shadowed twins alone.
		"twin shadows": {sql: sqlListRemoteTwinShadows, plan: "USING COVERING INDEX idx_remote_state_twin_shadows"},
		"parked rows": {
			sql: sqlFirstParkedRemoteRow, args: []any{lo, hi},
			plan: "SEARCH remote_state USING COVERING INDEX sqlite_autoindex_remote_state_2",
		},
	} {
		assert.Contains(t, queryPlan(t, store, query.sql, query.args...), query.plan, name)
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
	_, hi = prefixBounds("p/:twin:")
	assert.Equal(t, "p/:twin;", hi)
}
