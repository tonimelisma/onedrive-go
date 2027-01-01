package multisync

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

const (
	unreferencedTestDrive  = "personal:user-example-com"
	unreferencedTestOther  = "personal:other-example-com"
	unreferencedTestFriend = "00000000000000ff"
)

// unreferencedStateFixture is a data directory with a drive that records the
// shared folder "kept", the state of that folder, and the state of a folder no
// drive records.
type unreferencedStateFixture struct {
	dataDir string
	cfg     *OrchestratorConfig
	kept    string
	orphan  string
}

func newUnreferencedStateFixture(t *testing.T) *unreferencedStateFixture {
	t.Helper()
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	mount := testStandaloneMount(t, unreferencedTestDrive, "Drive")
	mount.Paused = true
	cfg := testOrchestratorConfig(t, mount)
	cfg.DataDir = config.DefaultDataDir()
	require.NoError(t, os.MkdirAll(cfg.DataDir, 0o700))
	fixture := &unreferencedStateFixture{
		dataDir: cfg.DataDir, cfg: cfg,
		kept:   unreferencedSharedFolderState(cfg.DataDir, unreferencedTestDrive, "kept"),
		orphan: unreferencedSharedFolderState(cfg.DataDir, unreferencedTestDrive, "forgotten"),
	}
	fixture.writeDriveStore(t, unreferencedTestDrive, "cursor", "kept")
	writeEmptyStore(t, fixture.kept)
	writeEmptyStore(t, fixture.orphan)
	require.NoError(t, os.WriteFile(fixture.orphan+"-wal", nil, 0o600))

	return fixture
}

// unreferencedSharedFolderState is where the shared folder that drive's shortcut
// binding leads to has its state.
func unreferencedSharedFolderState(dataDir, drive, binding string) string {
	record := syncshortcut.ShortcutRootRecord{
		BindingItemID: binding, RemoteDriveID: driveid.New(unreferencedTestFriend), RemoteItemID: "remote-" + binding,
		State: syncshortcut.ShortcutRootStateActive,
	}

	return config.MountStatePathForDataDir(dataDir, config.ChildMountID(drive, record.ID()))
}

