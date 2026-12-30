package sync

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Validates: R-2.4.3, R-2.4.8
func TestEngine_AFinishedFinalSyncRemovesTheEmptiedFolder(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
	// The child's final drain released the tree, so the root is empty.
	haveSharedFolder(t, eng, syncRoot, "Docs", syncshortcut.ShortcutRootStateRemovedFinalDrain)

	snapshot, err := acknowledgeFinalSync(t, eng, "binding-1")
	require.NoError(t, err)

	assert.Empty(t, snapshot.RunCommands)
	require.Len(t, snapshot.CleanupCommands, 1)
	assert.NoDirExists(t, filepath.Join(syncRoot, "Docs"))
	root := onlyShortcutRoot(t, eng)
	assert.Equal(t, config.ChildMountID("personal:owner-example-com", root.ID()), snapshot.CleanupCommands[0].ChildMountID)
	assert.Equal(t, syncshortcut.ShortcutRootStateRemovedChildCleanupPending, root.State)
	assert.Empty(t, root.LocalPath, "its name is free")
}

// Validates: R-2.4.8
//
// The parent never walks a removed shared folder's tree. A root that still
// holds something when the child acknowledges its drain (it arrived after the
// child's release) stays as it is, and the binding goes back to the final
// drain, so the child runs again and releases or reports what is there: a
// file, or a symbolic link, which the child names and does not sync.
func TestEngine_AcknowledgeChildFinalDrainSendsANonEmptyRootBackToTheFinalDrain(t *testing.T) {
	t.Parallel()

	for name, arrives := range map[string]func(t *testing.T, folder string){
		"a file": func(*testing.T, string) {},
		"a file and a link": func(t *testing.T, folder string) {
			t.Helper()
			require.NoError(t, os.Symlink("nowhere", filepath.Join(folder, "a-link")))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testNonEmptyRootGoesBackToTheFinalDrain(t, arrives)
		})
	}
}

func testNonEmptyRootGoesBackToTheFinalDrain(t *testing.T, arrives func(t *testing.T, folder string)) {
	t.Helper()

	eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
	haveSharedFolder(t, eng, syncRoot, "Docs", syncshortcut.ShortcutRootStateRemovedFinalDrain)
	late := filepath.Join(syncRoot, "Docs", "sub", "arrived-late.txt")
	require.NoError(t, os.Mkdir(filepath.Dir(late), 0o700))
	require.NoError(t, os.WriteFile(late, []byte("mine"), 0o600))
	arrives(t, filepath.Join(syncRoot, "Docs"))

	snapshot, err := acknowledgeFinalSync(t, eng, "binding-1")

	require.NoError(t, err, "a root that is not empty is not a failed release")
	assert.FileExists(t, late, "nothing under the root is touched")
	assert.Empty(t, snapshot.CleanupCommands, "the child's state is not purged")
	require.Len(t, snapshot.RunCommands, 1, "the final drain runs again")
	assert.Equal(t, syncshortcut.ShortcutChildRunModeFinalDrain, snapshot.RunCommands[0].Mode)
	root := onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.ShortcutRootStateRemovedFinalDrain, root.State)
	assert.Equal(t, "Docs", root.LocalPath)

	assert.False(t, placeSharedFolders(t, eng), "nothing changed, so the next pass leaves the record alone")
	assert.FileExists(t, late)
}

// Validates: R-2.4.8
func TestEngine_AFolderDeletedHereDuringItsFinalSyncIsCleanedUp(t *testing.T) {
	t.Parallel()

	asked := &sharedFolderClient{}
	eng, syncRoot := newSharedFolderEngine(t, asked.client(t))
	haveSharedFolder(t, eng, syncRoot, "Docs", syncshortcut.ShortcutRootStateRemovedFinalDrain)
	require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "Docs")))

	assert.True(t, placeSharedFolders(t, eng))

	assert.Empty(t, asked.deleted, "a manual discard deletes nothing on OneDrive")
	assertSharedFolderAwaitsCleanup(t, eng)
}

