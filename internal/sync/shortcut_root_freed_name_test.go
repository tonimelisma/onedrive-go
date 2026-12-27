package sync

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// A shared folder takes the name of one removed from OneDrive in the same
// change. It waits, with its own local folder, until the removed one's last
// changes have synced and its local copy is gone, and then has that name here:
// one local copy, in one place, and nothing more to wait for.
//
// Validates: R-2.4.19
func TestEngine_ASharedFolderTakesTheNameOfOneRemovedInTheSameChange(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		later   func(t *testing.T, eng *testEngine) // on OneDrive, before the removed one is done
		wantDir string
	}{
		{name: "renamed once", later: func(*testing.T, *testEngine) {}, wantDir: "Alpha"},
		{name: "renamed again before its turn", later: func(t *testing.T, eng *testEngine) {
			t.Helper()
			renameSharedFoldersOnline(t, eng, [2]string{"b", "Gamma"})
		}, wantDir: "Gamma"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
			own := bindTwoSharedFolders(t, eng, syncRoot)
			applySharedFolderChange(t, eng, "a", [2]string{"b", "Alpha"})
			placeSharedFolders(t, eng)
			assertEachSharedFolderIsItsOwn(t, eng, syncRoot, own, 0)
			tc.later(t, eng)
			placeSharedFolders(t, eng)
			assertEachSharedFolderIsItsOwn(t, eng, syncRoot, own, 1)

			finishRemovedSharedFolder(t, eng, syncRoot, "Alpha", "a")

			root := sharedFolderRecord(t, eng, "b")
			assert.Equal(t, syncshortcut.ShortcutRootStateActive, root.State)
			assert.Equal(t, tc.wantDir, root.LocalPath)
			assert.FileExists(t, filepath.Join(syncRoot, tc.wantDir, "of-b"))
			assert.Equal(t, []string{tc.wantDir}, syncfixture.LocalNames(t, syncRoot))
		})
	}
}

// A shared folder new under the name of one just removed waits its turn the
// same way, and is forgotten when it is removed before that comes.
//
// Validates: R-2.4.19
func TestEngine_ANewSharedFolderWaitsForTheRemovedOneOfItsName(t *testing.T) {
	t.Parallel()

	for _, removedFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "it stays", true: "it is removed before its turn"}[removedFirst], func(t *testing.T) {
			t.Parallel()

			eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
			bindTwoSharedFolders(t, eng, syncRoot)
			applySharedFolderChange(t, eng, "a", [2]string{"new", "Alpha"})
			placeSharedFolders(t, eng)
			work, err := eng.store.ShortcutChildWorkSnapshot(t.Context(), syncfixture.ShortcutNamespaceTestID, syncRoot, eng.contentFilter)
			require.NoError(t, err)
			assert.Len(t, work.RunCommands, 2, "the removed one's last sync and the other shared folder, not the new one")
			assert.Equal(t, syncshortcut.WaitsForOtherSharedFolder, sharedFolderRecord(t, eng, "new").StateDetail)
			if removedFirst {
				applySharedFolderChange(t, eng, "new")
				placeSharedFolders(t, eng)
			}

			finishRemovedSharedFolder(t, eng, syncRoot, "Alpha", "a")

			if removedFirst {
				assert.Equal(t, []string{"Beta"}, syncfixture.LocalNames(t, syncRoot), "no local folder is made for it")

				return
			}
			assert.Equal(t, syncshortcut.ShortcutRootStateActive, sharedFolderRecord(t, eng, "new").State)
			assert.Equal(t, []string{"Alpha", "Beta"}, syncfixture.LocalNames(t, syncRoot))
			assert.Empty(t, syncfixture.LocalNames(t, filepath.Join(syncRoot, "Alpha")))
		})
	}
}

// applySharedFolderChange applies one change of OneDrive that removes the
// shortcut removed and gives the others their names, each a binding and a name.
func applySharedFolderChange(t *testing.T, eng *testEngine, removed string, names ...[2]string) {
	t.Helper()

	batch := syncshortcut.ShortcutTopologyBatch{
		NamespaceID: syncfixture.ShortcutNamespaceTestID,
		Kind:        syncshortcut.ShortcutTopologyObservationIncremental,
		Deletes:     []syncshortcut.ShortcutBindingDelete{{BindingItemID: removed}},
	}
	for _, named := range names {
		batch.Upserts = append(batch.Upserts, sharedFolderNamed(named[0], named[1]))
	}
	_, err := eng.store.ApplyShortcutTopology(t.Context(), &batch)
	require.NoError(t, err)
}

// finishRemovedSharedFolder is the end of a removed shared folder's last sync:
// its engine has released what name held, and says so.
func finishRemovedSharedFolder(t *testing.T, eng *testEngine, syncRoot, name, binding string) {
	t.Helper()

	require.NoError(t, os.Remove(filepath.Join(syncRoot, name, "of-"+binding)))
	_, err := acknowledgeFinalSync(t, eng, binding)
	require.NoError(t, err)
}

