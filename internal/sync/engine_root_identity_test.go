package sync

import (
	"context"
	"os"
	"path/filepath"
	stdsync "sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// rootSafetyPaths is one drive's on-disk layout, kept stable across engine
// restarts so a test can change the sync folder between them the way an
// unmount, a wiped tmpfs or a re-pointed symlink would.
type rootSafetyPaths struct {
	dbPath   string
	dataDir  string
	syncRoot string
}

func newRootSafetyPaths(t *testing.T) rootSafetyPaths {
	t.Helper()

	tmpDir := t.TempDir()
	paths := rootSafetyPaths{
		dbPath:   filepath.Join(tmpDir, "state.db"),
		dataDir:  filepath.Join(tmpDir, "data"),
		syncRoot: filepath.Join(tmpDir, "sync"),
	}
	require.NoError(t, os.MkdirAll(paths.dataDir, 0o750))
	require.NoError(t, os.MkdirAll(paths.syncRoot, 0o750))

	return paths
}

// openRootSafetyEngine opens a primary engine over paths. It returns the
// construction error instead of failing, because refusing to start is the
// behavior several tests pin.
func openRootSafetyEngine(t *testing.T, paths rootSafetyPaths, mock *syncfixture.EngineMockClient) (*testEngine, error) {
	t.Helper()

	return openIssuedRootEngine(t, paths, mock, nil)
}

// openIssuedRootEngine opens the engine over paths for the folder issued, as a
// parent does for a shared folder's.
func openIssuedRootEngine(
	t *testing.T, paths rootSafetyPaths, mock *syncfixture.EngineMockClient, issued *synctree.RootIdentity,
) (*testEngine, error) {
	t.Helper()

	eng, err := openTestEngine(t, t.Context(), &engineInputs{
		EngineMountConfig: EngineMountConfig{
			DBPath:                   paths.dbPath,
			SyncRoot:                 paths.syncRoot,
			DataDir:                  paths.dataDir,
			DriveID:                  driveid.New(syncfixture.EngineTestDriveID),
			AccountEmail:             engineTestEmail,
			ExpectedSyncRootIdentity: issued,
		},
		Fetcher:         mock,
		DriveVerifier:   mock,
		SocketIOFetcher: mock,
		Items:           mock,
		Downloads:       mock,
		Uploads:         mock,
		FolderDelta:     mock,
		RecursiveLister: mock,
		PermChecker:     mock,
		Logger:          syncfixture.TestLogger(t),
		hooks:           engineHooks{store: syncstoretest.WithRawDB(t, syncstore.Hooks{})},
	})
	if err != nil {
		return nil, err
	}
	eng.hooks.assertInvariants = true

	return newFlowBackedTestEngine(eng), nil
}

func closeRootSafetyEngine(t *testing.T, eng *testEngine) {
	t.Helper()
	require.NoError(t, eng.Close(context.WithoutCancel(t.Context())))
}

func seedRootSafetyRemote(t *testing.T) *moveScenarioRemote {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "Docs")
	remote.addFile(t, "item-a", "item-docs", "a.txt", "alpha\n")
	remote.addFile(t, "item-b", "item-docs", "b.txt", "bravo\n")
	remote.addFile(t, "item-c", "root", "c.txt", "charlie\n")

	return remote
}

// Validates: R-6.2.12
func TestNewEngine_RecordsSyncRootIdentityWithFirstCommittedSnapshot(t *testing.T) {
	t.Parallel()

	paths := newRootSafetyPaths(t)
	remote := seedRootSafetyRemote(t)

	eng, err := openRootSafetyEngine(t, paths, remote.client(t))
	require.NoError(t, err)

	_, err = eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{DryRun: true})
	require.NoError(t, err)
	state, err := eng.store.ReadObservationState(t.Context())
	require.NoError(t, err)
	assert.Nil(t, state.SyncRootIdentity, "a dry run must not record the sync folder identity")
	here, err := eng.syncTree.RootIdentity()
	require.NoError(t, err)
	assert.Empty(t, here.Token, "nor mark the folder")

	runScenarioPass(t, eng)
	state, err = eng.store.ReadObservationState(t.Context())
	require.NoError(t, err)
	require.NotNil(t, state.SyncRootIdentity, "the first committed local snapshot records the sync folder identity")

	actual, err := syncfixture.MustOpenSyncTree(t, paths.syncRoot).RootIdentity()
	require.NoError(t, err)
	assert.Equal(t, actual, *state.SyncRootIdentity)
	closeRootSafetyEngine(t, eng)

	reopened, err := openRootSafetyEngine(t, paths, remote.client(t))
	require.NoError(t, err, "the same folder must still be accepted")
	closeRootSafetyEngine(t, reopened)
}