// A removed shared folder's folder that cannot be removed blocks its cleanup:
// that is said once, tried again by every pass and no failure of the pass.
//
// Validates: R-2.4.8
func TestEngine_AFolderThatCannotBeRemovedIsSaidOnceAndTriedAgain(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("needs a user permissions apply to")
	}

	eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
	var logBuf bytes.Buffer
	eng.logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	haveSharedFolder(t, eng, syncRoot, "Docs", syncshortcut.ShortcutRootStateRemovedFinalDrain)
	require.NoError(t, os.Chmod(syncRoot, 0o500))                      //nolint:gosec // a folder nothing can be removed from
	t.Cleanup(func() { assert.NoError(t, os.Chmod(syncRoot, 0o700)) }) //nolint:gosec // as it was

	_, err := acknowledgeFinalSync(t, eng, "binding-1")

	require.Error(t, err, "the orchestrator is told")
	root := onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.ShortcutRootStateRemovedReleasePending, root.State)
	assert.Equal(t, syncshortcut.WaitsForRemoveFolder, root.StateDetail)
	for range 3 {
		changed, placeErr := eng.shortcutRoots().place(t.Context(), placementScan{})
		require.NoError(t, placeErr, "a blocked cleanup is durable state, not a pass failure")
		assert.False(t, changed.changed)
	}
	assert.Equal(t, 1, strings.Count(logBuf.String(), "level=WARN"), "only the change warns")
	assert.Contains(t, logBuf.String(), "Could not remove the local copy of removed shared folder Docs")

	require.NoError(t, os.Chmod(syncRoot, 0o700)) //nolint:gosec // as it was
	assert.True(t, placeSharedFolders(t, eng))
	assertSharedFolderAwaitsCleanup(t, eng)
	assert.NoDirExists(t, filepath.Join(syncRoot, "Docs"))
}

// Something else at a removed shared folder's place may be a copy of it: it is
// kept, not uploaded as the user's own, and the cleanup waits, saying why,
// until it is moved away.
//
// Validates: R-2.4.8, R-2.4.22
func TestEngine_ARemovedSharedFolderWaitsForWhatIsAtItsPlace(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
	haveSharedFolder(t, eng, syncRoot, "Docs", syncshortcut.ShortcutRootStateRemovedReleasePending)
	docs := filepath.Join(syncRoot, "Docs")
	require.NoError(t, os.Remove(docs))
	require.NoError(t, os.WriteFile(docs, []byte("the user's file"), 0o600))

	assert.True(t, placeSharedFolders(t, eng))
	assert.False(t, placeSharedFolders(t, eng))

	root := onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.ShortcutRootStateRemovedReleasePending, root.State)
	assert.Equal(t, syncshortcut.FolderReplaced.Sentence("Docs", true), root.StateDetail)
	assert.FileExists(t, docs)

	require.NoError(t, os.Rename(docs, filepath.Join(syncRoot, "mine")))
	assert.True(t, placeSharedFolders(t, eng))
	assertSharedFolderAwaitsCleanup(t, eng)
}

// Validates: R-2.4.8
func TestEngine_ASharedFolderDeletedHereLosesItsShortcutOnly(t *testing.T) {
	t.Parallel()

	asked := &sharedFolderClient{}
	eng, syncRoot := newSharedFolderEngine(t, asked.client(t))
	haveSharedFolder(t, eng, syncRoot, "Docs", syncshortcut.ShortcutRootStateActive)
	require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "Docs")))

	assert.True(t, placeSharedFolders(t, eng))

	assert.Equal(t, []string{"binding-1"}, asked.deleted)
	assertSharedFolderAwaitsCleanup(t, eng)
}

// What OneDrive calls a shortcut bears the ID of the folder it leads to: a delete of it
// would delete the friend's folder, so there is none.
//
// Validates: R-2.4.8
func TestEngine_ASharedFolderItselfIsNeverDeletedForItsShortcut(t *testing.T) {
	t.Parallel()

	asked := &sharedFolderClient{}
	eng, syncRoot := newSharedFolderEngine(t, asked.client(t))
	record := haveSharedFolder(t, eng, syncRoot, "Docs", syncshortcut.ShortcutRootStateActive)
	record.RemoteItemID = record.BindingItemID
	recordSharedFolders(t, eng, record)
	require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "Docs")))

	assert.True(t, placeSharedFolders(t, eng))

	assert.Empty(t, asked.deleted)
	root := onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.ShortcutRootStateWaiting, root.State)
	assert.Equal(t, syncshortcut.WaitsForRemoveShortcut, root.StateDetail)
}

