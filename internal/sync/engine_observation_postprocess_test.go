package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

func testRemoteCreateItem(path string, itemID string, driveID string) syncdomain.RemoteItem {
	return syncdomain.RemoteItem{ObservedItem: syncdomain.ObservedItem{
		Path:     path,
		ItemID:   itemID,
		ParentID: "root",
		DriveID:  mustParseDriveID(driveID),
		ItemType: syncdomain.ItemTypeFile,
		Hash:     fmt.Sprintf("hash-%s", itemID),
		Size:     12,
		Mtime:    123,
		ETag:     fmt.Sprintf("etag-%s", itemID),
	}}
}

func testMountRootWatchBatch(
	engine *Engine,
	mode syncdomain.RemoteObservationMode,
	events []syncdomain.RemoteItem,
	cursorToken string,
	findings syncdomain.ObservationFindingsBatch,
) syncobserve.RemoteObservationBatch {
	batch := buildRemoteObservationBatch(
		engine.logger,
		mode,
		events,
		cursorToken,
		false,
		findings,
	)
	batch.Source = syncobserve.RemoteObservationBatchMountRoot
	batch.ApplyAck = make(chan error, 1)

	return batch
}

func mustParseDriveID(raw string) driveid.ID {
	id := driveid.New(raw)
	if id.IsZero() {
		panic("test drive ID must be non-zero")
	}
	return id
}

// What a change list says of shortcuts is recorded before its cursor, so a
// watch that stops before it hands the shared folders' work over hands it over
// from the store the next time.
//
// Validates: R-2.4.3, R-2.4.8
func TestHandleRemoteObservationBatch_AShortcutIsStoredWhenHandingItOverFails(t *testing.T) {
	t.Parallel()

	eng, _ := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
	// The watch runtime takes the sink when it is built.
	refused := errors.New("the orchestrator is gone")
	eng.shortcutChildWorkSink = func(context.Context, syncshortcut.ShortcutChildWorkSnapshot) error { return refused }
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	batch := buildPrimaryWatchBatch(eng.logger, nil, "cursor-1")
	batch.CursorToken = "cursor-1"
	batch.ShortcutTopology = syncshortcut.ShortcutTopologyBatch{
		NamespaceID: eng.shortcutNamespaceID,
		Kind:        syncshortcut.ShortcutTopologyObservationComplete,
		Upserts:     []syncshortcut.ShortcutBindingUpsert{sharedFolderNamed("a", "Alpha")},
	}

	require.ErrorIs(t, rt.handleRemoteObservationBatch(t.Context(), &batch), refused)

	work, err := eng.shortcutRoots().readChildWork(t.Context())
	require.NoError(t, err)
	assert.Len(t, work.RunCommands, 1)
}

// What a change list says of shortcuts and cannot be stored is read again: the
// cursor stays behind it.
//
// Validates: R-2.4.3, R-2.4.8
func TestHandleRemoteObservationBatch_AShortcutThatCannotBeStoredLeavesTheCursor(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	record := config.SharedFoldersPath(filepath.Join(filepath.Dir(syncRoot), "test.db"))
	require.NoError(t, os.RemoveAll(record))
	require.NoError(t, os.MkdirAll(filepath.Join(record, "in the way"), 0o700))
	batch := buildPrimaryWatchBatch(eng.logger, nil, "cursor-2")
	batch.ShortcutTopology = syncshortcut.ShortcutTopologyBatch{
		NamespaceID: eng.shortcutNamespaceID,
		Kind:        syncshortcut.ShortcutTopologyObservationComplete,
		Upserts:     []syncshortcut.ShortcutBindingUpsert{sharedFolderNamed("a", "Alpha")},
	}

	require.ErrorContains(t, rt.handleRemoteObservationBatch(t.Context(), &batch), "the record of the shared folders")

	assert.Empty(t, syncstoretest.ReadObservationCursorForTest(t, eng.store, t.Context(), eng.driveID.String()))
}

