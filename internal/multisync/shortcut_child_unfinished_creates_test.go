package multisync

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// A client that dies while it uploads a new file into a shared folder leaves
// an empty file with the people who share it. When the shared folder is then
// removed here, no later sync finishes that upload, so the cleanup removes
// the empty file, through the account of the drive it was synced in, before
// it deletes the records that say whose it is. While OneDrive cannot be
// reached it keeps them and tries again.
//
// Validates: R-2.4.24
func TestShortcutCleanupRemovesTheEmptyFileOfAnUnfinishedUpload(t *testing.T) {
	const parent = "personal:user-example-com"
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	down := true
	var requests, deleted []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.Path)
		switch {
		case down:
			w.WriteHeader(http.StatusBadRequest)
		case r.Method == http.MethodDelete:
			deleted = append(deleted, r.Header.Get("If-Match"))
			w.WriteHeader(http.StatusNoContent)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, err := w.Write([]byte(`{"id":"left-empty","name":"new.txt","size":0,"eTag":"e1","file":{},"parentReference":{"id":"root","driveId":"00000000000000ff"}}`))
			assert.NoError(t, err)
		}
	}))
	t.Cleanup(server.Close)

	cfg := testOrchestratorConfig(t, testStandaloneMount(t, parent, "Drive"))
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	cfg.Runtime.GraphBaseURL = server.URL
	cfg.DataDir = config.DefaultDataDir()
	orch := NewOrchestrator(cfg)

	childMountID := config.ChildMountID(parent, "binding-unfinished")
	statePath := config.MountStatePathForDataDir(cfg.DataDir, childMountID)
	writeKilledUploadStore(t, statePath)
	cleanups, err := shortcutChildArtifactCleanups(map[mountID]syncshortcut.ShortcutChildWorkSnapshot{
		parent: {CleanupCommands: []syncshortcut.ShortcutChildCleanupCommand{{
			ChildMountID: childMountID, DisplayName: "Team", RemoteDriveID: "00000000000000ff",
			AckRef: testShortcutChildAckRef(t, "binding-unfinished"),
		}}},
	})
	require.NoError(t, err)
	ackers := map[mountID]shortcutChildAckHandle{parent: mockShortcutChildAckHandle{
		ackCleanupFn: func(context.Context, syncshortcut.ShortcutChildArtifactCleanupAck) (syncshortcut.ShortcutChildWorkSnapshot, error) {
			return syncshortcut.ShortcutChildWorkSnapshot{}, nil
		},
	}}
	purge := func() error {
		return orch.purgeShortcutChildArtifactsForDecisions(t.Context(),
			&runtimeWorkSet{CleanupChildren: cleanups}, ackers, newParentChildWorkSnapshots())
	}

	err = purge()
	require.ErrorContains(t, err, "clean up its unfinished uploads")
	assertShortcutCleanupClass(t, err, shortcutChildArtifactCleanupRemoteFileFailure)
	assert.FileExists(t, statePath, "the records stay until the empty file is gone")

	down, requests = false, nil
	require.NoError(t, purge())
	assert.Equal(t, []string{
		"GET /drives/00000000000000ff/items/left-empty", "DELETE /drives/00000000000000ff/items/left-empty",
	}, requests)
	assert.Equal(t, []string{"e1"}, deleted, "removed only as the empty file that was read")
	assert.NoFileExists(t, statePath)
}

// writeKilledUploadStore leaves at statePath the store of a client killed
// after it made the empty item of new.txt and before it sent its content: the
// file family as it stood then, its last writes in the write-ahead log.
func writeKilledUploadStore(t *testing.T, statePath string) {
	t.Helper()

	livePath := filepath.Join(t.TempDir(), "state.db")
	store, err := syncstore.NewSyncStore(t.Context(), livePath, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	left := &syncdomain.PendingCreate{Path: "new.txt", ItemID: "left-empty", ParentID: "root"}
	if store.ByItem() {
		require.NoError(t, store.SeedCreateForTest(t.Context(), left))
	} else {
		require.NoError(t, store.RecordPendingCreate(t.Context(), left))
	}
	db, err := sql.Open(syncstore.SqliteDriverName, syncstore.SqliteFileURI(livePath, nil))
	require.NoError(t, err)
	_, err = db.ExecContext(t.Context(), `INSERT INTO local_state (path, item_type, size) VALUES ('new.txt', 'file', 5)`)
	require.NoError(t, err)
	if store.ByItem() {
		_, err = db.ExecContext(t.Context(), `UPDATE items SET l_size = 5`)
		require.NoError(t, err)
	}

	require.NoError(t, os.MkdirAll(filepath.Dir(statePath), 0o700))
	copied := config.StateDBFamily(statePath)
	for i, live := range config.StateDBFamily(livePath) {
		content, readErr := os.ReadFile(live) //nolint:gosec // the test's own store
		if os.IsNotExist(readErr) {
			continue
		}
		require.NoError(t, readErr)
		require.NoError(t, os.WriteFile(copied[i], content, 0o600)) //nolint:gosec // both paths are in this test's own directory
	}
	require.NoError(t, db.Close())
	require.NoError(t, store.Close(context.Background()))
}
