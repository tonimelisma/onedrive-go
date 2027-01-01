package multisync

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.4.8
func TestPurgeShortcutChildArtifacts_IgnoresExplicitMountID(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	mountID := "business:user-example-com"
	statePath := config.MountStatePath(mountID)
	require.NoError(t, os.MkdirAll(filepath.Dir(statePath), 0o700))
	require.NoError(t, os.WriteFile(statePath, []byte("state"), 0o600))
	require.NoError(t, config.UpdateCatalog(t.Context(), func(catalog *config.Catalog) error {
		catalog.Drives[synctest.CanonicalID(mountID)] = config.CatalogDrive{}
		return nil
	}))

	executor := newShortcutChildArtifactCleanupExecutor(slog.New(slog.DiscardHandler), config.DefaultDataDir(), nil)
	err := executor.purge(context.Background(), &shortcutChildArtifactCleanup{mountID: mountID})

	require.NoError(t, err)
	assert.FileExists(t, statePath)
	catalog, err := config.LoadCatalog()
	require.NoError(t, err)
	assert.Contains(t, catalog.Drives, synctest.CanonicalID(mountID))
}

// Validates: R-2.4.8
func TestShortcutChildArtifactCleanupExecutor_ReturnsStateArtifactRemoveFailure(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	childMountID := config.ChildMountID("personal:parent-example-com", "binding-remove-fail")
	removeErr := errors.New("state db locked")
	executor := shortcutChildArtifactCleanupExecutor{
		dataDir: t.TempDir(),
		logger:  slog.New(slog.DiscardHandler),
		remove: func(string) error {
			return removeErr
		},
		deleteUploadSessions: func(string) error {
			return nil
		},
	}

	err := executor.purge(context.Background(), &shortcutChildArtifactCleanup{mountID: childMountID})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "delete its sync state")
	assert.Contains(t, err.Error(), "state db locked")
}

// A child's state store another engine still has open (another
// configuration's child of the same shortcut, sharing the data directory) is
// not deleted under it. The cleanup fails as a remaining state artifact and
// touches nothing else of the child: its unfinished uploads stay with its
// state until a later attempt finds the store free.
//
// Validates: R-2.4.8, R-6.3.9
func TestShortcutChildArtifactCleanupExecutor_KeepsTheStateWhileAnEngineHoldsIt(t *testing.T) {
	t.Parallel()

	dataDir := t.TempDir()
	childMountID := config.ChildMountID("personal:parent-example-com", "binding-held")
	statePath := config.MountStatePathForDataDir(dataDir, childMountID)
	release, err := syncengine.LockDriveForOfflineChange(t.Context(), dataDir, "", statePath,
		slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	var touched []string
	executor := shortcutChildArtifactCleanupExecutor{
		dataDir: dataDir,
		logger:  slog.New(slog.DiscardHandler),
		remove: func(path string) error {
			touched = append(touched, "remove "+path)
			return nil
		},
		deleteUploadSessions: func(string) error {
			touched = append(touched, "uploads")
			return nil
		},
	}

	err = executor.purge(t.Context(), &shortcutChildArtifactCleanup{mountID: childMountID})
	require.ErrorIs(t, err, syncengine.ErrSyncStoreInUse)
	assert.Empty(t, touched, "nothing of a child whose store is in use is cleaned up")

	require.NoError(t, release())
	require.NoError(t, executor.purge(t.Context(), &shortcutChildArtifactCleanup{mountID: childMountID}))
	assert.Len(t, touched, len(config.StateDBFamily(statePath))+1, "a later attempt cleans everything up")
}

// Validates: R-2.4.8
func TestShortcutChildArtifactCleanupExecutor_ReturnsUploadSessionFailure(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	childMountID := config.ChildMountID("personal:parent-example-com", "binding-session-fail")
	executor := shortcutChildArtifactCleanupExecutor{
		dataDir: t.TempDir(),
		logger:  slog.New(slog.DiscardHandler),
		remove: func(string) error {
			return nil
		},
		deleteUploadSessions: func(string) error {
			return errors.New("session store unavailable")
		},
	}

	err := executor.purge(context.Background(), &shortcutChildArtifactCleanup{mountID: childMountID})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "discard its unfinished uploads")
	assert.Contains(t, err.Error(), "session store unavailable")
}