// Validates: R-2.1.2
func TestHandleRemoteObservationBatch_PrimaryWatchCommitsObservedRowsAndCursor(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	ctx := t.Context()

	batch := buildPrimaryWatchBatch(eng.logger, []syncdomain.RemoteItem{
		testRemoteCreateItem("primary-watch.txt", "item-primary", eng.driveID.String()),
	}, "cursor-primary")
	err := rt.handleRemoteObservationBatch(ctx, &batch)
	require.NoError(t, err)

	remoteRow, found, err := eng.store.GetRemoteStateByID(ctx, eng.driveID, "item-primary")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "primary-watch.txt", remoteRow.Path)
	assert.Equal(t, "cursor-primary", syncstoretest.ReadObservationCursorForTest(t, eng.store, ctx, eng.driveID.String()))
}

// Validates: R-2.1.2
func TestHandleRemoteObservationBatch_FilteredPrimaryWatchDoesNotMarkDirty(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngineInDirWith(t, t.Context(), &syncfixture.EngineMockClient{}, t.TempDir(), func(inputs *engineInputs) {
		inputs.ContentFilter = syncdomain.ContentFilterConfig{IgnoredDirs: []string{"hidden"}}
	})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)
	ctx := t.Context()

	folder := testRemoteCreateItem("hidden", "item-folder", eng.driveID.String())
	folder.ItemType, folder.Hash = syncdomain.ItemTypeFolder, ""
	file := testRemoteCreateItem("hidden/remote.txt", "item-hidden", eng.driveID.String())
	file.ParentID = folder.ItemID
	batch := buildPrimaryWatchBatch(eng.logger, []syncdomain.RemoteItem{folder, file}, "cursor-hidden")
	err := rt.handleRemoteObservationBatch(ctx, &batch)
	require.NoError(t, err)

	remoteRow, found, err := eng.store.GetRemoteStateByID(ctx, eng.driveID, "item-hidden")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "hidden/remote.txt", remoteRow.Path)
	assert.Equal(t, "cursor-hidden", syncstoretest.ReadObservationCursorForTest(t, eng.store, ctx, eng.driveID.String()))
	assert.Nil(t, rt.resources.dirtyBuf.FlushImmediate())
}

// Validates: R-2.4.2
func TestRemoteChangeNeedsReplan_TransitionMatrix(t *testing.T) {
	t.Parallel()

	filter := syncdomain.ContentFilterConfig{IgnoredDirs: []string{"hidden"}}
	tests := []struct {
		name string
		path string
		old  string
		want bool
	}{
		{
			name: "hidden to hidden does not wake",
			path: "hidden/new.txt",
			old:  "hidden/old.txt",
			want: false,
		},
		{
			name: "visible to hidden wakes",
			path: "hidden/new.txt",
			old:  "visible/old.txt",
			want: true,
		},
		{
			name: "hidden to visible wakes",
			path: "visible/new.txt",
			old:  "hidden/old.txt",
			want: true,
		},
		{
			name: "visible to visible wakes",
			path: "visible/new.txt",
			old:  "visible/old.txt",
			want: true,
		},
		{
			name: "hidden create does not wake",
			path: "hidden/create.txt",
			want: false,
		},
		{
			name: "visible delete wakes",
			path: "visible/delete.txt",
			want: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			change := syncobserve.RemoteChange{Path: tt.path, OldPath: tt.old, ItemType: syncdomain.ItemTypeFile}
			assert.Equal(t, tt.want, remoteChangeNeedsReplan(filter, &change))
		})
	}
}