// A change list with nothing of the shortcut in it, and a folder renamed here:
// its shortcut follows, and its sync goes on where it is now.
//
// Validates: R-2.4.8, R-2.4.19
func TestRunOnce_AShortcutFollowsItsFolderRenamedHere(t *testing.T) {
	t.Parallel()

	asked := &sharedFolderClient{}
	client := asked.client(t)
	client.DeltaFn = func(context.Context, driveid.ID, string) (*graph.DeltaPage, error) {
		return syncfixture.DeltaPageWithItems([]graph.Item{
			{ID: "root", IsRoot: true, DriveID: testThrottleDriveID()},
		}, "cursor"), nil
	}
	client.GetItemFn = func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
		return &graph.Item{ID: itemID, Name: "Docs", RemoteDriveID: "drive-binding-1", RemoteItemID: "target-binding-1"}, nil
	}
	eng, syncRoot := newSharedFolderEngine(t, client)
	haveSharedFolder(t, eng, syncRoot, "Docs", syncshortcut.ShortcutRootStateActive)
	var published syncshortcut.ShortcutChildWorkSnapshot
	eng.shortcutChildWorkSink = func(publication syncshortcut.ShortcutChildWorkSnapshot) {
		published = publication
	}
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "Docs"), filepath.Join(syncRoot, "Renamed")))

	runScenarioPass(t, eng)

	assert.Equal(t, []shortcutMove{{itemID: "binding-1", name: "Renamed"}}, asked.moved, "renamed where it is")
	require.Len(t, published.RunCommands, 1)
	assert.Equal(t, filepath.Join(syncRoot, "Renamed"), published.RunCommands[0].Engine.LocalRoot)
	root := onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.Place{Name: "Renamed"}, root.Online)
	assert.Equal(t, root.Online, root.Agreed)
	assert.Equal(t, "Renamed", root.LocalPath)
}

// Validates: R-2.4.8
func TestEngine_AFolderFollowsItsShortcutRenamedOnOneDrive(t *testing.T) {
	t.Parallel()

	asked := &sharedFolderClient{}
	eng, syncRoot := newSharedFolderEngine(t, asked.client(t))
	record := haveSharedFolder(t, eng, syncRoot, "Old", syncshortcut.ShortcutRootStateActive)
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "Old", "draft.txt"), []byte("content"), 0o600))
	record.Online = syncshortcut.Place{Name: "New"}
	recordSharedFolders(t, eng, record)

	assert.True(t, placeSharedFolders(t, eng))

	assert.Empty(t, asked.moved)
	assert.NoDirExists(t, filepath.Join(syncRoot, "Old"))
	assert.FileExists(t, filepath.Join(syncRoot, "New", "draft.txt"))
	root := onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, root.State)
	assert.Equal(t, "New", root.LocalPath)
	assert.Equal(t, record.LocalRootIdentity, root.LocalRootIdentity)
}

// A shared folder's folder sits in the drive's sync tree, a folder like any
// other sync creates: asked for 0777 and given the umask, not 0700 whatever the
// umask. One that already exists keeps its mode.
//
// Validates: R-5.10.2, R-2.4.8
func TestEngine_ShortcutRootFoldersFollowTheUmask(t *testing.T) {
	t.Parallel()
	if !synctest.RunUnderUmask(t, synctest.GroupWritableUmask) {
		return
	}

	eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
	record := haveSharedFolder(t, eng, syncRoot, "Old", syncshortcut.ShortcutRootStateActive)
	record.Online = syncshortcut.Place{Name: "Moved"}
	recordSharedFolders(t, eng, record, sharedFolderAt("made", "Made", nil))

	placeSharedFolders(t, eng)

	for name, want := range map[string]os.FileMode{"Made": 0o775, "Moved": 0o700} {
		info, err := os.Stat(filepath.Join(syncRoot, name))
		require.NoError(t, err)
		assert.Equal(t, want, info.Mode().Perm(), name)
	}
}

// A stop between the last sync's acknowledgement and the folder's removal is
// finished by the next pass, and a shared folder new at that name then has it.
//
// Validates: R-2.4.8
func TestEngine_AReleaseIsFinishedNextTimeAndFreesTheName(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
	removed := haveSharedFolder(t, eng, syncRoot, "Docs", syncshortcut.ShortcutRootStateRemovedReleasePending)
	recordSharedFolders(t, eng, removed, sharedFolderAt("new", "Docs", nil))

	assert.True(t, placeSharedFolders(t, eng))

	assert.Empty(t, syncfixture.LocalNames(t, filepath.Join(syncRoot, "Docs")))
	assert.Equal(t, syncshortcut.ShortcutRootStateRemovedChildCleanupPending, sharedFolderRecord(t, eng, "binding-1").State)
	taken := sharedFolderRecord(t, eng, "new")
	assert.Equal(t, syncshortcut.ShortcutRootStateActive, taken.State)
	require.NotNil(t, taken.LocalRootIdentity)
	assert.False(t, synctree.SameRoot(*removed.LocalRootIdentity, *taken.LocalRootIdentity), "it has a folder of its own")
}