// Validates: R-6.2.2, R-6.2.12
func TestRunOnce_EmptiedMountPointPlansNoRemoteDeletes(t *testing.T) {
	t.Parallel()

	paths := newRootSafetyPaths(t)
	remote := seedRootSafetyRemote(t)

	eng, err := openRootSafetyEngine(t, paths, remote.client(t))
	require.NoError(t, err)
	runScenarioPass(t, eng)
	require.FileExists(t, filepath.Join(paths.syncRoot, "Docs", "a.txt"))
	closeRootSafetyEngine(t, eng)

	// The disk is unmounted: what is left at the sync path is the empty
	// mount-point directory, a different inode on a different filesystem.
	require.NoError(t, os.Rename(paths.syncRoot, paths.syncRoot+".mounted"))
	require.NoError(t, os.Mkdir(paths.syncRoot, 0o750))

	_, err = openRootSafetyEngine(t, paths, remote.client(t))
	require.Error(t, err)
	require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
	assert.Contains(t, err.Error(), "drive rebind-root", "the refusal names the explicit way out")
	assert.Empty(t, remote.deletes, "an unmounted sync folder must not delete anything online")
}

// Validates: R-6.2.12
func TestEngine_SymlinkedSyncDirRepointedIsRefused(t *testing.T) {
	t.Parallel()

	paths := newRootSafetyPaths(t)
	target := paths.syncRoot + ".target"
	require.NoError(t, os.Rename(paths.syncRoot, target))
	require.NoError(t, os.Symlink(target, paths.syncRoot))
	remote := seedRootSafetyRemote(t)

	eng, err := openRootSafetyEngine(t, paths, remote.client(t))
	require.NoError(t, err)
	// The temp dir may itself sit behind a symlink (/var -> /private/var on
	// macOS), and the engine resolves the whole path.
	resolvedTarget, err := filepath.EvalSymlinks(target)
	require.NoError(t, err)
	assert.Equal(t, resolvedTarget, eng.syncTree.Path(), "a symlinked sync folder is opened on its target, resolved once")
	runScenarioPass(t, eng)
	require.FileExists(t, filepath.Join(target, "c.txt"))
	closeRootSafetyEngine(t, eng)

	empty := paths.syncRoot + ".empty"
	require.NoError(t, os.Mkdir(empty, 0o750))
	require.NoError(t, os.Remove(paths.syncRoot))
	require.NoError(t, os.Symlink(empty, paths.syncRoot))

	_, err = openRootSafetyEngine(t, paths, remote.client(t))
	require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
	assert.Empty(t, remote.deletes)
}

// Validates: R-6.2.12
func TestRunOnce_SyncRootReplacedWhileEngineRunsIsRefused(t *testing.T) {
	t.Parallel()

	paths := newRootSafetyPaths(t)
	remote := seedRootSafetyRemote(t)

	eng, err := openRootSafetyEngine(t, paths, remote.client(t))
	require.NoError(t, err)
	t.Cleanup(func() { closeRootSafetyEngine(t, eng) })
	runScenarioPass(t, eng)

	require.NoError(t, os.Rename(paths.syncRoot, paths.syncRoot+".old"))
	require.NoError(t, os.Mkdir(paths.syncRoot, 0o750))

	_, err = eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
	assert.Empty(t, remote.deletes)
}

