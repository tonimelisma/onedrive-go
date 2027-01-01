package sync

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

func secondEngineInputs(t *testing.T, syncRoot string, logger *slog.Logger) *engineInputs {
	t.Helper()

	other := t.TempDir()
	mock := &syncfixture.EngineMockClient{}

	return &engineInputs{
		EngineMountConfig: EngineMountConfig{
			DBPath:       filepath.Join(other, "other.db"),
			SyncRoot:     syncRoot,
			DataDir:      other,
			DriveID:      driveid.New(syncfixture.EngineTestDriveID),
			AccountEmail: engineTestEmail,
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
		Logger:          logger,
		// The store's database is kept for syncstoretest.RawDB; nothing
		// else of production changes.
		hooks: engineHooks{store: syncstoretest.WithRawDB(t, syncstore.Hooks{})},
	}
}

// Validates: R-2.9.5
func TestEngine_SecondEngineOnSameRootRefused(t *testing.T) {
	t.Parallel()

	syncRoot := filepath.Join(t.TempDir(), "sync")
	require.NoError(t, os.MkdirAll(syncRoot, 0o750))
	dataDir := t.TempDir()

	firstInputs := secondEngineInputs(t, syncRoot, syncfixture.TestLogger(t))
	firstInputs.DataDir = dataDir
	first, err := openTestEngine(t, t.Context(), firstInputs)
	require.NoError(t, err)

	// A second configuration sharing the data dir and reaching the same
	// folder through a symlink must be refused before it opens its store.
	link := filepath.Join(t.TempDir(), "alias")
	require.NoError(t, os.Symlink(syncRoot, link))
	secondInputs := secondEngineInputs(t, link, syncfixture.TestLogger(t))
	secondInputs.DataDir = dataDir
	_, err = openTestEngine(t, t.Context(), secondInputs)
	require.ErrorIs(t, err, ErrSyncRootInUse)
	assert.NoFileExists(t, secondInputs.DBPath, "the refused engine never opened its state store")

	require.NoError(t, first.Close(t.Context()))

	thirdInputs := secondEngineInputs(t, syncRoot, syncfixture.TestLogger(t))
	thirdInputs.DataDir = dataDir
	third, err := openTestEngine(t, t.Context(), thirdInputs)
	require.NoError(t, err, "the folder is free once its engine closes")
	require.NoError(t, third.Close(t.Context()))
}

// Two configurations sharing a data directory can give one drive two
// different sync folders, so both engines name one state store. The folder
// lock cannot see that; the store lock refuses the second engine, which lets
// go of the folder it had already locked.
//
// Validates: R-2.9.5
func TestEngine_SecondEngineOnSameStoreRefused(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	firstInputs := secondEngineInputs(t, t.TempDir(), syncfixture.TestLogger(t))
	firstInputs.DataDir = dataDir
	first, err := openTestEngine(t, t.Context(), firstInputs)
	require.NoError(t, err)

	otherFolder := t.TempDir()
	secondInputs := secondEngineInputs(t, otherFolder, syncfixture.TestLogger(t))
	secondInputs.DataDir = dataDir
	secondInputs.DBPath = firstInputs.DBPath
	_, err = openTestEngine(t, t.Context(), secondInputs)
	require.ErrorIs(t, err, ErrSyncStoreInUse)
	folderLock, err := acquireSyncRootLock(dataDir, otherFolder, syncfixture.TestLogger(t), nil)
	require.NoError(t, err, "the refused engine let go of its folder")
	require.NoError(t, folderLock.release())

	require.NoError(t, first.Close(t.Context()))
	second, err := openTestEngine(t, t.Context(), secondInputs)
	require.NoError(t, err, "the store is free once its engine closes")
	require.NoError(t, second.Close(t.Context()))
}

// The offline-change lock is the engine's own locks taken from outside, so an
// offline state change and an engine on the folder at the sync path exclude
// each other in both directions.
//
// Validates: R-2.9.5, R-6.3.9
func TestLockDriveForOfflineChange_ContendsWithAnEngineOnTheFolderAtItsPath(t *testing.T) {
	t.Parallel()

	syncRoot := t.TempDir()
	dataDir := t.TempDir()
	dbPath := filepath.Join(t.TempDir(), "state.db")
	engineLock, err := acquireSyncRootLock(dataDir, syncRoot, syncfixture.TestLogger(t), nil)
	require.NoError(t, err)

	_, err = LockDriveForOfflineChange(t.Context(), dataDir, syncRoot, dbPath, syncfixture.TestLogger(t))
	require.ErrorIs(t, err, ErrSyncRootInUse, "an engine holds the folder")

	require.NoError(t, engineLock.release())
	release, err := LockDriveForOfflineChange(t.Context(), dataDir, syncRoot, dbPath, syncfixture.TestLogger(t))
	require.NoError(t, err, "the folder is free once the engine lets go")

	_, err = acquireSyncRootLock(dataDir, syncRoot, syncfixture.TestLogger(t), nil)
	require.ErrorIs(t, err, ErrSyncRootInUse, "no engine starts during the offline change")
	require.NoError(t, release())
}

// An engine started before its sync folder was moved or replaced still has
// the store open while another folder sits at the sync path, which is the
// case rebind-root is for. The store lock finds that engine without the
// store having recorded anything about its folder, and a refused change
// leaves no lock behind.
//
// Validates: R-2.9.5, R-6.3.9
func TestLockDriveForOfflineChange_ContendsWithAnEngineWhoseFolderMoved(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()
	syncRoot := filepath.Join(parent, "sync")
	require.NoError(t, os.Mkdir(syncRoot, 0o750))
	inputs := secondEngineInputs(t, syncRoot, syncfixture.TestLogger(t))
	engine, err := openTestEngine(t, t.Context(), inputs)
	require.NoError(t, err)
	require.NoError(t, os.Rename(syncRoot, filepath.Join(parent, "moved")))
	require.NoError(t, os.Mkdir(syncRoot, 0o750))

	_, err = LockDriveForOfflineChange(t.Context(), inputs.DataDir, syncRoot, inputs.DBPath, syncfixture.TestLogger(t))
	require.ErrorIs(t, err, ErrSyncStoreInUse, "the engine on the moved folder still has the store open")
	folderLock, err := acquireSyncRootLock(inputs.DataDir, syncRoot, syncfixture.TestLogger(t), nil)
	require.NoError(t, err, "a refused change leaves the folder at the path unlocked")
	require.NoError(t, folderLock.release())

	require.NoError(t, engine.Close(t.Context()))
	release, err := LockDriveForOfflineChange(t.Context(), inputs.DataDir, syncRoot, inputs.DBPath, syncfixture.TestLogger(t))
	require.NoError(t, err)
	_, err = openTestEngine(t, t.Context(), inputs)
	require.ErrorIs(t, err, ErrSyncRootInUse, "no engine starts on the folder during the change")
	elsewhere := secondEngineInputs(t, t.TempDir(), syncfixture.TestLogger(t))
	elsewhere.DataDir = inputs.DataDir
	elsewhere.DBPath = inputs.DBPath
	_, err = openTestEngine(t, t.Context(), elsewhere)
	require.ErrorIs(t, err, ErrSyncStoreInUse, "nor on the store from another folder")
	require.NoError(t, release())
}

// A missing folder, or none named (a drive no longer in the config), adds no
// folder lock. The store lock is taken whether or not the store exists: an
// engine starting meanwhile would create it.
//
// Validates: R-2.9.5, R-6.3.9
func TestLockDriveForOfflineChange_WithoutAFolderTakesTheStoreLock(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	inputs := secondEngineInputs(t, t.TempDir(), syncfixture.TestLogger(t))
	inputs.DataDir = dataDir
	release, err := LockDriveForOfflineChange(t.Context(), dataDir, filepath.Join(t.TempDir(), "gone"),
		inputs.DBPath, syncfixture.TestLogger(t))
	require.NoError(t, err)

	_, err = LockDriveForOfflineChange(t.Context(), dataDir, "", inputs.DBPath, syncfixture.TestLogger(t))
	require.ErrorIs(t, err, ErrSyncStoreInUse)
	_, err = openTestEngine(t, t.Context(), inputs)
	require.ErrorIs(t, err, ErrSyncStoreInUse)
	assert.NoFileExists(t, inputs.DBPath, "the refused engine never created its state store")
	require.NoError(t, release())

	release, err = LockDriveForOfflineChange(t.Context(), dataDir, "", inputs.DBPath, syncfixture.TestLogger(t))
	require.NoError(t, err, "the release let go of the store")
	require.NoError(t, release())
}

// Validates: R-2.9.5
func TestSyncStoreLock_NamesOneFilePerStore(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	storeDir := t.TempDir()
	link := filepath.Join(t.TempDir(), "alias")
	require.NoError(t, os.Symlink(storeDir, link))

	direct, err := syncStoreLockPath(dataDir, filepath.Join(storeDir, "state.db"))
	require.NoError(t, err)
	viaLink, err := syncStoreLockPath(dataDir, filepath.Join(link, "state.db"))
	require.NoError(t, err)
	notYetDirect, err := syncStoreLockPath(dataDir, filepath.Join(storeDir, "later", "state.db"))
	require.NoError(t, err)
	notYetViaLink, err := syncStoreLockPath(dataDir, filepath.Join(link, "later", "state.db"))
	require.NoError(t, err)
	other, err := syncStoreLockPath(dataDir, filepath.Join(storeDir, "other.db"))
	require.NoError(t, err)

	assert.Equal(t, direct, viaLink, "every path to one store names one lock")
	assert.Equal(t, notYetDirect, notYetViaLink, "also for a store whose folder does not exist yet")
	assert.NotEqual(t, direct, other)
	assert.NotEqual(t, direct, notYetDirect)
	assert.Equal(t, filepath.Join(dataDir, "locks"), filepath.Dir(direct), "the lock lives beside the folder locks")
	assert.NoFileExists(t, filepath.Join(storeDir, "state.db"), "naming the lock needs no store")
}

// Validates: R-2.9.5
func TestSyncRootLock_IsADataDirFileKeyedByDeviceAndInode(t *testing.T) {
	t.Parallel()

	syncRoot := t.TempDir()
	dataDir := t.TempDir()
	lock, err := acquireSyncRootLock(dataDir, syncRoot, syncfixture.TestLogger(t), nil)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, lock.release()) })

	info, err := os.Stat(syncRoot)
	require.NoError(t, err)
	stat, ok := info.Sys().(*syscall.Stat_t)
	require.True(t, ok)
	want := filepath.Join(dataDir, "locks", fmt.Sprintf("root-%d-%d.lock", statDeviceNumber(stat.Dev), stat.Ino))
	assert.FileExists(t, want)

	entries, err := os.ReadDir(syncRoot)
	require.NoError(t, err)
	assert.Empty(t, entries, "nothing is written into the user's folder")
}