// A shortcut removed from OneDrive while the folder at its path is not its own
// has nothing to sync there. Run on that folder, its last sync would upload
// what is in it to the people of the shared folder and then delete it here.
//
// Validates: R-2.4.23
func TestEngine_ARemovedShortcutNeverSyncsTheFolderInItsWay(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
	mine := filepath.Join(syncRoot, "docs", "mine.txt")
	require.NoError(t, os.Mkdir(filepath.Dir(mine), 0o700))
	require.NoError(t, os.WriteFile(mine, []byte("mine\n"), 0o600))
	bindSyncFolder(t, eng)
	applySharedFolderChange(t, eng, "", [2]string{"new", "docs"})
	placeSharedFolders(t, eng)
	waiting := onlyShortcutRoot(t, eng)
	require.Equal(t, syncshortcut.ShortcutRootStateWaiting, waiting.State)
	assert.Equal(t, syncshortcut.WaitsForContent("docs", "docs/mine.txt"), waiting.StateDetail)

	applySharedFolderChange(t, eng, "new")
	for range 2 { // before and after the local folders were looked at
		work, err := eng.store.ShortcutChildWorkSnapshot(t.Context(), syncfixture.ShortcutNamespaceTestID, syncRoot, eng.contentFilter)
		require.NoError(t, err)
		assert.Empty(t, work.RunCommands, "no last sync runs on the user's folder")
		assert.Len(t, work.CleanupCommands, 1)
		placeSharedFolders(t, eng)
	}
	assert.FileExists(t, mine)
}

// A shared folder removed before its local folder followed its last rename
// syncs its last changes where that folder still is. Forgotten there, it would
// be uploaded as the user's own.
//
// Validates: R-2.4.19
func TestEngine_AFolderRemovedWhileItWaitsForItsNameDrainsWhereItIs(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
	own := bindTwoSharedFolders(t, eng, syncRoot)
	applySharedFolderChange(t, eng, "a", [2]string{"b", "Alpha"})
	placeSharedFolders(t, eng)
	applySharedFolderChange(t, eng, "b")
	placeSharedFolders(t, eng)

	root := sharedFolderRecord(t, eng, "b")
	assert.Equal(t, syncshortcut.ShortcutRootStateRemovedFinalDrain, root.State)
	assert.Equal(t, "Beta", root.LocalPath)
	assertEachSharedFolderIsItsOwn(t, eng, syncRoot, own, 2)

	finishRemovedSharedFolder(t, eng, syncRoot, "Alpha", "a")
	assert.FileExists(t, filepath.Join(syncRoot, "Beta", "of-b"))
	finishRemovedSharedFolder(t, eng, syncRoot, "Beta", "b")
	assert.Empty(t, syncfixture.LocalNames(t, syncRoot))
}

// OneDrive renames a folder of the user's and gives its name to a shared folder
// in one change. The user's folder leaves first, by the drive's own sync, and
// the shared folder's local folder then takes the name: until it does, nothing
// of either reaches the other, and no copy stays behind.
//
// Validates: R-2.4.23
func TestEngine_ASharedFolderTakesTheNameOfTheUsersOwnFolder(t *testing.T) {
	t.Parallel()

	eng, syncRoot, _ := sharedFolderWaitingForTheUsersOwn(t)

	root := sharedFolderRecord(t, eng, "a")
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, root.State, "it syncs where it is")
	assert.Equal(t, syncshortcut.WaitsForOwnItem, root.StateDetail)
	protected := eng.protectedRoots.current()
	_, _, kept := syncshortcut.ProtectedRootPathReservation("Alpha", protected)
	assert.True(t, kept, "the drive never syncs the shared folder's files as its own")
	_, _, kept = syncshortcut.ProtectedRootPathReservation("docs", protected)
	assert.False(t, kept, "the drive's sync takes the user's folder away")

	require.NoError(t, os.Rename(filepath.Join(syncRoot, "docs"), filepath.Join(syncRoot, "docs-old")))
	placeSharedFolders(t, eng)

	assert.Equal(t, syncshortcut.ShortcutRootStateActive, sharedFolderRecord(t, eng, "a").State)
	assert.FileExists(t, filepath.Join(syncRoot, "docs", "of-a"))
	assert.Equal(t, []string{"Beta", "docs", "docs-old"}, syncfixture.LocalNames(t, syncRoot))
}

// A watch gives the shared folder its name as soon as its own work took the
// user's folder away, not at the next full check.
//
// Validates: R-2.4.23
//
//stress:repeat
func TestLoop_ASharedFolderTakesTheNameOnceTheUsersFolderLeft(t *testing.T) {
	t.Parallel()

	eng, syncRoot, published := sharedFolderWaitingForTheUsersOwn(t)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "docs"), filepath.Join(syncRoot, "docs-old")))
	*published = syncshortcut.ShortcutChildWorkSnapshot{}

	require.NoError(t, rt.finishSettledPlan(t.Context()))

	assert.FileExists(t, filepath.Join(syncRoot, "docs", "of-a"))
	roots := make([]string, 0, 2)
	for i := range published.RunCommands {
		roots = append(roots, published.RunCommands[i].Engine.LocalRoot)
	}
	assert.Contains(t, roots, filepath.Join(syncRoot, "docs"), "its sync starts there")
}