// Validates: R-6.2.12
func TestClearSyncRootIdentity_RebindAcceptsReplacedFolder(t *testing.T) {
	t.Parallel()

	paths := newRootSafetyPaths(t)
	remote := seedRootSafetyRemote(t)

	eng, err := openRootSafetyEngine(t, paths, remote.client(t))
	require.NoError(t, err)
	runScenarioPass(t, eng)
	require.NoError(t, eng.store.ClearSyncRootIdentity(t.Context()))
	closeRootSafetyEngine(t, eng)

	// The user restored the folder from a backup on purpose: same content,
	// new directory.
	require.NoError(t, os.Rename(paths.syncRoot, paths.syncRoot+".old"))
	require.NoError(t, os.MkdirAll(filepath.Join(paths.syncRoot, "Docs"), 0o750))
	for _, rel := range []string{"Docs/a.txt", "Docs/b.txt", "c.txt"} {
		data, readErr := os.ReadFile(filepath.Join(paths.syncRoot+".old", rel)) //nolint:gosec // test reads its own temp tree
		require.NoError(t, readErr)
		require.NoError(t, os.WriteFile(filepath.Join(paths.syncRoot, rel), data, 0o600)) //nolint:gosec // test writes its own temp tree
	}

	rebound, err := openRootSafetyEngine(t, paths, remote.client(t))
	require.NoError(t, err, "a cleared binding accepts the folder that is there now")
	closeRootSafetyEngine(t, rebound)
}

// Validates: R-6.2.12
func TestNewEngine_RootRecreatedAtSamePathIsRefusedEvenIfInodeIsReused(t *testing.T) {
	t.Parallel()

	paths := newRootSafetyPaths(t)
	remote := seedRootSafetyRemote(t)
	eng, err := openRootSafetyEngine(t, paths, remote.client(t))
	require.NoError(t, err)
	runScenarioPass(t, eng)
	closeRootSafetyEngine(t, eng)

	// rm -rf and mkdir: the inode may well come back, the token does not.
	require.NoError(t, os.RemoveAll(paths.syncRoot))
	require.NoError(t, os.Mkdir(paths.syncRoot, 0o750))

	_, err = openRootSafetyEngine(t, paths, remote.client(t))
	require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
	assert.Empty(t, remote.deletes)
}

// rewriteRecordedSyncRoot edits the sync folder identity the drive's state
// recorded, standing in for a binding made on a filesystem the test host does
// not have.
func rewriteRecordedSyncRoot(t *testing.T, paths rootSafetyPaths, edit func(*synctree.RootIdentity)) {
	t.Helper()

	store, err := syncstore.OpenSyncStoreForTest(t.Context(), paths.dbPath, syncfixture.TestLogger(t), false, nil, syncstore.Hooks{})
	require.NoError(t, err)
	require.NoError(t, store.UpdateObservationStateForTest(t.Context(), func(state *syncdomain.ObservationState) {
		require.NotNil(t, state.SyncRootIdentity)
		edit(state.SyncRootIdentity)
	}))
	require.NoError(t, store.Close(context.WithoutCancel(t.Context())))
}

// On a filesystem without user extended attributes the binding has no token,
// and rm -rf plus mkdir of the sync folder can hand the new, empty folder the
// old inode number. The birth time is what still tells them apart.
//
// Validates: R-6.2.12
func TestNewEngine_RootWithoutTokenIsRefusedWhenBirthTimeDiffers(t *testing.T) {
	t.Parallel()

	paths := newRootSafetyPaths(t)
	remote := seedRootSafetyRemote(t)
	eng, err := openRootSafetyEngine(t, paths, remote.client(t))
	require.NoError(t, err)
	runScenarioPass(t, eng)
	closeRootSafetyEngine(t, eng)

	live, err := syncfixture.MustOpenSyncTree(t, paths.syncRoot).RootIdentity()
	require.NoError(t, err)
	if live.BirthTime == 0 {
		t.Skip("the test filesystem reports no birth time")
	}

	// A token-less binding of this very folder: same inode, same birth time.
	rewriteRecordedSyncRoot(t, paths, func(recorded *synctree.RootIdentity) {
		recorded.Token = ""
	})
	reopened, err := openRootSafetyEngine(t, paths, remote.client(t))
	require.NoError(t, err, "the bound folder itself still matches")
	closeRootSafetyEngine(t, reopened)

	// The same inode number on the same filesystem, born at another time: a
	// re-created folder that got the old inode back.
	rewriteRecordedSyncRoot(t, paths, func(recorded *synctree.RootIdentity) {
		recorded.BirthTime = live.BirthTime - 1
	})
	_, err = openRootSafetyEngine(t, paths, remote.client(t))
	require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
	assert.Empty(t, remote.deletes)
}

