package sync

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

const ownFolderItemID = "own-docs"

// Validates: R-2.4.23
//
// A shared folder added under the name of a folder the user has here never
// takes that folder for its own: everything in it would be uploaded to the
// people the folder is shared with. The drive's own folder that OneDrive
// renamed or deleted is left to the drive's sync, which moves or removes it;
// any other folder with something in it stays until the user moves it.
func TestEngine_ANewSharedFolderNeverTakesAFolderInUse(t *testing.T) {
	t.Parallel()

	friends := graph.Item{ID: "f", Name: "friends.txt", Size: int64(len("mine\n")), QuickXorHash: syncfixture.HashContentQuickXor(t, "mine\n")}
	inBox := friends
	inBox.ParentID = "box"
	box := graph.Item{ID: "box", Name: "box", IsFolder: true}
	deleted := func(item graph.Item) graph.Item {
		return graph.Item{ID: item.ID, IsFolder: item.IsFolder, IsDeleted: true}
	}
	cases := []struct {
		name      string
		synced    string       // where the drive synced the folder at the path; "" is nowhere
		online    string       // where OneDrive has it now; "" is nowhere
		file      string       // an unsynced file in it
		neverRan  bool         // this store has not synced the sync folder yet
		list      []graph.Item // the shared folder's change list; nil is friends alone
		wantState syncshortcut.ShortcutRootState
		says      string
	}{
		{name: "renamed online", synced: "docs", online: "docs-old", file: "new.txt", wantState: syncshortcut.ShortcutRootStateWaiting, says: syncshortcut.WaitsForOwnItem},
		{name: "deleted online", synced: "docs", wantState: syncshortcut.ShortcutRootStateWaiting, says: syncshortcut.WaitsForOwnItem},
		{name: "deleted online with a new file here", synced: "docs", file: "new.txt", wantState: syncshortcut.ShortcutRootStateWaiting, says: syncshortcut.WaitsForOccupant("docs")},
		{name: "an empty folder of the drive moved here", synced: "pics", online: "pics", wantState: syncshortcut.ShortcutRootStateWaiting, says: syncshortcut.WaitsForOccupant("docs")},
		{name: "a folder that never synced", file: "secret.txt", wantState: syncshortcut.ShortcutRootStateWaiting, says: syncshortcut.WaitsForContent("docs", "docs/secret.txt")},
		{name: "an empty folder", wantState: syncshortcut.ShortcutRootStateActive},
		{
			name: "a file that the list deletes later on", file: "friends.txt", list: []graph.Item{friends, deleted(friends)},
			wantState: syncshortcut.ShortcutRootStateWaiting, says: syncshortcut.WaitsForContent("docs", "docs/friends.txt"),
		},
		{
			name: "a file in a folder that the list deletes later on", file: "friends.txt", list: []graph.Item{box, inBox, deleted(box)},
			wantState: syncshortcut.ShortcutRootStateWaiting, says: syncshortcut.WaitsForContent("docs", "docs/friends.txt"),
		},
		{
			name: "a file that the list has again after its delete", file: "friends.txt", list: []graph.Item{friends, deleted(friends), friends},
			wantState: syncshortcut.ShortcutRootStateActive,
		},
		{name: "a rebuilt store", file: "friends.txt", neverRan: true, wantState: syncshortcut.ShortcutRootStateActive},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			eng, syncRoot := newSharedFolderEngine(t, &syncfixture.EngineMockClient{
				GetItemFn: func(context.Context, driveid.ID, string) (*graph.Item, error) { return nil, graph.ErrNotFound },
				ListChildrenRecursiveFn: func(context.Context, driveid.ID, string) ([]graph.Item, error) {
					if tt.list != nil {
						return tt.list, nil
					}

					return []graph.Item{friends}, nil
				},
			})
			dir := filepath.Join(syncRoot, "docs")
			require.NoError(t, os.Mkdir(dir, 0o700))
			if tt.synced != "" {
				ownSyncedFolder(t, eng, "docs", tt.synced, tt.online)
			}
			if !tt.neverRan {
				bindSyncFolder(t, eng)
			}
			if tt.file != "" {
				require.NoError(t, os.WriteFile(filepath.Join(dir, tt.file), []byte("mine\n"), 0o600))
			}
			addSharedFolder(t, eng, "docs")

			placeSharedFolders(t, eng)

			root := onlyShortcutRoot(t, eng)
			assert.Equal(t, tt.wantState, root.State)
			assert.Equal(t, tt.says, root.StateDetail)
			taken := tt.wantState == syncshortcut.ShortcutRootStateActive
			assert.Equal(t, taken, root.LocalRootIdentity != nil && root.Doubt == "", "the folder is taken for the shared one")
			work, err := eng.store.ShortcutChildWorkSnapshot(t.Context(), syncfixture.ShortcutNamespaceTestID, syncRoot, eng.contentFilter, nil)
			require.NoError(t, err)
			assert.Equal(t, taken, len(work.RunCommands) > 0, "the shared folder syncs")
			if tt.file != "" {
				assert.FileExists(t, filepath.Join(dir, tt.file))
			}
		})
	}
}

// ownSyncedFolder records the folder now at name as the drive's own, synced at
// synced; OneDrive has it at online since, or nowhere when that is "".
func ownSyncedFolder(t *testing.T, eng *testEngine, name, synced, online string) {
	t.Helper()

	identity, err := eng.syncTree.FolderIdentity(name)
	require.NoError(t, err)
	seedSyncedState(t, eng.store, t.Context(), []seededItem{{
		Path:             synced,
		ItemID:           ownFolderItemID,
		ItemType:         syncdomain.ItemTypeFolder,
		LocalDevice:      identity.Device,
		LocalInode:       identity.Inode,
		LocalBirthTime:   identity.BirthTime,
		LocalHasIdentity: true,
	}}, "")
	item := syncdomain.ObservedItem{
		ItemID: ownFolderItemID, Name: online, ItemType: syncdomain.ItemTypeFolder,
	}
	if online == "" {
		item.Name, item.IsDeleted = synced, true
	}
	require.NoError(t, syncstoretest.CommitObservation(t.Context(), eng.store, []syncdomain.ObservedItem{item}, "", eng.driveID))
}

// bindSyncFolder records the sync folder as scanned, as every sync does.
func bindSyncFolder(t *testing.T, eng *testEngine) {
	t.Helper()

	identity, err := eng.syncTree.RootIdentity()
	require.NoError(t, err)
	_, err = eng.store.CommitLocalSnapshot(t.Context(), &syncstore.LocalSnapshotCommit{Bind: &identity})
	require.NoError(t, err)
}

// addSharedFolder records a shared folder new at name, with no local folder yet.
func addSharedFolder(t *testing.T, eng *testEngine, name string) {
	t.Helper()

	recordSharedFolders(t, eng, sharedFolderAt("binding-1", name, nil))
}