// excludedShortcutName is the name of the shortcut the filter tests exclude or
// keep.
const excludedShortcutName = "Docs"

// shortcutFilterCase is a content filter and whether it excludes the shortcut.
type shortcutFilterCase struct {
	name     string
	filter   syncdomain.ContentFilterConfig
	excluded bool
}

func shortcutFilterCases() []shortcutFilterCase {
	return []shortcutFilterCase{
		{name: "ignored_dirs names the shortcut", filter: syncdomain.ContentFilterConfig{IgnoredDirs: []string{excludedShortcutName}}, excluded: true},
		{name: "ignored_paths names the shortcut", filter: syncdomain.ContentFilterConfig{IgnoredPaths: []string{excludedShortcutName}}, excluded: true},
		{name: "included_dirs leaves the shortcut out", filter: syncdomain.ContentFilterConfig{IncludedDirs: []string{"Work"}}, excluded: true},
		{name: "a filter that hides nothing here", filter: syncdomain.ContentFilterConfig{IgnoredDirs: []string{"Other"}}},
	}
}

// A shortcut whose path the user's filters exclude is not touched: a pass of
// the parent's local lifecycle makes no folder for it and leaves a folder
// already there as it is, the child work the parent publishes has no run
// command for it, and a materialized root whose folder is gone is not read as
// the user deleting it. A filter that hides nothing gets the folder
// and the run command.
//
// Validates: R-2.4.18, R-2.4.8
func TestEngine_ShortcutTheFiltersExcludeLeavesNoFolderAndNoWork(t *testing.T) {
	t.Parallel()

	for _, tc := range shortcutFilterCases() {
		t.Run(tc.name+": a new shortcut", func(t *testing.T) {
			t.Parallel()

			eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
			eng.contentFilter = tc.filter
			var published []syncshortcut.ShortcutChildWorkSnapshot
			eng.shortcutChildWorkSink = func(snapshot syncshortcut.ShortcutChildWorkSnapshot) {
				published = append(published, snapshot)
			}
			recordSharedFolders(t, eng, sharedFolderAt("binding-1", excludedShortcutName, nil))

			placeSharedFolders(t, eng)
			require.NoError(t, eng.shortcutRoots().acknowledgeChildArtifactCleanup(t.Context(), syncshortcut.ShortcutChildArtifactCleanupAck{}))

			require.NotEmpty(t, published)
			roots, err := eng.store.ListShortcutRoots(t.Context())
			require.NoError(t, err)
			require.Len(t, roots, 1)
			if tc.excluded {
				assert.NoDirExists(t, filepath.Join(syncRoot, "Docs"), "no folder is made under an excluded path")
				assert.Empty(t, published[len(published)-1].RunCommands, "an excluded shortcut has no child run")
				assert.Nil(t, roots[0].LocalRootIdentity, "the record is left as it was")
				return
			}
			assert.DirExists(t, filepath.Join(syncRoot, "Docs"))
			require.Len(t, published[len(published)-1].RunCommands, 1)
			assert.NotNil(t, roots[0].LocalRootIdentity)
		})
	}
}

// Validates: R-2.4.18
func TestEngine_ShortcutTheFiltersExcludeLeavesAFolderAlreadyThereAlone(t *testing.T) {
	t.Parallel()

	for _, tc := range shortcutFilterCases() {
		if !tc.excluded {
			continue
		}
		t.Run(tc.name+": a folder already there", func(t *testing.T) {
			t.Parallel()

			eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
			eng.contentFilter = tc.filter
			kept := filepath.Join(syncRoot, "Docs", "notes.txt")
			require.NoError(t, os.MkdirAll(filepath.Dir(kept), 0o700))
			require.NoError(t, os.WriteFile(kept, []byte("the user's own"), 0o600))
			recordSharedFolders(t, eng, sharedFolderAt("binding-1", excludedShortcutName, nil))

			placeSharedFolders(t, eng)
			root := onlyShortcutRoot(t, eng)
			assert.Nil(t, root.LocalRootIdentity)
			assert.Equal(t, syncshortcut.WaitsForExcluded(excludedShortcutName), root.StateDetail)
			content, err := os.ReadFile(kept) //nolint:gosec // the test reads the folder it made
			require.NoError(t, err)
			assert.Equal(t, "the user's own", string(content))
		})
	}
}