// Validates: R-6.2.12
func TestNewEngine_RootTokenDecidesOverInode(t *testing.T) {
	t.Parallel()

	paths := newRootSafetyPaths(t)
	remote := seedRootSafetyRemote(t)
	eng, err := openRootSafetyEngine(t, paths, remote.client(t))
	require.NoError(t, err)
	runScenarioPass(t, eng)
	closeRootSafetyEngine(t, eng)

	token := make([]byte, 256)
	n, err := unix.Getxattr(paths.syncRoot, synctree.RootMarkAttribute, token)
	require.NoError(t, err, "binding writes the token on the folder")
	token = token[:n]

	// The same folder brought back by a copy that kept its extended
	// attributes (or a FUSE/SMB mount whose inodes churn): new inode, same
	// token, accepted.
	require.NoError(t, os.Rename(paths.syncRoot, paths.syncRoot+".old"))
	require.NoError(t, os.Mkdir(paths.syncRoot, 0o750))
	require.NoError(t, unix.Setxattr(paths.syncRoot, synctree.RootMarkAttribute, token, 0))
	reopened, err := openRootSafetyEngine(t, paths, remote.client(t))
	require.NoError(t, err, "a matching token is the same sync folder")
	closeRootSafetyEngine(t, reopened)

	// A folder carrying some other folder's token is refused.
	require.NoError(t, unix.Setxattr(paths.syncRoot, synctree.RootMarkAttribute, []byte("another-folder"), 0))
	_, err = openRootSafetyEngine(t, paths, remote.client(t))
	require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
}

// Validates: R-6.2.12
func TestNewEngine_UnboundStateWithSyncedItemsIsRefusedUntilRebind(t *testing.T) {
	t.Parallel()

	paths := newRootSafetyPaths(t)
	remote := seedRootSafetyRemote(t)
	eng, err := openRootSafetyEngine(t, paths, remote.client(t))
	require.NoError(t, err)
	runScenarioPass(t, eng)
	// Simulate a state that holds synced items but never recorded its folder.
	_, err = syncstoretest.RawDB(t, eng.store).ExecContext(t.Context(), `UPDATE observation_state SET sync_root_bound = 0`)
	require.NoError(t, err)
	closeRootSafetyEngine(t, eng)

	_, err = openRootSafetyEngine(t, paths, remote.client(t))
	require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable, "binding silently would accept an unmounted folder")
	assert.Contains(t, err.Error(), "drive rebind-root")

	require.NoError(t, syncstore.RebindSyncRoot(t.Context(), paths.dbPath, syncfixture.TestLogger(t)))
	rebound, err := openRootSafetyEngine(t, paths, remote.client(t))
	require.NoError(t, err, "an explicit rebind allows binding the folder that is there")
	runScenarioPass(t, rebound)
	state, err := rebound.store.ReadObservationState(t.Context())
	require.NoError(t, err)
	require.NotNil(t, state.SyncRootIdentity)
	assert.False(t, state.SyncRootRebind, "binding consumes the rebind")
	closeRootSafetyEngine(t, rebound)
}

// resetAndReopen models `drive reset-sync-state`: a fresh state DB while the
// folder still carries the previous binding's marker.
func resetAndReopen(t *testing.T, paths rootSafetyPaths, remote *moveScenarioRemote) *testEngine {
	t.Helper()

	require.NoError(t, syncstore.ResetStateDB(t.Context(), paths.dbPath, syncfixture.TestLogger(t)))
	eng, err := openRootSafetyEngine(t, paths, remote.client(t))
	require.NoError(t, err, "a fresh state binds whatever folder is there")
	return eng
}

// After a reset the folder still carries the old marker. The executor used
// to copy the startup identity (with that old token) once, so after the
// bind wrote a new token every remote delete in the same engine failed as
// "sync folder unavailable" until a restart.
//
// Validates: R-6.2.12
func TestRunOnce_RemoteDeleteAfterRebindingInTheSameEngineSucceeds(t *testing.T) {
	t.Parallel()

	paths := newRootSafetyPaths(t)
	remote := seedRootSafetyRemote(t)
	eng, err := openRootSafetyEngine(t, paths, remote.client(t))
	require.NoError(t, err)
	runScenarioPass(t, eng)
	closeRootSafetyEngine(t, eng)

	rebound := resetAndReopen(t, paths, remote)
	t.Cleanup(func() { closeRootSafetyEngine(t, rebound) })
	runScenarioPass(t, rebound)

	require.NoError(t, os.Remove(filepath.Join(paths.syncRoot, "c.txt")))
	report := runScenarioPass(t, rebound)

	assert.Equal(t, 1, report.RemoteDeletes)
	assert.Contains(t, remote.deletes, "item-c", "the remote delete validates against the new binding")
}