// Validates: R-2.9.5
func TestEngineLocks_UnsupportedFilesystemWarnsAndContinues(t *testing.T) {
	t.Parallel()

	for _, errno := range []syscall.Errno{syscall.EBADF, syscall.ENOSYS, syscall.ENOLCK, syscall.EOPNOTSUPP} {
		t.Run(errno.Error(), func(t *testing.T) {
			t.Parallel()

			var buf bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&buf, nil))
			inputs := secondEngineInputs(t, t.TempDir(), logger)
			inputs.hooks.lockFlock = func(int, int) error { return errno }

			engine, err := openTestEngine(t, t.Context(), inputs)
			require.NoError(t, err, "a filesystem that cannot lock must not stop the sync")
			require.NoError(t, engine.Close(t.Context()))
			assert.Contains(t, buf.String(), "second sync from using this sync folder")
			assert.Contains(t, buf.String(), "second sync from using this sync state")
		})
	}
}

// lockFileName says which of the named lock files the descriptor fd has
// open, by device and inode.
func lockFileName(t *testing.T, fd int, names map[string]string) string {
	t.Helper()

	var open syscall.Stat_t
	require.NoError(t, syscall.Fstat(fd, &open))
	for name, path := range names {
		info, err := os.Stat(path)
		require.NoError(t, err)
		stat, ok := info.Sys().(*syscall.Stat_t)
		require.True(t, ok)
		if stat.Dev == open.Dev && stat.Ino == open.Ino {
			return name
		}
	}

	return "no lock of the engine"
}

