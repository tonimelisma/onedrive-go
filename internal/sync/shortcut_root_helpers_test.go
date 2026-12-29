package sync

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// newSharedFolderEngine is a drive that may hold shortcuts to shared folders.
func newSharedFolderEngine(t *testing.T, client *syncfixture.EngineMockClient) (*testEngine, string) {
	t.Helper()

	return newTestEngineInDirWith(t, t.Context(), client, t.TempDir(), withTestShortcutNamespace)
}

// sharedFolderAt is a shared folder whose shortcut is at the top under name and
// whose folder here, when it has one, has identity and is there too.
func sharedFolderAt(binding, name string, identity *synctree.RootIdentity) syncshortcut.ShortcutRootRecord {
	record := syncshortcut.ShortcutRootRecord{
		NamespaceID:       syncfixture.ShortcutNamespaceTestID,
		BindingItemID:     binding,
		RemoteDriveID:     driveid.New("drive-" + binding),
		RemoteItemID:      "target-" + binding,
		RemoteIsFolder:    true,
		Online:            syncshortcut.Place{Name: name},
		LocalRootIdentity: identity,
		State:             syncshortcut.ShortcutRootStateActive,
	}
	if identity != nil {
		record.LocalPath, record.Agreed = name, record.Online
	}

	return record
}

// recordSharedFolders makes records the shared folders the engine knows, in a sync
// folder that its store knows.
func recordSharedFolders(t *testing.T, eng *testEngine, records ...syncshortcut.ShortcutRootRecord) {
	t.Helper()

	bindSyncFolder(t, eng)
	require.NoError(t, eng.store.ReplaceShortcutRootsForTest(t.Context(), records))
}

// haveSharedFolder gives the engine one shared folder in state, whose folder
// here, empty, is at name.
func haveSharedFolder(
	t *testing.T, eng *testEngine, syncRoot, name string, state syncshortcut.ShortcutRootState,
) syncshortcut.ShortcutRootRecord {
	t.Helper()

	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, name), 0o700))
	identity, err := eng.syncTree.FolderIdentity(name)
	require.NoError(t, err)
	record := sharedFolderAt("binding-1", name, &identity)
	record.State = state
	recordSharedFolders(t, eng, record)

	return record
}

// placeSharedFolders is what every sync does for the shared folders before it
// plans: it scans the sync folder, saves what it saw and puts each one's
// folder and shortcut where they belong. The delete-safety hold then lets the
// shortcuts of deleted folders go. It reports whether a record changed.
func placeSharedFolders(t *testing.T, eng *testEngine) bool {
	t.Helper()

	before, err := eng.store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	flow := newEngineFlow(eng.flowInputs())
	_, gone, err := flow.refreshAndCommitLocalCurrentState(t.Context())
	require.NoError(t, err)
	scan := placementScan{gone: gone}
	deleted, _, err := flow.shortcuts.deletedHere(t.Context(), scan)
	require.NoError(t, err)
	if len(deleted) > 0 {
		scan.judge(deleted, nil)
		_, err = flow.placeSharedFolders(t.Context(), scan, true)
		require.NoError(t, err)
	}
	after, err := eng.store.ListShortcutRoots(t.Context())
	require.NoError(t, err)

	return !assert.ObjectsAreEqual(before, after)
}

func onlyShortcutRoot(t *testing.T, eng *testEngine) syncshortcut.ShortcutRootRecord {
	t.Helper()

	roots, err := eng.store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	require.Len(t, roots, 1)

	return roots[0]
}

func sharedFolderRecord(t *testing.T, eng *testEngine, binding string) syncshortcut.ShortcutRootRecord {
	t.Helper()

	roots, err := eng.store.ListShortcutRoots(t.Context())
	require.NoError(t, err)
	for i := range roots {
		if roots[i].BindingItemID == binding {
			return roots[i]
		}
	}
	require.Failf(t, "no record", "shared folder %s", binding)

	return syncshortcut.ShortcutRootRecord{}
}

// acknowledgeFinalSync says, as the orchestrator does, that a removed shared
// folder's last changes have synced, and returns what is then to be done.
func acknowledgeFinalSync(t *testing.T, eng *testEngine, binding string) (syncshortcut.ShortcutChildWorkSnapshot, error) {
	t.Helper()

	record := sharedFolderRecord(t, eng, binding)
	err := eng.AcknowledgeChildFinalDrain(t.Context(), syncshortcut.ShortcutChildDrainAck{
		Ref: syncshortcut.NewShortcutChildAckRefForTest(&record),
	})
	if err != nil {
		return syncshortcut.ShortcutChildWorkSnapshot{}, fmt.Errorf("acknowledge final sync: %w", err)
	}

	return eng.shortcutRoots().readChildWork(t.Context())
}

// sharedFolderClient records what the engine asks OneDrive to do with
// shortcuts.
type sharedFolderClient struct {
	deleted []string
	moved   []shortcutMove
}

type shortcutMove struct{ itemID, parentID, name string }

// client answers as OneDrive does and records what it was asked, on the
// shortcuts' own drive.
func (c *sharedFolderClient) client(t *testing.T) *syncfixture.EngineMockClient {
	t.Helper()

	return &syncfixture.EngineMockClient{
		MoveItemFn: func(_ context.Context, driveID driveid.ID, itemID, parentID, name string) (*graph.Item, error) {
			assert.Equal(t, testThrottleDriveID(), driveID)
			c.moved = append(c.moved, shortcutMove{itemID: itemID, parentID: parentID, name: name})

			return &graph.Item{ID: itemID, Name: name, ParentID: cmp.Or(parentID, "root")}, nil
		},
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			switch {
			case itemID == syncexec.GraphRootID:
				return &graph.Item{ID: "root", IsRoot: true}, nil
			case strings.HasPrefix(itemID, "binding-"):
				return &graph.Item{ID: itemID}, nil
			default:
				return nil, graph.ErrNotFound
			}
		},
		DeleteItemFn: func(_ context.Context, driveID driveid.ID, itemID string) error {
			assert.Equal(t, testThrottleDriveID(), driveID)
			c.deleted = append(c.deleted, itemID)

			return nil
		},
	}
}
