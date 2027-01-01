package multisync

import (
	"log/slog"
	"path/filepath"
	gosync "sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctree"

	_ "modernc.org/sqlite"
)

func testCanonicalID(t *testing.T, s string) driveid.CanonicalID {
	t.Helper()

	cid, err := driveid.NewCanonicalID(s)
	require.NoError(t, err)

	return cid
}

func testStandaloneMountIdentity(cid driveid.CanonicalID) MountIdentity {
	return MountIdentity{
		MountID:     cid.String(),
		Kind:        MountKindStandalone,
		CanonicalID: cid,
	}
}

func testShortcutChildAckRef(t *testing.T, bindingItemID string) syncshortcut.ShortcutChildAckRef {
	t.Helper()

	ctx := t.Context()
	const namespaceID = "personal:owner-example-com"
	dbPath := filepath.Join(t.TempDir(), "state.db")
	store, err := syncstore.NewSyncStore(ctx, dbPath, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, store.Close(ctx))
	})

	require.NoError(t, store.ReplaceShortcutRootsForTest(ctx, []syncshortcut.ShortcutRootRecord{{
		NamespaceID: namespaceID, BindingItemID: bindingItemID, Online: syncshortcut.Place{Name: bindingItemID},
		RemoteDriveID: driveid.New("remote-drive"), RemoteItemID: "remote-root", RemoteIsFolder: true,
		LocalPath: bindingItemID, LocalRootIdentity: &synctree.RootIdentity{Device: 1, Inode: 1},
		State: syncshortcut.ShortcutRootStateActive,
	}}))

	snapshot, err := store.ShortcutChildWorkSnapshot(ctx, namespaceID, t.TempDir(), syncdomain.ContentFilterConfig{}, nil)
	require.NoError(t, err)
	require.Len(t, snapshot.RunCommands, 1)
	require.False(t, snapshot.RunCommands[0].AckRef.IsZero())
	return snapshot.RunCommands[0].AckRef
}

// testClock is a manually advanced clock for restart-backoff tests.
type testClock struct {
	mu      gosync.Mutex
	current time.Time
}

func newTestClock() *testClock {
	return &testClock{current: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.current
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.current = c.current.Add(d)
}
