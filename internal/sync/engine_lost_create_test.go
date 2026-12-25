package sync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-5.6.15
//
// Live, 2026-11-01: the watch client was killed with uploads in flight.
// OneDrive created one file's empty item two seconds after the kill, so the
// record of it was never written, and the next pass planned a create
// conflict: the user's file was renamed to a conflict copy and the empty
// item downloaded in its place. The intent recorded before the request is
// what the recovered engine recognizes the empty item by.
func TestRunOnce_EmptyItemACrashLeftUnrecordedIsFinishedNotConflicted(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "orphan", "root", "doc.txt", "")
	eng, syncRoot := newTestEngine(t, remote.client(t))
	require.NoError(t, recordCreate(t.Context(), eng.store, &syncdomain.PendingCreate{
		Path: "doc.txt",
	}))
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "doc.txt"), []byte("the user's content\n"), 0o600))

	report := runScenarioPass(t, eng)

	assert.Equal(t, "the user's content\n", remote.tree()["doc.txt"], "the content goes into the empty item")
	assert.Equal(t, 1, report.Uploads)
	assert.Zero(t, report.Downloads, "the empty item is not downloaded over the user's file")
	entries, err := os.ReadDir(syncRoot)
	require.NoError(t, err)
	for _, entry := range entries {
		assert.NotContains(t, entry.Name(), ".conflict-", "no conflict copy")
	}
	assertSyncInvariants(t, &syncHarness{eng: eng, remote: remote, syncRoot: syncRoot})
}

// Validates: R-5.6.15
//
// A create ended without an answer before it reached OneDrive (a connection
// reset), so its intent was kept for a create that might still land. The
// user then renamed the file away: no create at the old path is retried, no
// item appears there, and the intent stayed for good (model test, chaos seeds
// 9 and 11). The next pass, whose complete local scan finds nothing at the
// path, drops it.
func TestRunOnce_CreateIntentOfAFileRenamedAwayIsDropped(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)
	original := filepath.Join(h.syncRoot, "doc.txt")
	require.NoError(t, os.WriteFile(original, []byte("my words\n"), 0o600))

	refuseCreatesUnanswered(remote, true)
	_, err := h.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	require.Empty(t, remote.tree(), "the create never reached OneDrive")
	pending, found, err := pendingCreateAt(t.Context(), h.eng.store, "doc.txt")
	require.NoError(t, err)
	require.True(t, found, "the intent outlives a create whose outcome is unknown")
	require.Empty(t, pending.ItemID)

	refuseCreatesUnanswered(remote, false)
	require.NoError(t, os.Rename(original, filepath.Join(h.syncRoot, "renamed.txt")))
	expireRetryWork(t, h.eng)
	h.beginRound(t)
	runScenarioPass(t, h.eng)

	_, found, err = pendingCreateAt(t.Context(), h.eng.store, "doc.txt")
	require.NoError(t, err)
	assert.False(t, found, "no create will ever claim the intent of a file renamed away")
	assert.Equal(t, map[string]string{"renamed.txt": "my words\n"}, remote.tree())
	assertSyncInvariants(t, h)
}

// Validates: R-5.6.15
//
// The process died with a create in flight, OneDrive made the empty item
// after it was gone, and the user deleted the local file before the restart.
// The remote observation claims the empty file for the intent before the
// step after planning drops intents whose file is gone, so by then the record
// names the item: the pass deletes the placeholder instead of downloading an
// empty file the user never had.
func TestRunOnce_EmptyItemOfAKilledCreateWhoseFileWasDeletedIsRemoved(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	// A file both sides keep, so deleting the placeholder does not empty the
	// remote side, which the delete-safety hold would hold for confirmation.
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	require.NoError(t, recordCreate(t.Context(), h.eng.store, &syncdomain.PendingCreate{
		Path: "doc.txt",
	}))
	remote.mu.Lock()
	remote.addFile(t, "orphan", "root", "doc.txt", "")
	remote.mu.Unlock()
	h.beginRound(t)
	report := runScenarioPass(t, h.eng)

	assert.Equal(t, map[string]string{"keep.txt": "keep\n"}, remote.tree(), "the empty placeholder is deleted")
	assert.Zero(t, report.Downloads, "the placeholder is not downloaded")
	assert.NoFileExists(t, filepath.Join(h.syncRoot, "doc.txt"))
	assertSyncInvariants(t, h)
}