// Validates: R-2.4.8
func TestOrchestratorPurgeAndAcknowledgeShortcutChildArtifactsUsesInjectedExecutor(t *testing.T) {
	t.Parallel()

	childMountID := config.ChildMountID("personal:parent-example-com", "binding-cleanup")
	var removed []string
	var sessions []string
	var acked []string
	orch := NewOrchestrator(&OrchestratorConfig{
		Logger: slog.New(slog.DiscardHandler),
	})
	orch.artifactCleanup = shortcutChildArtifactCleanupExecutor{
		dataDir: t.TempDir(),
		logger:  orch.logger,
		remove: func(path string) error {
			removed = append(removed, path)
			return nil
		},
		deleteUploadSessions: func(mountID string) error {
			sessions = append(sessions, mountID)
			return nil
		},
	}
	cleanups := []shortcutChildArtifactCleanup{{
		mountID:     childMountID,
		parentID:    "personal:parent-example-com",
		ackRef:      testShortcutChildAckRef(t, "binding-cleanup"),
		displayName: "Shortcut",
	}}
	ackers := map[mountID]shortcutChildAckHandle{
		"personal:parent-example-com": &mockEngine{
			ackCleanupFn: func(_ context.Context, ack syncshortcut.ShortcutChildArtifactCleanupAck) error {
				assert.False(t, ack.Ref.IsZero())
				acked = append(acked, "ack")
				return nil
			},
		},
	}

	err := orch.purgeAndAcknowledgeShortcutChildArtifacts(context.Background(), cleanups, ackers)

	require.NoError(t, err)
	assert.Len(t, removed, 4)
	assert.Equal(t, []string{childMountID}, sessions)
	assert.Equal(t, []string{"ack"}, acked)
}

// Validates: R-2.4.8
func TestOrchestratorPurgeAndAcknowledgeShortcutChildArtifactsReturnsAckFailureAfterCleanup(t *testing.T) {
	t.Parallel()

	childMountID := config.ChildMountID("personal:parent-example-com", "binding-ack-fail")
	var cleaned []string
	orch := NewOrchestrator(&OrchestratorConfig{
		Logger: slog.New(slog.DiscardHandler),
	})
	orch.artifactCleanup = shortcutChildArtifactCleanupExecutor{
		dataDir: t.TempDir(),
		logger:  orch.logger,
		remove: func(string) error {
			return nil
		},
		deleteUploadSessions: func(mountID string) error {
			cleaned = append(cleaned, mountID)
			return nil
		},
	}
	cleanups := []shortcutChildArtifactCleanup{{
		mountID:  childMountID,
		parentID: "personal:parent-example-com",
		ackRef:   testShortcutChildAckRef(t, "binding-ack-fail"),
	}}
	ackers := map[mountID]shortcutChildAckHandle{
		"personal:parent-example-com": &mockEngine{
			ackCleanupFn: func(context.Context, syncshortcut.ShortcutChildArtifactCleanupAck) error {
				return errors.New("parent store temporarily unavailable")
			},
		},
	}

	err := orch.purgeAndAcknowledgeShortcutChildArtifacts(context.Background(), cleanups, ackers)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "parent store temporarily unavailable")
	assert.Equal(t, []string{childMountID}, cleaned, "the artifacts are cleaned before the acknowledgement fails")
}

