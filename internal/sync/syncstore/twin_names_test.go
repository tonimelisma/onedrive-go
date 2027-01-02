package syncstore

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.12.6
func TestCommitObservation_RemoteTwinsInOneBatchDoNotFailTheCommit(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)
	for _, order := range [][]string{{"composed", "decomposed"}, {"decomposed", "composed"}} {
		mgr := newTestStore(t)
		items := make([]syncdomain.ObservedItem, 0, len(order))
		for _, id := range order {
			items = append(items, syncdomain.ObservedItem{ItemID: id, Name: syncfixture.RemoteTwinPath, ItemType: syncdomain.ItemTypeFile, Hash: "h-" + id, Size: 1})
		}

		// Before: "UNIQUE constraint failed: remote_state.path" failed the
		// whole commit, and every retry of the drive with it.
		require.NoError(t, commitObservation(t.Context(), mgr, items, "t1", driveID), order)

		holder := readRemoteStateRow(t, mgr, order[0])
		twin := readRemoteStateRow(t, mgr, order[1])
		require.NotNil(t, holder)
		require.NotNil(t, twin)
		assert.Equal(t, syncfixture.RemoteTwinPath, holder.Path)
		assert.Equal(t, syncfixture.RemoteTwinPath, twin.Path)
		assert.Equal(t, []string{syncfixture.RemoteTwinPath}, twinIssuePaths(t, mgr))
	}
}

// Validates: R-2.12.6
func TestCommitObservation_RemoteTwinAcrossBatchesKeepsTheSyncedHolder(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	driveID := driveid.New(syncfixture.TestDriveID)
	require.NoError(t, commitObservation(t.Context(), mgr, []syncdomain.ObservedItem{
		{ItemID: "synced", Name: syncfixture.RemoteTwinPath, ItemType: syncdomain.ItemTypeFile, Hash: "h1", Size: 1},
	}, "t1", driveID))

	require.NoError(t, commitObservation(t.Context(), mgr, []syncdomain.ObservedItem{
		{ItemID: "newcomer", Name: syncfixture.RemoteTwinPath, ItemType: syncdomain.ItemTypeFile, Hash: "h2", Size: 1},
	}, "t2", driveID))

	assert.Equal(t, syncfixture.RemoteTwinPath, readRemoteStateRow(t, mgr, "synced").Path, "the one that was there stays")
	assert.Equal(t, syncfixture.RemoteTwinPath, readRemoteStateRow(t, mgr, "newcomer").Path)
	assert.Equal(t, []string{syncfixture.RemoteTwinPath}, twinIssuePaths(t, mgr))
}

// Validates: R-2.12.6
func TestCommitObservation_RemoteTwinFolderKeepsItsSubtreeApart(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	driveID := driveid.New(syncfixture.TestDriveID)
	folder := namekey.Stored("ά")
	require.NoError(t, commitObservation(t.Context(), mgr, []syncdomain.ObservedItem{
		{ItemID: "oxia", Name: folder, ItemType: syncdomain.ItemTypeFolder},
		{ItemID: "tonos", Name: folder, ItemType: syncdomain.ItemTypeFolder},
		{ItemID: "kid-a", ParentID: "oxia", Name: "same.txt", ItemType: syncdomain.ItemTypeFile, Hash: "a", Size: 1},
		{ItemID: "kid-b", ParentID: "tonos", Name: "same.txt", ItemType: syncdomain.ItemTypeFile, Hash: "b", Size: 1},
	}, "t1", driveID))

	assert.Equal(t, folder+"/same.txt", readRemoteStateRow(t, mgr, "kid-a").Path)
	assert.Equal(t, folder+"/same.txt", readRemoteStateRow(t, mgr, "kid-b").Path)
	assert.Equal(t, []string{folder}, twinIssuePaths(t, mgr), "the two folders share a name, what is in them does not")

	// Deleting one folder leaves the other with what is in it.
	require.NoError(t, commitObservation(t.Context(), mgr, []syncdomain.ObservedItem{
		{ItemID: "oxia", Name: folder, ItemType: syncdomain.ItemTypeFolder, IsDeleted: true},
	}, "t2", driveID))

	assert.Nil(t, readRemoteStateRow(t, mgr, "kid-a"))
	assert.Equal(t, folder, readRemoteStateRow(t, mgr, "tonos").Path)
	assert.Equal(t, folder+"/same.txt", readRemoteStateRow(t, mgr, "kid-b").Path)
	assert.Empty(t, twinIssuePaths(t, mgr))
}

