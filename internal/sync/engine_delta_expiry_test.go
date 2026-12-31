package sync

import (
	"context"
	"maps"
	"path/filepath"
	"slices"
	"testing"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"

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

// The expired change list of a shared folder says what the listing after it
// means, whether it is read by the change list or, where OneDrive has none to
// give, folder by folder.
//
// Validates: R-2.15.3
func TestRunOnce_ASharedFoldersExpiryDecidesWhatIsMissing(t *testing.T) {
	t.Parallel()

	const folder = "mount"
	for _, code := range []string{"resyncChangesUploadDifferences", "", "resyncChangesApplyDifferences"} {
		for answer, refused := range map[string]error{"the change list": nil, "not found": graph.ErrNotFound, "not allowed": graph.ErrMethodNotAllowed} {
			t.Run(code+", then "+answer, func(t *testing.T) {
				t.Parallel()

				remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
				remote.addFolder(folder, "root", "m")
				remote.addFile(t, "item-gone", folder, "gone.txt", "missing online")
				remote.addFile(t, "item-keep", folder, "keep.txt", "kept")
				remote.addFile(t, "item-more", folder, "more.txt", "more")
				client := remote.client(t)
				drive := client.DeltaFn
				list := func(ctx context.Context, driveID driveid.ID, _ string) ([]graph.Item, error) {
					page, err := drive(ctx, driveID, "")
					if err != nil {
						return nil, err
					}

					return slices.DeleteFunc(page.Items, func(item graph.Item) bool { return item.ParentID != folder }), nil
				}
				const before, after = "https://graph.example/delta?token=1", "https://graph.example/delta?token=2"
				expired, position := false, before
				client.ListChildrenRecursiveFn = list
				client.FolderDeltaFn = func(ctx context.Context, driveID driveid.ID, folderID, token string) ([]graph.Item, string, error) {
					switch {
					case expired && token == before:
						return nil, "", syncfixture.DeltaGone(code)
					case expired && refused != nil:
						return nil, "", refused
					}
					items, err := list(ctx, driveID, folderID)

					return items, position, err
				}
				eng, root := newTestEngine(t, client)
				eng.remoteRootItemID, eng.remoteRootDeltaCapable = folder, true
				eng.permHandler.remoteRootItemID = folder
				require.Equal(t, 3, runScenarioPass(t, eng).Downloads)

				remote.removeUnreported("item-gone")
				expired, position = true, after
				_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
				require.NoError(t, err)
				want := map[string]string{"gone.txt": "missing online", "keep.txt": "kept", "more.txt": "more"}
				if code == "resyncChangesApplyDifferences" {
					delete(want, "gone.txt") // OneDrive says that it was deleted
				}
				assert.Equal(t, want, harnessLocalTree(t, root))

				if refused == nil {
					return // the fake's change list tells of no delete
				}
				runScenarioPass(t, eng) // what was lost is on OneDrive again
				remote.deleteRemotely("item-keep")
				delete(want, "keep.txt")
				for range 2 {
					runScenarioPass(t, eng)
				}
				assert.Equal(t, want, harnessLocalTree(t, root), "a delete after the loss is a delete")
			})
		}
	}
}

// A shared folder whose change list OneDrive stops offering is listed whole at
// every look, and not only when a full check is due: what one lacks was deleted.
//
// Validates: R-2.15.6
func TestRunOnce_ASharedFolderListedForWantOfAChangeListShowsItsDeletes(t *testing.T) {
	t.Parallel()

	const folder = "mount"
	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder(folder, "root", "m")
	remote.addFile(t, "item-gone", folder, "gone.txt", "deleted online")
	remote.addFile(t, "item-keep", folder, "keep.txt", "kept")
	client := remote.client(t)
	drive := client.DeltaFn
	list := func(ctx context.Context, driveID driveid.ID, _ string) ([]graph.Item, error) {
		page, err := drive(ctx, driveID, "")
		if err != nil {
			return nil, err
		}

		return slices.DeleteFunc(page.Items, func(item graph.Item) bool { return item.ParentID != folder }), nil
	}
	offered := true
	client.ListChildrenRecursiveFn = list
	client.FolderDeltaFn = func(ctx context.Context, driveID driveid.ID, folderID, _ string) ([]graph.Item, string, error) {
		if !offered {
			return nil, "", graph.ErrMethodNotAllowed
		}
		items, err := list(ctx, driveID, folderID)

		return items, "https://graph.example/delta?token=1", err
	}
	eng, root := newTestEngine(t, client)
	eng.remoteRootItemID, eng.remoteRootDeltaCapable = folder, true
	eng.permHandler.remoteRootItemID = folder
	require.Equal(t, 2, runScenarioPass(t, eng).Downloads)
	due, err := testEngineFlow(t, eng).shouldRunFullRemoteRefresh(t.Context(), false)
	require.NoError(t, err)
	require.False(t, due, "the next look is no full check")

	remote.deleteRemotely("item-gone")
	offered = false
	runScenarioPass(t, eng)

	assert.Equal(t, map[string]string{"keep.txt": "kept"}, harnessLocalTree(t, root))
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
	assert.Equal(t, syncdomain.ExtentWhole, syncdomain.ResyncKindApplyDifferences.Extent())
	assert.Equal(t, syncdomain.ExtentWholeAfterLoss, syncdomain.ResyncKindUploadDifferences.Extent())
	assert.Equal(t, syncdomain.ExtentWholeAfterLoss, syncdomain.ResyncKindUnknown.Extent(), "when unsure, never delete")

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
	// the second refusal lists everything. It does not say that what is missing
	// was deleted, so that comes back.
	report := runScenarioPass(t, eng)
	assert.Equal(t, 2, refusals, "refused twice, then not asked again")
	assert.Zero(t, report.LocalDeletes, "%+v", report)
	assert.Equal(t, 1, report.Uploads, "%+v", report)
	assert.FileExists(t, filepath.Join(syncRoot, "gone.txt"))

	*refuse = false
	requireScenarioQuietPlan(t, eng)
}

// A shared folder's change list places a new file by the same rule as the
// drive's (R-2.4.20): in its parent folder, wherever that is by now.
//
// Validates: R-2.4.20
func TestMountRootItems_ANewFileLandsWhereItsParentFolderLastWasOnOneDrive(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	eng.remoteRootItemID = "mount-root"
	commit := func(items ...syncdomain.ObservedItem) {
		t.Helper()
		require.NoError(t, syncstoretest.CommitObservation(t.Context(), eng.store, items, "", eng.driveID))
	}
	commit(syncdomain.ObservedItem{ItemID: "sub", Name: "new", ItemType: syncdomain.ItemTypeFolder})

	events := eng.remoteSource(&eng.hooks).sharedFolderItems([]graph.Item{
		{ID: "b", Name: "b.txt", ParentID: "sub", DriveID: eng.driveID},
	})

	require.Len(t, events, 1)
	require.NoError(t, syncstoretest.CommitObservation(t.Context(), eng.store, events, "", eng.driveID))
	row, _, err := eng.store.GetRemoteStateByID(t.Context(), "b")
	require.NoError(t, err)
	assert.Equal(t, "new/b.txt", row.Path)
}