// Validates: R-2.4.8
func TestOrchestratorPurgeAndAcknowledgeShortcutChildArtifactsRequiresLiveParentAck(t *testing.T) {
	t.Parallel()

	childMountID := config.ChildMountID("personal:parent-example-com", "binding-no-ack")
	orch := NewOrchestrator(&OrchestratorConfig{
		Logger: slog.New(slog.DiscardHandler),
	})
	orch.artifactCleanup = shortcutChildArtifactCleanupExecutor{
		dataDir: t.TempDir(),
		logger:  orch.logger,
		remove: func(string) error {
			return nil
		},
		deleteUploadSessions: func(string) error {
			return nil
		},
	}
	cleanups := []shortcutChildArtifactCleanup{{
		mountID:  childMountID,
		parentID: "personal:parent-example-com",
		ackRef:   testShortcutChildAckRef(t, "binding-no-ack"),
	}}

	err := orch.purgeAndAcknowledgeShortcutChildArtifacts(context.Background(), cleanups, nil)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "drive personal:parent-example-com is not running to record it")
}

// A cleanup the user's stop ended has not failed: the drive is told of no
// reason, so status shows none.
//
// Validates: R-2.4.8
func TestOrchestratorPurgeAndAcknowledgeShortcutChildArtifactsRecordsNoFailureForAStop(t *testing.T) {
	t.Parallel()

	ctx, stop := context.WithCancel(t.Context())
	orch := NewOrchestrator(&OrchestratorConfig{Logger: slog.New(slog.DiscardHandler)})
	orch.artifactCleanup = shortcutChildArtifactCleanupExecutor{
		dataDir: t.TempDir(),
		logger:  orch.logger,
		remove:  func(string) error { return nil },
		deleteUploadSessions: func(string) error {
			stop()
			return ctx.Err()
		},
	}
	told := 0
	err := orch.purgeAndAcknowledgeShortcutChildArtifacts(ctx, []shortcutChildArtifactCleanup{{
		mountID:  config.ChildMountID("personal:parent-example-com", "binding-stop"),
		parentID: "personal:parent-example-com",
		ackRef:   testShortcutChildAckRef(t, "binding-stop"),
	}}, map[mountID]shortcutChildAckHandle{"personal:parent-example-com": &mockEngine{
		ackCleanupFn: func(context.Context, syncshortcut.ShortcutChildArtifactCleanupAck) error {
			told++
			return nil
		},
	}})

	require.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, told)
}

// Validates: R-2.4.8
func TestOrchestratorPurgeAndAcknowledgeShortcutChildArtifactsReturnsEveryFailure(t *testing.T) {
	t.Parallel()

	artifactFailMountID := config.ChildMountID("personal:parent-example-com", "binding-artifact-fail")
	ackFailMountID := config.ChildMountID("personal:parent-example-com", "binding-ack-fail")
	orch := NewOrchestrator(&OrchestratorConfig{
		Logger: slog.New(slog.DiscardHandler),
	})
	orch.artifactCleanup = shortcutChildArtifactCleanupExecutor{
		dataDir: t.TempDir(),
		logger:  orch.logger,
		remove: func(string) error {
			return nil
		},
		deleteUploadSessions: func(mountID string) error {
			if mountID == artifactFailMountID {
				return errors.New("session store unavailable")
			}
			return nil
		},
	}
	cleanups := []shortcutChildArtifactCleanup{
		{
			mountID:     artifactFailMountID,
			parentID:    "personal:parent-example-com",
			ackRef:      testShortcutChildAckRef(t, "binding-artifact-fail"),
			displayName: "ArtifactFail",
		},
		{
			mountID:     ackFailMountID,
			parentID:    "personal:parent-example-com",
			ackRef:      testShortcutChildAckRef(t, "binding-ack-fail"),
			displayName: "AckFail",
		},
	}
	ackers := map[mountID]shortcutChildAckHandle{
		"personal:parent-example-com": &mockEngine{
			ackCleanupFn: func(context.Context, syncshortcut.ShortcutChildArtifactCleanupAck) error {
				return errors.New("parent store temporarily unavailable")
			},
		},
	}

	err := orch.purgeAndAcknowledgeShortcutChildArtifacts(context.Background(), cleanups, ackers)

	require.Error(t, err)
	assert.EqualError(t, err, "removed shortcut ArtifactFail: discard its unfinished uploads: session store unavailable\n"+
		"record how the cleanup of removed shortcut ArtifactFail went: parent store temporarily unavailable\n"+
		"record how the cleanup of removed shortcut AckFail went: parent store temporarily unavailable")
}