// A removed shortcut whose path the user's filters exclude has no child run
// to drain it, so it does not wait for that drain for ever: the parent's local
// lifecycle hands its sync data to the child cleanup and leaves its folder,
// and what the user keeps there, exactly as it is.
//
// Validates: R-2.4.18
func TestEngine_ARemovedShortcutTheFiltersExcludeDoesNotWaitForADrainForEver(t *testing.T) {
	t.Parallel()

	for _, tc := range shortcutFilterCases() {
		if !tc.excluded {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{})
			eng.contentFilter = tc.filter
			kept := filepath.Join(syncRoot, "Docs", "notes.txt")
			require.NoError(t, os.MkdirAll(filepath.Dir(kept), 0o700))
			require.NoError(t, os.WriteFile(kept, []byte("the user's own"), 0o600))
			identity, err := eng.syncTree.FolderIdentity("Docs")
			require.NoError(t, err)
			removed := sharedFolderAt("binding-1", excludedShortcutName, &identity)
			removed.State = syncshortcut.ShortcutRootStateRemovedFinalDrain
			recordSharedFolders(t, eng, removed)

			assert.True(t, placeSharedFolders(t, eng))
			roots, err := eng.store.ListShortcutRoots(t.Context())
			require.NoError(t, err)
			require.Len(t, roots, 1)
			assert.Equal(t, syncshortcut.ShortcutRootStateRemovedReleasePending, roots[0].State,
				"the drain no child run would ever acknowledge is skipped")
			content, err := os.ReadFile(kept) //nolint:gosec // the test reads the folder it made
			require.NoError(t, err)
			assert.Equal(t, "the user's own", string(content), "the excluded folder is left as it is")
		})
	}
}

// Validates: R-2.4.18, R-2.4.8
func TestEngine_ShortcutTheFiltersExcludeIsNotReadAsItsFolderDeleted(t *testing.T) {
	t.Parallel()

	for _, tc := range shortcutFilterCases() {
		if !tc.excluded {
			continue
		}
		t.Run(tc.name+": a materialized folder that is gone", func(t *testing.T) {
			t.Parallel()

			var deletedItems []string
			mock := &syncfixture.EngineMockClient{
				DeleteItemFn: func(_ context.Context, _ driveid.ID, itemID string) error {
					deletedItems = append(deletedItems, itemID)
					return nil
				},
			}
			eng, syncRoot := newSharedFolderEngine(t, mock)
			eng.contentFilter = tc.filter
			gone := filepath.Join(syncRoot, "Docs")
			require.NoError(t, os.MkdirAll(gone, 0o700))
			identity, err := eng.syncTree.FolderIdentity("Docs")
			require.NoError(t, err)
			require.NoError(t, os.Remove(gone))
			recordSharedFolders(t, eng, sharedFolderAt("binding-1", excludedShortcutName, &identity))

			placeSharedFolders(t, eng)

			assert.Empty(t, deletedItems, "the shortcut is not deleted on OneDrive")
			roots, err := eng.store.ListShortcutRoots(t.Context())
			require.NoError(t, err)
			require.Len(t, roots, 1)
			assert.Equal(t, syncshortcut.ShortcutRootStateWaiting, roots[0].State)
			assert.Equal(t, syncshortcut.WaitsForExcluded(excludedShortcutName), roots[0].StateDetail)
		})
	}
}

// assertSharedFolderAwaitsCleanup asserts that the one shared folder is gone
// here but for its sync data, which is published for cleanup and forgotten once
// that is done; its name is free.
func assertSharedFolderAwaitsCleanup(t *testing.T, eng *testEngine) {
	t.Helper()

	root := onlyShortcutRoot(t, eng)
	assert.Equal(t, syncshortcut.ShortcutRootStateRemovedChildCleanupPending, root.State)
	assert.Empty(t, root.LocalPath)
	assert.Nil(t, root.LocalRootIdentity)
	work, err := eng.shortcutRoots().publishChildWork(t.Context())
	require.NoError(t, err)
	assert.Empty(t, work.RunCommands)
	require.Len(t, work.CleanupCommands, 1)

	err = eng.AcknowledgeChildArtifactCleanup(t.Context(),
		syncshortcut.ShortcutChildArtifactCleanupAck{Ref: work.CleanupCommands[0].AckRef})
	require.NoError(t, err)
	left, err := eng.store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	assert.Empty(t, left)
}