// Both locks outlive the store, so the next owner never starts against a
// store this engine is still writing, and they go in reverse order of
// taking: the store lock, then the folder lock.
//
// Validates: R-2.9.5
func TestEngineLocks_ReleasedInReverseOnlyAfterTheStoreCloses(t *testing.T) {
	t.Parallel()

	inputs := secondEngineInputs(t, t.TempDir(), syncfixture.TestLogger(t))
	rootLockPath, err := syncRootLockPath(inputs.DataDir, inputs.SyncRoot)
	require.NoError(t, err)
	storeLockPath, err := syncStoreLockPath(inputs.DataDir, inputs.DBPath)
	require.NoError(t, err)
	names := map[string]string{"folder": rootLockPath, "store": storeLockPath}

	var engine *Engine
	var unlocked []string
	var storeOpenAtUnlock []error
	inputs.hooks.lockFlock = func(fd int, how int) error {
		if how == syscall.LOCK_UN {
			unlocked = append(unlocked, lockFileName(t, fd, names))
			storeOpenAtUnlock = append(storeOpenAtUnlock, syncstoretest.RawDB(t, engine.store).PingContext(context.Background()))
		}
		return syscall.Flock(fd, how)
	}

	engine, err = openTestEngine(t, t.Context(), inputs)
	require.NoError(t, err)
	require.NoError(t, engine.Close(t.Context()))

	assert.Equal(t, []string{"store", "folder"}, unlocked)
	for i, pingErr := range storeOpenAtUnlock {
		require.Error(t, pingErr, "the store must already be closed when the %s lock goes", unlocked[i])
	}
}