// Two removed shared folders finish their last sync in one pass, and the drive asks
// for the cleanup of the first again with that of the second. Each is cleaned up
// once, after both are released.
//
// Validates: R-2.4.8
//
//stress:repeat
func TestRunOnce_CleansUpEachRemovedSharedFolderOnce(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	parent := testStandaloneMount(t, "personal:cleanup-once-example-com", "Parent")
	namespaceID := parent.CanonicalID.String()
	var children []syncshortcut.ShortcutChildRunCommand
	var asked []syncshortcut.ShortcutChildCleanupCommand
	for _, name := range []string{"One", "Two"} {
		child := testChildRecord(t, mountID(namespaceID), "binding-"+name, "Shortcuts/"+name)
		child.Mode = syncshortcut.ShortcutChildRunModeFinalDrain
		children = append(children, child)
		asked = append(asked, syncshortcut.ShortcutChildCleanupCommand{
			ChildMountID: child.ChildMountID, DisplayName: name, AckRef: testShortcutChildAckRef(t, "binding-"+name),
		})
	}

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)
	var steps []string
	orch.artifactCleanup.deleteUploadSessions = func(childMountID string) error {
		i := slices.IndexFunc(asked, func(c syncshortcut.ShortcutChildCleanupCommand) bool { return c.ChildMountID == childMountID })
		steps = append(steps, "clean up "+asked[i].DisplayName)
		return nil
	}
	released, cleaned := 0, 0
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		if req.Mount.kind() != MountKindStandalone {
			return &mockEngine{report: &syncengine.Report{}}, nil
		}
		publish := req.Mount.childWorkSink
		return &mockEngine{
			runOnceFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.RunOptions) (*syncengine.Report, error) {
				publish(processSnapshot(children...))
				return &syncengine.Report{}, nil
			},
			ackDrainFn: func(ctx context.Context, _ syncshortcut.ShortcutChildDrainAck) error {
				released++
				steps = append(steps, "release")
				publish(cleanupRequestSnapshot(asked[:released]...))
				return nil
			},
			ackCleanupFn: func(
				ctx context.Context, _ syncshortcut.ShortcutChildArtifactCleanupAck,
			) error {
				cleaned++
				publish(cleanupRequestSnapshot(asked[cleaned:]...))
				return nil
			},
		}, nil
	}

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})

	require.Len(t, result.Reports, 3)
	assert.Equal(t, []string{"release", "release", "clean up One", "clean up Two"}, steps)
}

// Validates: R-2.4.8
//
// While the sync data of a removed shared folder cannot be deleted, status says so and has
// the cause, of the last try. Once it is deleted there is nothing left to tell.
func TestRunOnce_StatusHasWhyARemovedSharedFolderIsNotCleanedUp(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.cloud.edit(func() { s.cloud.remove(redLink) })
	for _, cause := range []string{"the disk is full", "access denied"} {
		orch := NewOrchestrator(s.cfg)
		orch.artifactCleanup.deleteUploadSessions = func(string) error { return errors.New(cause) }
		orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})

		red := s.view("Red")
		assert.Equal(t, "This shared folder was removed. "+
			"Its local sync data could not be cleaned up yet; the next sync tries again.", red.Reason)
		assert.Equal(t, "discard its unfinished uploads: "+cause, red.Detail)
	}

	s.sync()

	views, err := syncstore.ReadShortcutRootStatusSnapshot(
		s.driveStatePath(), s.cfg.StandaloneMounts[0].CanonicalID.String(), s.cfg.StandaloneMounts[0].SyncRoot)
	require.NoError(t, err)
	require.Len(t, views, 1)
	assert.Equal(t, "Blue", views[0].DisplayName)
}