// The watch observer is built before the bootstrap commit binds the folder;
// its safety scans must see the new marker, not a copy taken before it.
//
// Validates: R-6.2.12
//
//stress:repeat
func TestWatchObserver_SeesBindingMadeAfterItWasBuilt(t *testing.T) {
	t.Parallel()

	paths := newRootSafetyPaths(t)
	remote := seedRootSafetyRemote(t)
	eng, err := openRootSafetyEngine(t, paths, remote.client(t))
	require.NoError(t, err)
	runScenarioPass(t, eng)
	closeRootSafetyEngine(t, eng)

	rebound := resetAndReopen(t, paths, remote)
	t.Cleanup(func() { closeRootSafetyEngine(t, rebound) })
	watchObserver := syncobserve.NewLocalObserver(&syncobserve.LocalObserverInputs{
		Synced:       syncfixture.EmptySyncedState(),
		Logger:       syncfixture.TestLogger(t),
		RootIdentity: rebound.syncRootIdentity,
	})

	runScenarioPass(t, rebound) // binds, writing a new marker

	_, err = watchObserver.FullScan(t.Context(), rebound.syncTree)
	require.NoError(t, err, "a safety scan after the bind accepts the newly marked folder")
}

// Validates: R-6.2.12
//
//stress:repeat
func TestCommitLocalSnapshot_ConcurrentBindsLeaveOneMarker(t *testing.T) {
	t.Parallel()

	paths := newRootSafetyPaths(t)
	remote := seedRootSafetyRemote(t)
	eng, err := openRootSafetyEngine(t, paths, remote.client(t))
	require.NoError(t, err)
	t.Cleanup(func() { closeRootSafetyEngine(t, eng) })

	var group stdsync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		group.Add(1)
		go func() {
			defer group.Done()
			_, errs[i] = eng.localSource(&eng.hooks).commitSnapshot(t.Context(), syncstore.LocalSnapshotCommit{})
		}()
	}
	group.Wait()
	for _, commitErr := range errs {
		require.NoError(t, commitErr)
	}

	state, err := eng.store.ReadObservationState(t.Context())
	require.NoError(t, err)
	require.NotNil(t, state.SyncRootIdentity)
	live, err := eng.syncTree.RootIdentity()
	require.NoError(t, err)
	assert.Equal(t, state.SyncRootIdentity.Token, live.Token, "the folder carries the token the store recorded")
	assert.Equal(t, state.SyncRootIdentity.Token, eng.syncRootIdentity.Expected().Token)
}

// Validates: R-6.2.12
func TestValidateExpectedSyncRootIdentity_NamesTheMarkerAndTheWayOut(t *testing.T) {
	t.Parallel()

	tree := syncfixture.MustOpenSyncTree(t, t.TempDir())
	live, err := tree.RootIdentity()
	require.NoError(t, err)

	missing := live
	missing.Token = "recorded-token"
	err = syncdomain.ValidateExpectedSyncRootIdentity(tree, &missing, errSyncRootRebindHint)
	require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
	assert.Contains(t, err.Error(), "has no sync folder marker")
	assert.Contains(t, err.Error(), synctree.RootMarkAttribute)
	assert.Contains(t, err.Error(), "without extended attributes")
	assert.Contains(t, err.Error(), "drive rebind-root")

	require.NoError(t, tree.SetRootMark("someone-else"))
	err = syncdomain.ValidateExpectedSyncRootIdentity(tree, &missing, errSyncRootRebindHint)
	assert.Contains(t, err.Error(), "different sync folder marker")
	assert.Contains(t, err.Error(), "drive rebind-root")
}

// openSharedFolderEngine opens a shared folder's own engine for the folder now
// at its path, as its parent does.
func openSharedFolderEngine(t *testing.T, paths rootSafetyPaths, remote *moveScenarioRemote) (*testEngine, error) {
	t.Helper()

	tree := synctest.OpenSyncTree(t, paths.syncRoot)
	issued, err := tree.FolderIdentity(".")
	require.NoError(t, err)

	return openIssuedRootEngine(t, paths, remote.client(t), &issued)
}