// A twin leaves another issue at its path: what that says is as true as before.
//
// Validates: R-2.12.6
func TestCommitObservation_ATwinLeavesAnotherIssueAtItsPath(t *testing.T) {
	t.Parallel()

	mgr := newTestStore(t)
	seedObservationIssueForTest(t, mgr, syncfixture.RemoteTwinPath, syncdomain.IssueLocalReadDenied, syncdomain.ScopeKey{})
	seedObservationIssueForTest(t, mgr, "other.txt", syncdomain.IssueLocalReadDenied, syncdomain.ScopeKey{})
	require.NoError(t, commitObservation(t.Context(), mgr, []syncdomain.ObservedItem{
		{ItemID: "a", Name: syncfixture.RemoteTwinPath, ItemType: syncdomain.ItemTypeFile, Hash: "ha", Size: 1},
		{ItemID: "b", Name: syncfixture.RemoteTwinPath, ItemType: syncdomain.ItemTypeFile, Hash: "hb", Size: 1},
	}, "t1", driveid.New(syncfixture.TestDriveID)))

	rows, err := mgr.ListObservationIssues(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []syncdomain.ObservationIssueRow{
		{Path: "other.txt", IssueType: syncdomain.IssueLocalReadDenied},
		{Path: syncfixture.RemoteTwinPath, IssueType: syncdomain.IssueLocalReadDenied},
		{Path: syncfixture.RemoteTwinPath, IssueType: syncdomain.IssueRemoteNameTwin},
	}, rows)
}

// Validates: R-2.12.6
func TestCommitObservation_RemoteTwinRecoversWhenOneIsDeletedOrRenamed(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)
	twins := func(t *testing.T) *SyncStore {
		t.Helper()
		mgr := newTestStore(t)
		require.NoError(t, commitObservation(t.Context(), mgr, []syncdomain.ObservedItem{
			{ItemID: "a", Name: syncfixture.RemoteTwinPath, ItemType: syncdomain.ItemTypeFile, Hash: "ha", Size: 1},
			{ItemID: "b", Name: syncfixture.RemoteTwinPath, ItemType: syncdomain.ItemTypeFile, Hash: "hb", Size: 1},
		}, "t1", driveID))
		return mgr
	}

	t.Run("holder deleted", func(t *testing.T) {
		t.Parallel()
		mgr := twins(t)
		require.NoError(t, commitObservation(t.Context(), mgr, []syncdomain.ObservedItem{
			{ItemID: "a", Name: syncfixture.RemoteTwinPath, ItemType: syncdomain.ItemTypeFile, IsDeleted: true},
		}, "t2", driveID))
		assert.Equal(t, syncfixture.RemoteTwinPath, readRemoteStateRow(t, mgr, "b").Path)
		assert.Empty(t, twinIssuePaths(t, mgr))
	})

	t.Run("holder found gone by a live read", func(t *testing.T) {
		t.Parallel()
		mgr := twins(t)
		require.NoError(t, mgr.ForgetRemoteItem(t.Context(), "a"))
		assert.Equal(t, syncfixture.RemoteTwinPath, readRemoteStateRow(t, mgr, "b").Path)
		assert.Empty(t, twinIssuePaths(t, mgr))
	})

	t.Run("twin found gone by a live read", func(t *testing.T) {
		t.Parallel()
		mgr := twins(t)
		require.NoError(t, mgr.ForgetRemoteItem(t.Context(), "b"))
		assert.Equal(t, syncfixture.RemoteTwinPath, readRemoteStateRow(t, mgr, "a").Path)
		assert.Empty(t, twinIssuePaths(t, mgr))
	})

	t.Run("twin deleted", func(t *testing.T) {
		t.Parallel()
		mgr := twins(t)
		require.NoError(t, commitObservation(t.Context(), mgr, []syncdomain.ObservedItem{
			{ItemID: "b", Name: syncfixture.RemoteTwinPath, ItemType: syncdomain.ItemTypeFile, IsDeleted: true},
		}, "t2", driveID))
		assert.Equal(t, syncfixture.RemoteTwinPath, readRemoteStateRow(t, mgr, "a").Path)
		assert.Empty(t, twinIssuePaths(t, mgr))
	})

	for _, renamed := range []struct{ name, moved, stays string }{
		{name: "holder renamed away", moved: "a", stays: "b"},
		{name: "twin renamed away", moved: "b", stays: "a"},
	} {
		t.Run(renamed.name, func(t *testing.T) {
			t.Parallel()
			mgr := twins(t)
			require.NoError(t, commitObservation(t.Context(), mgr, []syncdomain.ObservedItem{
				{ItemID: renamed.moved, Name: "renamed.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h" + renamed.moved, Size: 1},
			}, "t2", driveID))
			assert.Equal(t, "renamed.txt", readRemoteStateRow(t, mgr, renamed.moved).Path)
			assert.Equal(t, syncfixture.RemoteTwinPath, readRemoteStateRow(t, mgr, renamed.stays).Path)
			assert.Empty(t, twinIssuePaths(t, mgr))
		})
	}
}