// writeDriveStore makes the store of drive as an observation that ended at
// cursor left it ("" is one that has not ended yet), with its shared folders.
func (f *unreferencedStateFixture) writeDriveStore(t *testing.T, drive, cursor string, bindings ...string) {
	t.Helper()
	store, err := syncstore.NewSyncStore(t.Context(),
		config.DriveStatePathForDataDir(f.dataDir, testCanonicalID(t, drive)), slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	topology := syncshortcut.ShortcutTopologyBatch{NamespaceID: drive}
	for _, binding := range bindings {
		topology.SayThere(syncshortcut.ShortcutBinding{
			BindingItemID: binding, Online: syncshortcut.Place{Name: binding},
			RemoteDriveID: unreferencedTestFriend, RemoteItemID: "remote-" + binding, RemoteIsFolder: true,
		})
	}
	_, err = store.ApplyShortcutTopology(t.Context(), &topology)
	require.NoError(t, err)
	_, err = store.CommitObservationWindow(t.Context(), &syncstore.ObservationWindow{
		Cursor: cursor, DriveID: driveid.New("d"), At: time.Now(),
	})
	require.NoError(t, err)
	require.NoError(t, store.Close(context.Background()))
}

func writeEmptyStore(t *testing.T, path string) {
	t.Helper()
	store, err := syncstore.NewSyncStore(t.Context(), path, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.NoError(t, store.Close(context.Background()))
}

func (f *unreferencedStateFixture) runOnce(t *testing.T, opts syncengine.RunOptions) {
	t.Helper()
	result := NewOrchestrator(f.cfg).RunOnce(t.Context(), syncdomain.SyncBidirectional, opts)
	require.Len(t, result.Startup.Results, 1)
	require.NoError(t, result.Startup.Results[0].Err)
}

// The state of a shared folder that no drive records any more goes at the
// next start, one-shot or watch, and nothing else does: not the state of one a
// drive still has, and no file that only looks like state.
//
// Validates: R-2.4.25
//
//stress:repeat
func TestSyncStart_RemovesTheStateOfASharedFolderNoDriveHas(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(*testing.T, *unreferencedStateFixture)
	}{
		{"one-shot", func(t *testing.T, f *unreferencedStateFixture) {
			t.Helper()
			f.runOnce(t, syncengine.RunOptions{})
		}},
		{"watch", func(t *testing.T, f *unreferencedStateFixture) {
			t.Helper()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f.cfg.WatchLifecycle = func(event *WatchLifecycleEvent) {
				if event.Phase == WatchReady {
					cancel()
				}
			}
			require.NoError(t, NewOrchestrator(f.cfg).RunWatch(ctx, syncdomain.SyncBidirectional, syncengine.WatchOptions{}))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUnreferencedStateFixture(t)
			users := filepath.Join(f.dataDir, "state_mount_notes.db")
			require.NoError(t, os.WriteFile(users, []byte("mine"), 0o600))

			tc.run(t, f)

			assert.NoFileExists(t, f.orphan)
			assert.NoFileExists(t, f.orphan+"-wal")
			assert.FileExists(t, f.kept)
			assert.FileExists(t, users)
		})
	}
}

// Whatever leaves a shared folder's state without its record only for a while,
// or could, keeps every such state.
//
// Validates: R-2.4.25
func TestSyncStart_KeepsStateWhoseSharedFolderADriveMayStillHave(t *testing.T) {
	for _, tc := range []struct {
		name    string
		prepare func(*testing.T, *unreferencedStateFixture)
		opts    syncengine.RunOptions
	}{
		{name: "a drive's store was reset", prepare: func(t *testing.T, f *unreferencedStateFixture) {
			t.Helper()
			require.NoError(t, os.Remove(config.DriveStatePathForDataDir(f.dataDir, testCanonicalID(t, unreferencedTestDrive))))
		}},
		{name: "a drive this run does not sync has no store yet", prepare: func(t *testing.T, f *unreferencedStateFixture) {
			t.Helper()
			f.cfg.Holder.Config().Drives = map[driveid.CanonicalID]config.Drive{testCanonicalID(t, unreferencedTestOther): {}}
		}},
		{name: "a rebuilt store has not seen the whole drive", prepare: func(t *testing.T, f *unreferencedStateFixture) {
			t.Helper()
			f.writeDriveStore(t, unreferencedTestOther, "")
		}},
		{name: "a drive's store cannot be read", prepare: func(t *testing.T, f *unreferencedStateFixture) {
			t.Helper()
			path := config.DriveStatePathForDataDir(f.dataDir, testCanonicalID(t, unreferencedTestOther))
			require.NoError(t, os.WriteFile(path, []byte("damaged"), 0o600))
		}},
		{name: "a drive no longer configured records it", prepare: func(t *testing.T, f *unreferencedStateFixture) {
			t.Helper()
			f.writeDriveStore(t, unreferencedTestOther, "cursor", "theirs")
			f.orphan = unreferencedSharedFolderState(f.dataDir, unreferencedTestOther, "theirs")
			writeEmptyStore(t, f.orphan)
		}},
		{name: "an engine has it open", prepare: func(t *testing.T, f *unreferencedStateFixture) {
			t.Helper()
			release, err := syncengine.LockDriveForOfflineChange(t.Context(), f.dataDir, "", f.orphan, slog.New(slog.DiscardHandler))
			require.NoError(t, err)
			t.Cleanup(func() { assert.NoError(t, release()) })
		}},
		{name: "it says which empty file it left with others", prepare: func(t *testing.T, f *unreferencedStateFixture) {
			t.Helper()
			for _, path := range config.StateDBFamily(f.orphan) {
				require.NoError(t, os.RemoveAll(path))
			}
			writeKilledUploadStore(t, f.orphan)
		}},
		{name: "a dry run", prepare: func(*testing.T, *unreferencedStateFixture) {}, opts: syncengine.RunOptions{DryRun: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUnreferencedStateFixture(t)
			tc.prepare(t, f)

			f.runOnce(t, tc.opts)

			assert.FileExists(t, f.orphan)
		})
	}
}