// Validates: R-2.1.2
func TestHandleRemoteObservationBatch_MountRootWatchCommitsObservedRowsAndPendingCursor(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	ctx := t.Context()

	pendingCursor := "cursor-shared"
	batch := testMountRootWatchBatch(
		eng.Engine,
		syncdomain.RemoteObservationModeDelta,
		[]syncdomain.RemoteItem{
			testRemoteCreateItem("shared-watch.txt", "item-shared", eng.driveID.String()),
		},
		pendingCursor,
		newRemoteObservationFindingsBatch(),
	)
	err := rt.handleRemoteObservationBatch(ctx, &batch)
	require.NoError(t, err)

	remoteRow, found, err := eng.store.GetRemoteStateByID(ctx, eng.driveID, "item-shared")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, "shared-watch.txt", remoteRow.Path)
	assert.Equal(t, pendingCursor, syncstoretest.ReadObservationCursorForTest(t, eng.store, ctx, eng.driveID.String()))
}

// Validates: R-2.8.3
func TestHandleRemoteObservationBatch_MountRootEnumerateClampRearmsRefreshTimerImmediately(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	ctx := t.Context()

	clock := syncfixture.NewManualClock(time.Date(2026, 4, 22, 9, 0, 0, 0, time.UTC))
	installManualClockForTestEngine(eng, clock)

	require.NoError(t, eng.store.CommitObservationCursor(ctx, eng.driveID, "cursor-shared"))
	require.NoError(t, eng.store.MarkFullRemoteRefresh(
		ctx,
		eng.driveID,
		clock.Now(),
		syncdomain.RemoteObservationModeDelta,
	))
	require.NoError(t, rt.armFullRefreshTimer(ctx))

	initialDueAt := clock.Now().Add(syncdomain.FullRemoteRefreshInterval)
	enumerateDueAt := clock.Now().Add(syncstore.RemoteRefreshEnumerateInterval)
	assert.True(t, clock.HasPendingTimerAt(initialDueAt))
	assert.False(t, clock.HasPendingTimerAt(enumerateDueAt))

	batch := testMountRootWatchBatch(
		eng.Engine,
		syncdomain.RemoteObservationModeEnumerate,
		nil,
		"",
		newRemoteObservationFindingsBatch(),
	)
	err := rt.handleRemoteObservationBatch(ctx, &batch)
	require.NoError(t, err)

	state, err := eng.store.ReadObservationState(ctx)
	require.NoError(t, err)
	assert.Equal(t, enumerateDueAt.UnixNano(), state.NextFullRemoteRefreshAt)
	assert.False(t, clock.HasPendingTimerAt(initialDueAt))
	assert.True(t, clock.HasPendingTimerAt(enumerateDueAt))
}

// Validates: R-2.10.4
func TestHandleRemoteObservationBatch_MountRootReconcilesRemoteReadDeniedFindings(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	ctx := t.Context()

	batch := testMountRootWatchBatch(
		eng.Engine,
		syncdomain.RemoteObservationModeEnumerate,
		nil,
		"",
		rootReadFailureObservationFindingsBatch(eng.driveID, syncdomain.IssueRemoteReadDenied),
	)
	err := rt.handleRemoteObservationBatch(ctx, &batch)
	require.NoError(t, err)

	issues, err := eng.store.ListObservationIssues(ctx)
	require.NoError(t, err)
	require.Len(t, issues, 1)
	assert.Equal(t, "/", issues[0].Path)
	assert.Equal(t, syncdomain.IssueRemoteReadDenied, issues[0].IssueType)
	assert.Equal(t, syncdomain.SKPermRemoteRead(""), issues[0].ScopeKey)

	scopes, err := eng.store.ListBlockScopes(ctx)
	require.NoError(t, err)
	assert.Empty(t, scopes, "mount-root remote read-denied findings should not create block scope rows")
}

// Validates: R-2.10.4
func TestHandleRemoteObservationBatch_PrimaryWatchClearsRemoteReadDeniedFindingsOnHealthyPoll(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	ctx := t.Context()

	findings := rootReadFailureObservationFindingsBatch(eng.driveID, syncdomain.IssueRemoteReadDenied)
	require.NoError(t, eng.store.ReconcileObservationFindings(ctx, &findings))

	batch := buildPrimaryWatchBatch(eng.logger, []syncdomain.RemoteItem{
		testRemoteCreateItem("primary-watch.txt", "item-primary", eng.driveID.String()),
	}, "cursor-primary")
	err := rt.handleRemoteObservationBatch(ctx, &batch)
	require.NoError(t, err)

	issues, err := eng.store.ListObservationIssues(ctx)
	require.NoError(t, err)
	assert.Empty(t, issues)

	scopes, err := eng.store.ListBlockScopes(ctx)
	require.NoError(t, err)
	assert.Empty(t, scopes)
}

