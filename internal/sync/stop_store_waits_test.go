package sync

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// A local scan that reaches the watch after its stop is still committed, under
// the stop's one deadline rather than a bound of its own. When the sync
// database does not answer within that deadline, the lost scan is said once
// and the watch ends as the stop asked, without a new error: the next sync
// scans the tree again.
//
// Validates: R-6.3.9, R-2.8.3
//
//stress:repeat
func TestLoop_AScanCommitTheStopsDeadlineCutsIsSaidNotAnError(t *testing.T) {
	t.Parallel()

	logger, logs := syncfixture.NewCapturedLogger()
	eng, _ := newTestEngineWithLogger(t, &syncfixture.EngineMockClient{}, logger)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	rt.hooks.stopBound = workerTestCommitBound
	stopped := runStoppedAt(t, rt)
	scan := &syncobserve.ScanResult{
		Rows: []syncdomain.LocalStateRow{{Path: "notes.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h"}},
	}

	release := holdStoreConnection(t, eng.store)
	dirty, err := rt.applyLocalScan(stopped, scan)
	release()

	require.NoError(t, err, "the stop ends the watch, not the lost scan")
	assert.False(t, dirty)
	assert.Equal(t, 1, strings.Count(logs.String(), "before the last local scan was recorded"),
		"the lost scan is said once: %s", logs.String())
	rows, err := eng.store.ListLocalState(t.Context())
	require.NoError(t, err)
	assert.Empty(t, rows, "nothing half-written")
}

// A scan that reaches the watch after its stop, with a store that answers, is
// committed like any other.
//
// Validates: R-6.3.9, R-2.8.3
//
//stress:repeat
func TestLoop_AScanAfterTheStopIsStillCommitted(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngineWithLogger(t, &syncfixture.EngineMockClient{}, slog.New(slog.DiscardHandler))
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	scan := &syncobserve.ScanResult{
		Rows: []syncdomain.LocalStateRow{{Path: "notes.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h"}},
	}

	_, err := rt.applyLocalScan(runStoppedAt(t, rt), scan)
	require.NoError(t, err)

	rows, err := eng.store.ListLocalState(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "notes.txt", rows[0].Path)
}

// A stop that comes while a scan is being committed does not cut the commit, as it
// does not cut one that begins after it.
//
// Validates: R-6.3.9, R-2.8.3
//
//stress:repeat
func TestLoop_AStopDuringAScansCommitDoesNotCutIt(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngineWithLogger(t, &syncfixture.EngineMockClient{}, slog.New(slog.DiscardHandler))
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	scan := &syncobserve.ScanResult{
		Rows: []syncdomain.LocalStateRow{{Path: "notes.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h"}},
	}
	run, end := rt.begin(t.Context())
	defer end()

	release := holdStoreConnection(t, eng.store)
	db := syncstoretest.RawDB(t, eng.store)
	waits := db.Stats().WaitCount
	_, done := synctest.RunInBackground(t, run, func(ctx context.Context) error {
		_, err := rt.applyLocalScan(ctx, scan)
		return err
	})
	require.Eventually(t, func() bool { return db.Stats().WaitCount > waits }, synctest.EventWait, time.Millisecond,
		"the commit waits for the store")
	rt.cancelRun(nil)
	release()
	require.NoError(t, <-done)

	rows, err := eng.store.ListLocalState(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1, "the scan that was seen is committed")
}
