package sync

import (
	"context"
	"maps"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// expiringScenarioClient answers the next delta call that carries a saved
// token with gone, once, and otherwise serves the scenario remote.
func expiringScenarioClient(t *testing.T, remote *moveScenarioRemote, gone error) (*syncfixture.EngineMockClient, *bool) {
	t.Helper()

	client := remote.client(t)
	serve := client.DeltaFn
	expire := false
	client.DeltaFn = func(ctx context.Context, driveID driveid.ID, token string) (*graph.DeltaPage, error) {
		if expire && token != "" {
			expire = false
			return nil, gone
		}

		return serve(ctx, driveID, token)
	}

	return client, &expire
}

// Validates: R-2.15.3
func TestRunOnce_DeltaExpiredRecoverySynthesizesMissedDeletes(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-keep", "root", "keep.txt", "kept")
	remote.addFile(t, "item-gone", "root", "gone.txt", "deleted online")
	client, expire := expiringScenarioClient(t, remote, syncfixture.DeltaGone("resyncChangesApplyDifferences"))
	eng, syncRoot := newTestEngine(t, client)
	require.Equal(t, 2, runScenarioPass(t, eng).Downloads)

	// The delete happened while the token aged out: no delta window will
	// ever report it.
	remote.removeUnreported("item-gone")
	*expire = true

	report := runScenarioPass(t, eng)
	assert.Equal(t, 1, report.LocalDeletes, "the missed delete is applied: %+v", report)
	assert.NoFileExists(t, filepath.Join(syncRoot, "gone.txt"))
	assert.FileExists(t, filepath.Join(syncRoot, "keep.txt"))
	requireScenarioQuietPlan(t, eng)

	state, err := eng.store.ReadObservationState(t.Context())
	require.NoError(t, err)
	assert.NotZero(t, state.NextFullRemoteRefreshAt, "the recovery counts as a full refresh")
}

// Validates: R-2.15.3
func TestRunOnce_DeltaExpiredUploadDifferencesKeepsAndReuploadsLocal(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name string
		gone error
	}{
		{name: "upload differences", gone: syncfixture.DeltaGone("resyncChangesUploadDifferences")},
		{name: "unknown flavor", gone: syncfixture.DeltaGone("")},
		{name: "bare 410", gone: graph.ErrGone},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFile(t, "item-keep", "root", "keep.txt", "kept")
			remote.addFile(t, "item-gone", "root", "gone.txt", "missing online")
			client, expire := expiringScenarioClient(t, remote, tt.gone)
			eng, syncRoot := newTestEngine(t, client)
			require.Equal(t, 2, runScenarioPass(t, eng).Downloads)

			remote.removeUnreported("item-gone")
			*expire = true

			// OneDrive asked for the items it did not return to be uploaded
			// again; it never asked for them to be deleted here.
			report := runScenarioPass(t, eng)
			assert.Zero(t, report.LocalDeletes, "%+v", report)
			assert.Equal(t, 1, report.Uploads, "the local copy is uploaded again: %+v", report)
			got, err := localpath.ReadFile(filepath.Join(syncRoot, "gone.txt"))
			require.NoError(t, err)
			assert.Equal(t, "missing online", string(got))
			_, online := remote.itemAt("gone.txt")
			assert.True(t, online)
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-2.15.3
func TestMountRootEvents_ResyncFlavorDecidesWhatAnOrphanMeans(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	eng := &Engine{
		driveID:          driveID,
		remoteRootItemID: "mount-root",
		logger:           syncfixture.TestLogger(t),
		itemsClient: &syncfixture.EngineMockClient{
			GetItemFn: func(context.Context, driveid.ID, string) (*graph.Item, error) {
				return nil, graph.ErrNotFound
			},
		},
	}
	bl := syncfixture.SyncedStateWith(&syncdomain.SyncedEntry{
		Path: "gone.txt", DriveID: driveID, ItemID: "gone", ParentID: "mount-root", ItemType: syncdomain.ItemTypeFile,
	})

	for _, tt := range []struct {
		kind         syncdomain.ResyncKind
		wantReupload bool
	}{
		{kind: syncdomain.ResyncKindApplyDifferences, wantReupload: false},
		{kind: syncdomain.ResyncKindUploadDifferences, wantReupload: true},
		{kind: syncdomain.ResyncKindUnknown, wantReupload: true},
	} {
		events, _ := eng.remoteSource(&eng.hooks).mountRootItems(t.Context(), nil, bl, true, tt.kind)
		require.Len(t, events, 1, "kind %d", tt.kind)
		assert.True(t, events[0].IsDeleted)
		assert.Equal(t, tt.wantReupload, events[0].ReuploadLocal, "kind %d", tt.kind)
	}
}

// Validates: R-2.15.3
func TestNewDeltaExpiredError_ParsesTheResyncFlavor(t *testing.T) {
	t.Parallel()

	expired := func(cause error) error {
		return syncdomain.NewDeltaExpiredError(syncobserve.ResyncKindOfGone(cause), cause)
	}
	assert.Equal(t, syncdomain.ResyncKindApplyDifferences, syncdomain.ResyncKindOf(expired(syncfixture.DeltaGone("resyncChangesApplyDifferences"))))
	assert.Equal(t, syncdomain.ResyncKindUploadDifferences, syncdomain.ResyncKindOf(expired(syncfixture.DeltaGone("resyncChangesUploadDifferences"))))
	assert.Equal(t, syncdomain.ResyncKindUnknown, syncdomain.ResyncKindOf(expired(syncfixture.DeltaGone(""))))
	assert.Equal(t, syncdomain.ResyncKindUnknown, syncdomain.ResyncKindOf(expired(graph.ErrGone)))

	err := expired(syncfixture.DeltaGone("resyncChangesApplyDifferences"))
	require.ErrorIs(t, err, syncdomain.ErrDeltaExpired)
	require.ErrorIs(t, err, graph.ErrGone)
}

// silentAbout has OneDrive fail to answer about the item while what it returns is set.
func silentAbout(client *syncfixture.EngineMockClient, itemID string) *bool {
	silent, getItem := new(bool), client.GetItemFn
	client.GetItemFn = func(ctx context.Context, d driveid.ID, id string) (*graph.Item, error) {
		if *silent && id == itemID {
			return nil, graph.ErrServerError
		}

		return getItem(ctx, d, id)
	}

	return silent
}

// OneDrive lost an item and did not answer about it. Listings of its own that
// lack it too say nothing about why: it goes up again once OneDrive answers.
//
// Validates: R-2.15.3
func TestRunOnce_WhatOneDriveLostStaysLostUntilItAnswers(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-keep", "root", "keep.txt", "kept")
	remote.addFile(t, "item-lost", "root", "lost.txt", "lost")
	client, expired := expiringScenarioClient(t, remote, syncfixture.DeltaGone("resyncChangesUploadDifferences"))
	silent := silentAbout(client, "item-lost")
	eng, syncRoot := newTestEngine(t, client)
	runScenarioPass(t, eng)

	remote.removeUnreported("item-lost")
	*expired, *silent = true, true
	runScenarioPass(t, eng)
	*expired = false
	for _, answers := range []bool{false, true} {
		*silent = !answers
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{FullReconcile: true})
		require.NoError(t, err)
	}

	assert.Equal(t, map[string]string{"keep.txt": "kept", "lost.txt": "lost"}, remote.tree())
	assert.Equal(t, remote.tree(), harnessLocalTree(t, syncRoot))
	requireScenarioQuietPlan(t, eng)
}

// OneDrive lost an item and did not answer about it, and a friend put another
// file under its name. Asked again then, OneDrive says that the item is gone:
// what is here was not deleted, so both files stay.
//
// Validates: R-2.15.3
func TestRunOnce_WhatOneDriveLostStaysBesideAnotherOfItsName(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-lost", "root", "lost.txt", "lost")
	client, expired := expiringScenarioClient(t, remote, syncfixture.DeltaGone("resyncChangesUploadDifferences"))
	silent := silentAbout(client, "item-lost")
	eng, syncRoot := newTestEngine(t, client)
	runScenarioPass(t, eng)

	remote.removeUnreported("item-lost")
	*expired, *silent = true, true
	runScenarioPass(t, eng)
	*expired, *silent = false, false
	remote.putFileAt(t, "lost.txt", "another")
	runScenarioPass(t, eng)
	runScenarioPass(t, eng)

	assert.ElementsMatch(t, []string{"lost", "another"}, slices.Collect(maps.Values(remote.tree())))
	assert.Equal(t, remote.tree(), harnessLocalTree(t, syncRoot))
	requireScenarioQuietPlan(t, eng)
}

// OneDrive lost a folder that a friend had moved a file out of. The folder goes
// up again with what was still in it, and the file stays where the friend put it.
//
// Validates: R-2.15.3
func TestRunOnce_WhatWasMovedOutOfALostFolderIsNotLost(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-lost", "root", "d")
	remote.addFile(t, "item-in", "item-lost", "in.txt", "in")
	remote.addFile(t, "item-out", "item-lost", "out.txt", "out")
	client, expired := expiringScenarioClient(t, remote, syncfixture.DeltaGone("resyncChangesUploadDifferences"))
	eng, syncRoot := newTestEngine(t, client)
	runScenarioPass(t, eng)

	remote.moveAt(t, "d/out.txt", "out.txt")
	remote.removeUnreported("item-lost")
	*expired = true
	runScenarioPass(t, eng)
	*expired = false
	runScenarioPass(t, eng)

	assert.Equal(t, map[string]string{"d": syncfixture.ModelFolderSentinel, "d/in.txt": "in", "out.txt": "out"}, remote.tree())
	assert.Equal(t, remote.tree(), harnessLocalTree(t, syncRoot))
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.15.2
func TestRunOnce_SavedTokenOneDriveKeepsRefusingIsReenumerated(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-keep", "root", "keep.txt", "kept")
	remote.addFile(t, "item-gone", "root", "gone.txt", "deleted online")
	refused := &graph.GraphError{StatusCode: 400, Code: "invalidRequest", Err: graph.ErrBadRequest}
	client, refuse := expiringScenarioClient(t, remote, refused)
	serve := client.DeltaFn
	refusals := 0
	client.DeltaFn = func(ctx context.Context, driveID driveid.ID, token string) (*graph.DeltaPage, error) {
		if *refuse && token != "" {
			refusals++
			return nil, refused
		}
		return serve(ctx, driveID, token)
	}
	eng, syncRoot := newTestEngine(t, client)
	require.Equal(t, 2, runScenarioPass(t, eng).Downloads)

	remote.removeUnreported("item-gone")
	*refuse = true

	// A token retried on every run would leave the drive never syncing again;
	// the second refusal re-enumerates, orphans included.
	report := runScenarioPass(t, eng)
	assert.Equal(t, 2, refusals, "refused twice, then not asked again")
	assert.Equal(t, 1, report.LocalDeletes, "%+v", report)
	assert.NoFileExists(t, filepath.Join(syncRoot, "gone.txt"))

	*refuse = false
	requireScenarioQuietPlan(t, eng)
}

// A shared folder's change list places a new file by the same rule as the
// drive's (R-2.4.20): below the name its parent folder last had on OneDrive,
// which the synced state does not hold yet.
//
// Validates: R-2.4.20
func TestMountRootItems_ANewFileLandsWhereItsParentFolderLastWasOnOneDrive(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	eng.remoteRootItemID = "mount-root"
	commit := func(items ...syncdomain.ObservedItem) {
		t.Helper()
		require.NoError(t, eng.store.CommitObservation(t.Context(), items, "", eng.driveID))
	}
	commit(syncdomain.ObservedItem{DriveID: eng.driveID, ItemID: "sub", ParentID: "mount-root", Path: "new", ItemType: syncdomain.ItemTypeFolder})
	bl := syncfixture.SyncedStateWith(&syncdomain.SyncedEntry{
		Path: "old", DriveID: eng.driveID, ItemID: "sub", ParentID: "mount-root", ItemType: syncdomain.ItemTypeFolder,
	})

	events, _ := eng.remoteSource(&eng.hooks).mountRootItems(t.Context(), []graph.Item{
		{ID: "b", Name: "b.txt", ParentID: "sub", DriveID: eng.driveID},
	}, bl, false, syncdomain.ResyncKindApplyDifferences)

	require.Len(t, events, 1)
	assert.Equal(t, "new/b.txt", events[0].Path)
}