// Validates: R-2.1.2
//
//stress:repeat
func TestHandleRemoteObservationBatch_PrimaryWatchCanceledContextReturnsCommitError(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	batch := buildPrimaryWatchBatch(eng.logger, []syncdomain.RemoteItem{
		testRemoteCreateItem("primary-canceled.txt", "item-canceled", eng.driveID.String()),
	}, "cursor-canceled")
	err := rt.handleRemoteObservationBatch(ctx, &batch)
	require.Error(t, err)
	assert.ErrorIs(t, err, context.Canceled)
}

// Validates: R-2.1.2, R-2.10.4
func TestHandleRemoteObservationBatch_PrimaryWatchReconcileFailureIsFatal(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)

	ctx := t.Context()
	require.NoError(t, eng.store.Close(ctx))

	batch := buildPrimaryWatchBatch(eng.logger, nil, "")
	batch.Findings = rootReadFailureObservationFindingsBatch(eng.driveID, syncdomain.IssueRemoteReadDenied)

	err := rt.handleRemoteObservationBatch(ctx, &batch)
	require.Error(t, err)
	assert.True(t, isFatalObserverError(err))
}

// Validates: R-2.1.2, R-2.10.4
func TestCommitLocalScan_ReturnsErrorOnFailure(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)

	ctx := t.Context()
	require.NoError(t, eng.store.Close(ctx))

	_, err := rt.commitLocalScan(ctx, []syncdomain.SkippedItem{{
		Path:   "blocked.txt",
		Reason: syncdomain.IssueInvalidFilename,
		Detail: "invalid",
	}}, syncstore.LocalSnapshotCommit{})
	require.Error(t, err)
}

// Validates: R-2.8.4
//
// A full check whose result could not be saved runs again after a minute, and
// a new plan reads what of it was saved.
func TestHandleRemoteObservationBatch_FullRefreshApplyFailureRunsTheCheckAgain(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)

	ctx := t.Context()
	require.NoError(t, eng.store.Close(ctx))

	batch := buildRemoteObservationBatch(
		eng.logger,
		syncdomain.RemoteObservationModeDelta,
		nil,
		"",
		true,
		rootReadFailureObservationFindingsBatch(eng.driveID, syncdomain.IssueRemoteReadDenied),
	)
	batch.Source = syncobserve.RemoteObservationBatchFullRefresh
	batch.ArmFullRefreshTimer = true
	clock := syncfixture.NewManualClock(time.Date(2026, 4, 22, 9, 0, 0, 0, time.UTC))
	installManualClockForTestEngine(eng, clock)
	err := rt.handleRemoteObservationBatch(ctx, &batch)
	require.NoError(t, err)

	assert.NotNil(t, rt.resources.dirtyBuf.FlushImmediate())
	assert.True(t, clock.HasPendingTimerAt(clock.Now().Add(time.Minute)))
}