// Where a listing or a watch's own scan shows a shared folder at the name of an item of
// the user's, nothing is decided about that item yet. Nothing moves, nothing is said of
// it, and the next plan is asked for.
//
// Validates: R-2.4.19, R-2.4.23, R-2.8.21
func TestLoop_ASharedFolderAtTheNameOfTheUsersFolderWaitsForThePlan(t *testing.T) {
	t.Parallel()

	for name, see := range map[string]func(t *testing.T, eng *testEngine, rt *engineFlow, at func(string) string){
		"a listing": func(t *testing.T, eng *testEngine, rt *engineFlow, _ func(string) string) {
			t.Helper()
			batch := buildPrimaryWatchBatch(nil, "cursor")
			batch.ShortcutTopology = syncshortcut.ShortcutTopologyBatch{
				NamespaceID: eng.shortcutNamespaceID, Kind: syncshortcut.ShortcutTopologyObservationIncremental,
				Upserts: []syncshortcut.ShortcutBindingUpsert{sharedFolderNamed("a", "docs")},
			}
			require.NoError(t, rt.applyPoll(t.Context(), &batch))
			assert.NotNil(t, rt.resources.dirtyBuf.FlushImmediate(), "a plan is asked for")
		},
		"a scan": func(t *testing.T, eng *testEngine, rt *engineFlow, at func(string) string) {
			t.Helper()
			bl, err := eng.store.Load(t.Context())
			require.NoError(t, err)
			_, _, err = rt.scanAndCommitLocal(t.Context(), bl) // the rows are not what changes
			require.NoError(t, err)
			require.NoError(t, os.RemoveAll(at("docs")))
			rows, err := eng.store.ListLocalState(t.Context())
			require.NoError(t, err)
			require.NoError(t, eng.store.ReplaceLocalStateForTest(t.Context(),
				slices.DeleteFunc(rows, func(row syncdomain.LocalStateRow) bool { return row.Path == "docs" })))
			require.NoError(t, os.Rename(at("Alpha"), at("docs")))
			seen, err := rt.observeLocalCurrentState(t.Context(), bl, true)
			require.NoError(t, err)
			ask, err := rt.applyLocalSnapshot(t.Context(), &syncobserve.LocalObservation{Rows: seen.Rows, SharedFolders: seen.SharedFolders})
			require.NoError(t, err)
			assert.True(t, ask, "a plan is asked for")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
			bindTwoSharedFolders(t, eng, syncRoot)
			at := func(name string) string { return filepath.Join(syncRoot, name) }
			require.NoError(t, os.Mkdir(at("docs"), 0o700))
			ownSyncedFolder(t, eng, "docs", "docs", "docs")
			setupWatchEngine(t, eng)
			rt := testEngineFlow(t, eng)
			rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)

			see(t, eng, rt, at)

			record := sharedFolderRecord(t, eng, "a")
			assert.Empty(t, record.StateDetail)
			assert.FileExists(t, at(record.LocalPath+"/of-a"))
			assert.False(t, record.SetAside())
			assert.Contains(t, []string{"Alpha", "docs"}, record.Online.Name)
		})
	}
}

// A listing that has a shortcut, and says nothing new of it, asks for no plan.
//
// Validates: R-2.4.23, R-2.8.21
func TestLoop_AListingWithAShortcutAsItWasAsksForNoPlan(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
	bindTwoSharedFolders(t, eng, syncRoot)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)
	batch := buildPrimaryWatchBatch(nil, "cursor")
	batch.ShortcutTopology = syncshortcut.ShortcutTopologyBatch{
		NamespaceID: eng.shortcutNamespaceID, Kind: syncshortcut.ShortcutTopologyObservationIncremental,
		Upserts: []syncshortcut.ShortcutBindingUpsert{sharedFolderNamed("a", "Alpha")},
	}

	require.NoError(t, rt.applyPoll(t.Context(), &batch))

	assert.Nil(t, rt.resources.dirtyBuf.FlushImmediate(), "nothing is new, so nothing is planned")
}

// sharedFolderWaitingForTheUsersOwn is a drive with the shared folders of
// bindTwoSharedFolders whose a OneDrive has renamed to docs, the name the
// user's own folder had until then, reconciled once.
func sharedFolderWaitingForTheUsersOwn(t *testing.T) (*testEngine, string, *syncshortcut.ShortcutChildWorkSnapshot) {
	t.Helper()

	eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
	published := &syncshortcut.ShortcutChildWorkSnapshot{}
	eng.shortcutChildWorkSink = func(snapshot syncshortcut.ShortcutChildWorkSnapshot) {
		*published = snapshot
	}
	bindTwoSharedFolders(t, eng, syncRoot)
	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "docs"), 0o700))
	ownSyncedFolder(t, eng, "docs", "docs", "docs-old")
	bindSyncFolder(t, eng)
	renameSharedFoldersOnline(t, eng, [2]string{"a", "docs"})
	placeSharedFolders(t, eng)

	return eng, syncRoot, published
}