// Validates: R-5.6.15
//
// A watch replan refreshes the local tree and plans on the OneDrive changes
// the observers committed before it. A create whose answer was lost may have
// landed without a change batch showing it yet, so a replan after the user
// removed the local file keeps the fresh intent: dropped there, the batch
// that then showed the empty file would have it downloaded as a stranger's.
// Kept, the batch claims it, and the next replan deletes the placeholder.
//
//stress:repeat
func TestLoop_ReplanKeepsAFreshCreateIntentForTheBatchThatShowsItsFile(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remote := newMoveScenarioRemote(driveID)
	// A file both sides keep, so deleting the placeholder does not empty the
	// remote side, which the delete-safety hold would hold for confirmation.
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	ctx := t.Context()
	require.NoError(t, recordCreate(ctx, eng.store, &syncdomain.PendingCreate{
		Path: "doc.txt",
	}))

	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	bl, err := eng.store.Load(ctx)
	require.NoError(t, err)
	pipe := &runPipeline{bl: bl, mode: syncdomain.SyncBidirectional}
	applied, err := rt.runSteadyStateReplan(ctx, pipe)
	require.NoError(t, err)
	require.True(t, applied)
	pending, found, err := pendingCreateAt(ctx, eng.store, "doc.txt")
	require.NoError(t, err)
	require.True(t, found, "a replan that observed only the local tree keeps a fresh intent")
	require.Empty(t, pending.ItemID)

	// The create had landed: the next change batch shows its empty file.
	remote.mu.Lock()
	remote.addFile(t, "orphan", "root", "doc.txt", "")
	landed := *remote.items["orphan"]
	remote.mu.Unlock()
	require.NoError(t, rt.handleRemoteObservationBatch(ctx, &syncobserve.RemoteObservationBatch{
		Source: syncobserve.RemoteObservationBatchPrimaryWatch,
		Observed: []syncdomain.ObservedItem{{
			DriveID: driveID, ItemID: landed.ID, ParentID: "root", Path: "doc.txt", ItemType: syncdomain.ItemTypeFile,
			Hash: landed.QuickXorHash, Size: 0, Mtime: landed.ModifiedAt.UnixNano(), ETag: landed.ETag,
		}},
	}))
	pending, found, err = pendingCreateAt(ctx, eng.store, "doc.txt")
	require.NoError(t, err)
	require.True(t, found)

	applied, err = rt.runSteadyStateReplan(ctx, pipe)
	require.NoError(t, err)
	require.True(t, applied)
	outbox := rt.currentOutbox()
	require.Len(t, outbox, 1, "one action: the placeholder's delete")
	assert.Equal(t, syncdomain.ActionRemoteDelete, outbox[0].Action.Type, "not a download of the empty file")
	assert.Equal(t, "doc.txt", outbox[0].Action.Path)
	assert.Equal(t, landed.ID, outbox[0].Action.ItemID)

	// The pass that runs it deletes the placeholder and downloads nothing.
	report := runScenarioPass(t, eng)
	assert.Equal(t, map[string]string{"keep.txt": "keep\n"}, remote.tree(), "the empty placeholder is deleted")
	assert.Zero(t, report.Downloads)
	assert.NoFileExists(t, filepath.Join(syncRoot, "doc.txt"))
}

// refuseCreatesUnanswered makes every create of remote fail the way a
// connection reset before the request reached OneDrive does: an unknown
// outcome, and nothing made.
func refuseCreatesUnanswered(remote *moveScenarioRemote, refuse bool) {
	remote.mu.Lock()
	defer remote.mu.Unlock()
	if !refuse {
		remote.refuseCreate = nil
		return
	}
	remote.refuseCreate = func(_, name string) error { return scenarioCreateAnswerLost(name) }
}

// Validates: R-5.6.15
//
// The answer to the create was lost and, before the next sync, somebody
// renamed the folder on OneDrive the empty item was made in. The item is
// recognized by the folder it is in, not by the folder's old name.
func TestRunOnce_EmptyItemACrashLeftUnrecordedInARenamedFolderIsFinished(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	require.NoError(t, recordCreate(t.Context(), eng.store, &syncdomain.PendingCreate{
		Path: "docs/doc.txt",
	}))
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "docs", "doc.txt"), []byte("my words\n"), 0o600))
	remote.addFile(t, "orphan", "item-docs", "doc.txt", "")
	remote.move("item-docs", "root", "papers")

	runScenarioPass(t, eng)
	runScenarioPass(t, eng)

	want := map[string]string{"papers": "/", "papers/doc.txt": "my words\n"}
	assert.Equal(t, want, remote.tree())
	assert.Equal(t, want, harnessLocalTree(t, syncRoot))
	requireScenarioQuietPlan(t, eng)
}