// Validates: R-2.9.5
func TestEngineLocks_ReleasedWhenStartupFailsAfterTakingThem(t *testing.T) {
	t.Parallel()

	syncRoot := t.TempDir()
	inputs := secondEngineInputs(t, syncRoot, syncfixture.TestLogger(t))
	// A directory where the state DB should be: the store cannot open.
	require.NoError(t, os.MkdirAll(inputs.DBPath, 0o750))
	_, err := openTestEngine(t, t.Context(), inputs)
	require.Error(t, err)
	require.NotErrorIs(t, err, ErrSyncRootInUse)
	require.NotErrorIs(t, err, ErrSyncStoreInUse)

	release, err := LockDriveForOfflineChange(t.Context(), inputs.DataDir, "", inputs.DBPath, syncfixture.TestLogger(t))
	require.NoError(t, err, "the failed start released the store")
	require.NoError(t, release())

	retry := secondEngineInputs(t, syncRoot, syncfixture.TestLogger(t))
	retry.DataDir = inputs.DataDir
	engine, err := openTestEngine(t, t.Context(), retry)
	require.NoError(t, err, "the failed start released the folder")
	require.NoError(t, engine.Close(t.Context()))
}

// Validates: R-2.9.5
func TestNewEngine_AFailedStartClosesTheStoreItOpened(t *testing.T) {
	t.Parallel()

	for name, spoil := range map[string]func(*testing.T, *engineInputs){
		"the sync folder is another one": func(_ *testing.T, inputs *engineInputs) {
			inputs.ExpectedSyncRootIdentity = &synctree.RootIdentity{Device: 1, Inode: 2}
		},
		"where the shared folders are cannot be read": func(t *testing.T, inputs *engineInputs) {
			t.Helper()
			inputs.ShortcutNamespaceID = "personal:someone@example.com"
			require.NoError(t, os.MkdirAll(config.SharedFoldersPath(inputs.DBPath), 0o700))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			inputs := secondEngineInputs(t, t.TempDir(), syncfixture.TestLogger(t))
			spoil(t, inputs)
			_, err := openTestEngine(t, t.Context(), inputs)
			require.Error(t, err)

			require.FileExists(t, inputs.DBPath, "the start got as far as the store")
			assert.NoFileExists(t, inputs.DBPath+"-wal", "SQLite removes its log when the last handle closes")
		})
	}
}

// Validates: R-2.9.6
func TestWarnAboutForeignSyncClients(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(root, ".stfolder"), 0o750))
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))

	warnAboutForeignSyncClients(root, logger)
	assert.Contains(t, buf.String(), "another sync client (.stfolder)")

	buf.Reset()
	warnAboutForeignSyncClients(t.TempDir(), logger)
	assert.Empty(t, buf.String(), "a plain folder is not reported")

	buf.Reset()
	warnAboutForeignSyncClients("/Users/u/Library/CloudStorage/Dropbox/OneDrive", logger)
	assert.Contains(t, buf.String(), "~/Library/CloudStorage")
}