// copyRootMark gives the folder at to the marker of the one at from.
func copyRootMark(t *testing.T, from, to string) {
	t.Helper()

	marked := synctest.OpenSyncTree(t, from)
	identity, err := marked.RootIdentity()
	require.NoError(t, err)
	tree := synctest.OpenSyncTree(t, to)
	require.NoError(t, tree.SetRootMark(identity.Token))
}

// Validates: R-2.4.22, R-2.5.9
//
// A shared folder's store is of one folder. In another that the parent gives it, made
// anew or found by what is in it, what is missing was not deleted by anyone: it comes
// back, and what the user has put there meanwhile goes up. A copy has the marker too.
func TestEngine_ASharedFoldersStoreStartsAnewInAnotherFolder(t *testing.T) {
	t.Parallel()

	for name, holds := range map[string]map[string]string{
		"empty":                   {},
		"with a file of the user": {"new.txt": "new\n"},
		"a copy without one file": {"c.txt": "charlie\n", "Docs/a.txt": "alpha\n"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			paths := newRootSafetyPaths(t)
			remote := seedRootSafetyRemote(t)
			want := remote.tree()
			eng, err := openSharedFolderEngine(t, paths, remote)
			require.NoError(t, err)
			runScenarioPass(t, eng)
			closeRootSafetyEngine(t, eng)
			old := filepath.Join(t.TempDir(), "old")
			require.NoError(t, os.Rename(paths.syncRoot, old))
			require.NoError(t, os.Mkdir(paths.syncRoot, 0o700))
			for file, content := range holds {
				syncfixture.WriteTestFile(t, paths.syncRoot, file, content)
				want[file] = content
			}
			copyRootMark(t, old, paths.syncRoot)

			eng, err = openSharedFolderEngine(t, paths, remote)
			require.NoError(t, err)
			runScenarioPassTwice(t, eng)
			closeRootSafetyEngine(t, eng)

			assert.Equal(t, want, remote.tree(), "what everyone shares")
			assert.Equal(t, want, harnessLocalTree(t, paths.syncRoot), "this computer")
		})
	}
}

// A sync folder that cannot be read now, for want of a file handle or a right or on a
// failing disk, has shown nothing of itself. The start fails with that reason, and says
// neither that the folder is missing nor how to take another one.
//
// Validates: R-6.2.12
func TestNewEngine_ASyncFolderThatCannotBeReadIsNotCalledAnother(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a folder without rights")
	}

	remote := seedRootSafetyRemote(t)
	paths := newRootSafetyPaths(t)
	eng, err := openRootSafetyEngine(t, paths, remote.client(t))
	require.NoError(t, err)
	runScenarioPass(t, eng)
	closeRootSafetyEngine(t, eng)
	require.NoError(t, os.Chmod(paths.syncRoot, 0))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(paths.syncRoot, 0o700)) }) //nolint:gosec // a folder has to be entered

	_, err = openRootSafetyEngine(t, paths, remote.client(t))

	require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
	require.ErrorIs(t, err, os.ErrPermission)
	assert.NotContains(t, err.Error(), "missing")
	assert.NotContains(t, err.Error(), "rebind-root")
}

// The marker that tells the sync folder cannot be read. That is no missing marker: the
// folder is not refused as another, and the sync state of a shared folder is not
// thrown away.
//
// Validates: R-6.2.12, R-2.5.9
func TestResolveExpectedSyncRoot_AMarkerThatCannotBeReadSaysNothing(t *testing.T) {
	t.Parallel()

	for name, isShared := range map[string]bool{"the user's drive": false, "a shared folder": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			paths := newRootSafetyPaths(t)
			eng, err := openRootSafetyEngine(t, paths, seedRootSafetyRemote(t).client(t))
			require.NoError(t, err)
			runScenarioPass(t, eng)
			tree := syncfixture.MustOpenSyncTree(t, paths.syncRoot)
			var issued *synctree.RootIdentity
			if isShared {
				identity, identityErr := tree.FolderIdentity(".")
				require.NoError(t, identityErr)
				issued = &identity
			}

			_, err = resolveExpectedSyncRoot(t.Context(), eng.store, tree.WithUnreadableRootMarkForTest(unix.EIO), issued)

			require.ErrorIs(t, err, unix.EIO)
			require.ErrorIs(t, err, syncdomain.ErrMountRootUnavailable)
			require.NotErrorIs(t, err, errStoreOfAnotherFolder)
			assert.NotContains(t, err.Error(), "rebind-root")
			closeRootSafetyEngine(t, eng)
		})
	}
}
