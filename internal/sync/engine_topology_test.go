package sync

import (
	"context"
	"testing"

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
)

// Validates: R-2.4.3, R-2.4.8
func TestShortcutTopology_ForwardsEmptyCompleteBatch(t *testing.T) {
	t.Parallel()

	eng, _ := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
	var got []syncshortcut.ShortcutChildWorkSnapshot
	eng.shortcutChildWorkSink = func(publication syncshortcut.ShortcutChildWorkSnapshot) {
		got = append(got, publication)
	}
	refreshTestFlowInputs(eng)

	takeShortcutTopology(t, eng, &syncshortcut.ShortcutTopologyBatch{
		Kind: syncshortcut.ShortcutTopologyObservationComplete,
	})

	require.NotEmpty(t, got)
	assert.Equal(t, syncfixture.ShortcutNamespaceTestID, got[len(got)-1].NamespaceID)
	assert.Empty(t, got[len(got)-1].RunCommands)
}

// Validates: R-2.4.3, R-2.4.8
func TestShortcutTopology_PersistsParentStateBeforeHandler(t *testing.T) {
	t.Parallel()

	eng, _ := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
	eng.shortcutChildWorkSink = func(publication syncshortcut.ShortcutChildWorkSnapshot) {
		roots, err := eng.store.ListShortcutRoots(t.Context())
		require.NoError(t, err)
		require.Len(t, roots, 1)
		assert.Equal(t, "binding-1", roots[0].BindingItemID)
		assert.Equal(t, syncshortcut.ShortcutRootStateActive, roots[0].State)
		require.Len(t, publication.RunCommands, 1)
		assert.Equal(t, config.ChildMountID("personal:owner-example-com", roots[0].ID()), publication.RunCommands[0].ChildMountID)
	}
	refreshTestFlowInputs(eng)

	takeShortcutTopology(t, eng, &syncshortcut.ShortcutTopologyBatch{
		Kind:    syncshortcut.ShortcutTopologyObservationIncremental,
		Upserts: []syncshortcut.ShortcutBindingUpsert{sharedFolderNamed("binding-1", "Docs")},
	})
}

// Validates: R-2.4.3, R-2.4.8
func TestShortcutTopology_SkipsEmptyIncrementalBatch(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	eng.shortcutChildWorkSink = func(_ syncshortcut.ShortcutChildWorkSnapshot) {
		require.FailNow(t, "empty incremental topology batch should not be applied")
	}

	takeShortcutTopology(t, eng, &syncshortcut.ShortcutTopologyBatch{
		Kind: syncshortcut.ShortcutTopologyObservationIncremental,
	})
}

// Validates: R-2.4.3, R-2.4.8
func TestRunOncePublishesEmptyCompleteChildChildWorkSnapshotBeforeCommittingCursor(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
			}, "cursor-empty-complete"), nil
		},
	}
	eng, _ := newSharedFolderEngine(t, mock)
	var got []syncshortcut.ShortcutChildWorkSnapshot
	eng.shortcutChildWorkSink = func(publication syncshortcut.ShortcutChildWorkSnapshot) {
		got = append(got, publication)
	}
	refreshTestFlowInputs(eng)

	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)

	require.NotEmpty(t, got)
	assert.Equal(t, syncfixture.ShortcutNamespaceTestID, got[len(got)-1].NamespaceID)
	assert.Empty(t, got[len(got)-1].RunCommands)
	assert.Equal(t, "cursor-empty-complete", syncstoretest.ReadObservationCursorForTest(t, eng.store, t.Context(), eng.driveID.String()))
}

// What OneDrive says of the shortcuts is recorded before the position after it is
// saved. After a run that was stopped as it handed the shared folders' work over, the next
// one hands it over from the record, though the change list tells of it no more.
//
// Validates: R-2.4.3, R-2.4.8
func TestRunOnce_ASharedFoldersWorkThatWasNotHandedOverIsHandedOverByTheNextRun(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	var asked []string
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, position string) (*graph.DeltaPage, error) {
			asked = append(asked, position)
			items := []graph.Item{{ID: "root", IsRoot: true, DriveID: driveID}}
			if position == "" {
				items = append(items, graph.Item{
					ID: "binding", Name: "Docs", ParentID: "root", DriveID: driveID,
					RemoteDriveID: "drive-theirs", RemoteItemID: "theirs", RemoteIsFolder: true,
				})
			}

			return syncfixture.DeltaPageWithItems(items, "after-the-shortcut"), nil
		},
	}
	eng, _ := newSharedFolderEngine(t, mock)
	stopping, stop := context.WithCancel(t.Context())
	eng.shortcutChildWorkSink = func(syncshortcut.ShortcutChildWorkSnapshot) { stop() }
	refreshTestFlowInputs(eng)
	_, err := eng.RunOnce(stopping, syncdomain.SyncBidirectional, RunOptions{})
	require.ErrorIs(t, err, context.Canceled)

	var work syncshortcut.ShortcutChildWorkSnapshot
	eng.shortcutChildWorkSink = func(got syncshortcut.ShortcutChildWorkSnapshot) {
		work = got
	}
	refreshTestFlowInputs(eng)
	_, err = eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	assert.Equal(t, []string{"", "after-the-shortcut"}, asked)
	assert.Len(t, work.RunCommands, 1)
}

// takeShortcutTopology is what a sync does with the shortcuts of one change
// list: it records them, puts the shared folders where they belong and hands
// their work over.
func takeShortcutTopology(t *testing.T, eng *testEngine, topology *syncshortcut.ShortcutTopologyBatch) {
	t.Helper()

	flow := testEngineFlow(t, eng)
	changed, err := flow.recordShortcutTopology(t.Context(), &syncobserve.RemoteObservationBatch{ShortcutTopology: *topology})
	require.NoError(t, err)
	_, err = flow.placeSharedFolders(t.Context(), placementScan{}, changed)
	require.NoError(t, err)
}
