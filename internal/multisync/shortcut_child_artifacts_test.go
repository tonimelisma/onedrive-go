package multisync

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// Validates: R-2.4.8
func TestPurgeShortcutChildArtifacts_IgnoresExplicitMountID(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	mountID := "business:user-example-com"
	statePath := config.MountStatePath(mountID)
	require.NoError(t, os.MkdirAll(filepath.Dir(statePath), 0o700))
	require.NoError(t, os.WriteFile(statePath, []byte("state"), 0o600))
	require.NoError(t, config.UpdateCatalog(t.Context(), func(catalog *config.Catalog) error {
		catalog.Drives[mountID] = config.CatalogDrive{CanonicalID: mountID}
		return nil
	}))

	executor := newShortcutChildArtifactCleanupExecutor(slog.New(slog.DiscardHandler), config.DefaultDataDir(), nil)
	err := executor.purge(context.Background(), shortcutChildArtifactScope{mountID: mountID})

	require.NoError(t, err)
	assert.FileExists(t, statePath)
	catalog, err := config.LoadCatalog()
	require.NoError(t, err)
	assert.Contains(t, catalog.Drives, mountID)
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

	err := executor.purge(context.Background(), shortcutChildArtifactScope{mountID: childMountID})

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

	err = executor.purge(t.Context(), shortcutChildArtifactScope{mountID: childMountID})
	require.ErrorIs(t, err, syncengine.ErrSyncStoreInUse)
	assert.Empty(t, touched, "nothing of a child whose store is in use is cleaned up")

	require.NoError(t, release())
	require.NoError(t, executor.purge(t.Context(), shortcutChildArtifactScope{mountID: childMountID}))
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

	err := executor.purge(context.Background(), shortcutChildArtifactScope{mountID: childMountID})

	require.Error(t, err)
	assert.Contains(t, err.Error(), "discard its unfinished uploads")
	assert.Contains(t, err.Error(), "session store unavailable")
}

// Validates: R-2.4.8
func TestOrchestratorPurgeAndAcknowledgeShortcutChildArtifactsUsesInjectedExecutor(t *testing.T) {
	t.Parallel()

	childMountID := config.ChildMountID("personal:parent-example-com", "binding-cleanup")
	var removed []string
	var sessions []shortcutChildArtifactScope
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
			sessions = append(sessions, shortcutChildArtifactScope{mountID: mountID})
			return nil
		},
	}
	cleanups := []shortcutChildArtifactCleanup{{
		mountID:     childMountID,
		namespaceID: "personal:parent-example-com",
		ackRef:      testShortcutChildAckRef(t, "binding-cleanup"),
		displayName: "Shortcut",
	}}
	ackers := map[mountID]shortcutChildAckHandle{
		"personal:parent-example-com": mockShortcutChildAckHandle{
			ackCleanupFn: func(_ context.Context, ack syncshortcut.ShortcutChildArtifactCleanupAck) (syncshortcut.ShortcutChildWorkSnapshot, error) {
				assert.False(t, ack.Ref.IsZero())
				acked = append(acked, "ack")
				return syncshortcut.ShortcutChildWorkSnapshot{}, nil
			},
		},
	}

	err := orch.purgeAndAcknowledgeShortcutChildArtifacts(context.Background(), cleanups, ackers, newParentChildWorkSnapshots())

	require.NoError(t, err)
	assert.Len(t, removed, 4)
	require.Len(t, sessions, 1)
	assert.Equal(t, childMountID, sessions[0].mountID)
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
		mountID:     childMountID,
		namespaceID: "personal:parent-example-com",
		ackRef:      testShortcutChildAckRef(t, "binding-ack-fail"),
	}}
	ackers := map[mountID]shortcutChildAckHandle{
		"personal:parent-example-com": mockShortcutChildAckHandle{
			ackCleanupFn: func(context.Context, syncshortcut.ShortcutChildArtifactCleanupAck) (syncshortcut.ShortcutChildWorkSnapshot, error) {
				return syncshortcut.ShortcutChildWorkSnapshot{}, errors.New("parent store temporarily unavailable")
			},
		},
	}

	err := orch.purgeAndAcknowledgeShortcutChildArtifacts(context.Background(), cleanups, ackers, newParentChildWorkSnapshots())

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
		mountID:     childMountID,
		namespaceID: "personal:parent-example-com",
		ackRef:      testShortcutChildAckRef(t, "binding-no-ack"),
	}}

	err := orch.purgeAndAcknowledgeShortcutChildArtifacts(context.Background(), cleanups, nil, newParentChildWorkSnapshots())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "parent mount personal:parent-example-com is unavailable for child artifact cleanup acknowledgement")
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
			namespaceID: "personal:parent-example-com",
			ackRef:      testShortcutChildAckRef(t, "binding-artifact-fail"),
			displayName: "ArtifactFail",
		},
		{
			mountID:     ackFailMountID,
			namespaceID: "personal:parent-example-com",
			ackRef:      testShortcutChildAckRef(t, "binding-ack-fail"),
			displayName: "AckFail",
		},
	}
	ackers := map[mountID]shortcutChildAckHandle{
		"personal:parent-example-com": mockShortcutChildAckHandle{
			ackCleanupFn: func(context.Context, syncshortcut.ShortcutChildArtifactCleanupAck) (syncshortcut.ShortcutChildWorkSnapshot, error) {
				return syncshortcut.ShortcutChildWorkSnapshot{}, errors.New("parent store temporarily unavailable")
			},
		},
	}

	err := orch.purgeAndAcknowledgeShortcutChildArtifacts(context.Background(), cleanups, ackers, newParentChildWorkSnapshots())

	require.Error(t, err)
	assert.EqualError(t, err, "removed shortcut ArtifactFail: discard its unfinished uploads: session store unavailable\n"+
		"acknowledge child artifact cleanup for mount "+ackFailMountID+": parent store temporarily unavailable")
}