// Validates: R-2.10.4
func TestHandleRemoteObservationBatch_DoesNotReloadActiveScopesAfterObservationReconcile(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	ctx := t.Context()

	syncstoretest.SeedSynced(t, eng.store, syncstoretest.SyncedFile("blocked.txt", "blocked-item", "", 0))

	serviceScope := &syncdomain.ActiveScope{
		Key:           syncdomain.SKService(),
		TrialInterval: time.Minute,
		NextTrialAt:   eng.nowFunc().Add(time.Minute),
	}
	rt.sched.PutScope(serviceScope)

	batch := buildPrimaryWatchBatch(eng.logger, nil, "")
	batch.Findings = rootReadFailureObservationFindingsBatch(eng.driveID, syncdomain.IssueRemoteReadDenied)
	require.NoError(t, rt.handleRemoteObservationBatch(ctx, &batch))

	activeScopes := rt.sched.Scopes()
	require.Len(t, activeScopes, 1)
	assert.Equal(t, syncdomain.SKService(), activeScopes[0].Key)

	runtime, err := rt.runSteadyStateCurrentPlan(ctx, syncdomain.SyncBidirectional, nil)
	require.NoError(t, err)
	assert.Empty(t, plannedActions(t, runtime), "read-denied observation findings should suppress planning without reloading active scopes")
}

// Validates: R-2.17.2, R-2.15.3
//
// A watch-mode delta that deletes a folder makes the full refresh due
// within FullRefreshAfterFolderDeleteDelay, since delta never reports an item moved into the folder in the
// same window. The tombstone echo of a folder this client deleted (no longer
// in the store) does not.
func TestHandleRemoteObservationBatch_SyncedFolderTombstonePullsFullRefreshForward(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		inStore  bool
		wantPull bool
	}{
		{name: "synced folder", inStore: true, wantPull: true},
		{name: "own delete echo", inStore: false, wantPull: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
			setupWatchEngine(t, eng)
			rt := testEngineFlow(t, eng)
			ctx := t.Context()
			now := eng.nowFunc()
			require.NoError(t, eng.store.MarkFullRemoteRefresh(ctx, eng.driveID, now, syncdomain.RemoteObservationModeDelta))

			if tc.inStore {
				require.NoError(t, eng.store.CommitObservation(ctx, []syncdomain.ObservedItem{
					{Path: "bin", DriveID: eng.driveID, ItemID: "item-bin", ParentID: "root", ItemType: syncdomain.ItemTypeFolder},
				}, "", eng.driveID))
			}
			batch := buildPrimaryWatchBatch(eng.logger, []syncdomain.RemoteItem{{ObservedItem: syncdomain.ObservedItem{
				Path:      "bin",
				ItemID:    "item-bin",
				ParentID:  "root",
				DriveID:   eng.driveID,
				ItemType:  syncdomain.ItemTypeFile,
				IsDeleted: true,
			}}}, "cursor-after-delete")
			require.NoError(t, rt.handleRemoteObservationBatch(ctx, &batch))

			state, err := eng.store.ReadObservationState(ctx)
			require.NoError(t, err)
			if tc.wantPull {
				assert.Less(t, state.NextFullRemoteRefreshAt, now.Add(time.Hour).UnixNano(), "the full refresh is due soon, not in 24 h")
				assert.GreaterOrEqual(t, state.NextFullRemoteRefreshAt, now.Add(syncdomain.FullRefreshAfterFolderDeleteDelay).UnixNano(),
					"but deferred, so a burst of folder deletions shares one enumeration")
				return
			}
			assert.Equal(t, now.Add(syncdomain.FullRemoteRefreshInterval).UnixNano(), state.NextFullRemoteRefreshAt)
		})
	}
}