// Validates: R-2.17.2
//
// A new item at the path another one is recorded at tells that the other is
// gone, unless the window reports where it, or a folder above it, went.
func TestCommitObservationWindow_MissesADeleteWhenAnItemIsAtAnUnreportedOnesPath(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)
	file := func(id, parent, at string) syncdomain.ObservedItem {
		return syncdomain.ObservedItem{ItemID: id, ParentID: parent, Name: at, ItemType: syncdomain.ItemTypeFile, Hash: "h-" + id, Size: 1}
	}
	folder := func(id, at string) syncdomain.ObservedItem {
		return syncdomain.ObservedItem{ItemID: id, ParentID: "", Name: at, ItemType: syncdomain.ItemTypeFolder}
	}
	deleted := func(item syncdomain.ObservedItem) syncdomain.ObservedItem {
		item.IsDeleted = true
		return item
	}
	created := file("new", "docs", "a.txt")

	for name, tc := range map[string]struct {
		window []syncdomain.ObservedItem
		want   bool
	}{
		"the window is silent about the recorded item": {window: []syncdomain.ObservedItem{created}, want: true},
		"both are reported":                            {window: []syncdomain.ObservedItem{file("a", "docs", "a.txt"), created}},
		"the recorded item moved away":                 {window: []syncdomain.ObservedItem{created, file("a", "", "b.txt")}},
		"the recorded item is reported deleted":        {window: []syncdomain.ObservedItem{deleted(file("a", "docs", "a.txt")), created}},
		"its folder moved away with it": {window: []syncdomain.ObservedItem{
			folder("docs", "old"), folder("docs-2", "docs"), file("new", "docs-2", "a.txt"),
		}},
		"the item at its path is a deleted one": {window: []syncdomain.ObservedItem{deleted(created)}},
		"a path nothing holds":                  {window: []syncdomain.ObservedItem{file("new", "docs", "b.txt")}},
		"nothing changed":                       {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			mgr := newTestStore(t)
			require.NoError(t, commitObservation(t.Context(), mgr, []syncdomain.ObservedItem{folder("docs", "docs"), file("a", "docs", "a.txt")}, "t1", driveID))
			// The same window again answers the same: a pass that failed after
			// the commit reads it once more.
			for range 2 {
				did, err := mgr.CommitObservationWindow(t.Context(), &ObservationWindow{
					Items: slices.Clone(tc.window), Cursor: "t2", DriveID: driveID,
				})
				require.NoError(t, err)
				assert.Equal(t, tc.want, did.MissingDelete)
			}
		})
	}
}