// Validates: R-2.17.2, R-2.15.3
//
// A new item at the path of one OneDrive no longer has, and never reported
// gone, waits for a full refresh, which is due soon whether or not the old item
// was ever downloaded. A listing of everything finds what is gone by itself.
func TestHandleRemoteObservationBatch_AnItemAtAnotherOnesPathPullsFullRefreshForward(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		fullRefresh bool
		want        time.Duration
	}{
		{name: "a window of changes", want: syncdomain.FullRefreshAfterFolderDeleteDelay},
		{name: "a full refresh", fullRefresh: true, want: syncdomain.FullRemoteRefreshInterval},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
			clock := syncfixture.NewManualClock(time.Date(2026, 4, 22, 9, 0, 0, 0, time.UTC))
			installManualClockForTestEngine(eng, clock)
			setupWatchEngine(t, eng)
			rt := testEngineFlow(t, eng)
			ctx := t.Context()
			require.NoError(t, eng.store.MarkFullRemoteRefresh(ctx, eng.driveID, clock.Now(), syncdomain.RemoteObservationModeDelta))
			item := func(id string) syncdomain.ObservedItem {
				return syncdomain.ObservedItem{DriveID: eng.driveID, ItemID: id, ParentID: "root", Path: "a.txt", ItemType: syncdomain.ItemTypeFile, Hash: id, Size: 1}
			}
			require.NoError(t, eng.store.CommitObservation(ctx, []syncdomain.ObservedItem{item("never-downloaded")}, "", eng.driveID))

			batch := buildPrimaryWatchBatch(eng.logger, []syncdomain.RemoteItem{{ObservedItem: item("new")}}, "cursor-new")
			batch.MarkFullRemoteRefresh = tc.fullRefresh
			require.NoError(t, rt.handleRemoteObservationBatch(ctx, &batch))

			state, err := eng.store.ReadObservationState(ctx)
			require.NoError(t, err)
			assert.Equal(t, clock.Now().Add(tc.want).UnixNano(), state.NextFullRemoteRefreshAt)
		})
	}
}

// Validates: R-2.17.2, R-2.15.3
//
// A friend moves a file into a folder of a shared folder and deletes that
// folder; the change list reports only the folder. The next full check comes
// within FullRefreshAfterFolderDeleteDelay there too, and deletes the file here.
func TestRunOnce_AFileMovedIntoADeletedFolderOfASharedFolderIsDeletedHere(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	const share, content = "mount-root-root", "data"
	inShare := func(id, name string, folder bool) graph.Item {
		item := graph.Item{ID: id, Name: name, ParentID: share, DriveID: driveID, ETag: "etag-" + id, IsFolder: folder}
		if !folder {
			item.Size, item.QuickXorHash = int64(len(content)), syncfixture.HashContentQuickXor(t, content)
		}
		return item
	}
	keep := inShare("keep", "keep.txt", false)
	whole := []graph.Item{inShare("bin", "bin", true), inShare("moved", "moved.txt", false), keep}
	window := []graph.Item{}
	mock := &syncfixture.EngineMockClient{
		FolderDeltaFn: func(_ context.Context, _ driveid.ID, _, token string) ([]graph.Item, string, error) {
			changes := window
			if token == "" {
				changes = whole
			}
			return changes, "position", nil
		},
		GetItemFn: func(_ context.Context, _ driveid.ID, id string) (*graph.Item, error) {
			for i := range whole {
				if whole[i].ID == id {
					return &whole[i], nil
				}
			}
			return nil, graph.ErrNotFound
		},
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			n, err := io.WriteString(w, content)
			return int64(n), err
		},
	}
	inputs := newTestEngineInputs(t, mock, t.TempDir())
	inputs.RemoteRootItemID, inputs.RemoteRootDeltaCapable, inputs.FolderDelta = share, true, mock
	eng, err := newEngine(t.Context(), inputs)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, eng.Close(t.Context())) })
	clock := syncfixture.NewManualClock(time.Date(2026, 4, 22, 9, 0, 0, 0, time.UTC))
	installManualClock(eng, clock)
	runPass := func() {
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
	}
	runPass()
	moved := filepath.Join(inputs.SyncRoot, "moved.txt")
	require.FileExists(t, moved)

	whole = []graph.Item{keep}
	window = []graph.Item{{ID: "bin", DriveID: driveID, IsDeleted: true}}
	runPass()
	window = nil
	clock.Advance(syncdomain.FullRefreshAfterFolderDeleteDelay)
	runPass()

	assert.NoFileExists(t, moved, "it went with the folder")
	assert.NoDirExists(t, filepath.Join(inputs.SyncRoot, "bin"))
	assert.FileExists(t, filepath.Join(inputs.SyncRoot, "keep.txt"))
}
