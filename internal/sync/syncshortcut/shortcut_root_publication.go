package syncshortcut

import (
	"cmp"
	"path"
	"path/filepath"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// ShortcutChildWorkSnapshotFromRootsWithParentRoot is the child work that roots declare.
// toMake is the shared folders, by record ID, whose folder here a sync would make and a
// preview does not: their run command has no folder identity.
func ShortcutChildWorkSnapshotFromRootsWithParentRoot(
	namespaceID string,
	parentSyncRoot string,
	parentContentFilter syncdomain.ContentFilterConfig,
	roots []ShortcutRootRecord,
	toMake map[string]bool,
) ShortcutChildWorkSnapshot {
	snapshot := ShortcutChildWorkSnapshot{
		RunCommands: make([]ShortcutChildRunCommand, 0, len(roots)),
	}
	for i := range roots {
		root := NormalizeShortcutRootRecord(&roots[i])
		if root.NamespaceID != "" && root.NamespaceID != namespaceID {
			continue
		}
		metadata := shortcutRootLifecycleMetadataTable()[root.State]
		if root.State == ShortcutRootStateRemovedChildCleanupPending {
			childMountID := config.ChildMountID(namespaceID, root.ID())
			snapshot.CleanupCommands = append(snapshot.CleanupCommands, ShortcutChildCleanupCommand{
				ChildMountID:  childMountID,
				DisplayName:   root.Online.Name,
				RemoteDriveID: root.RemoteDriveID.String(),
				AckRef:        newShortcutChildAckRef(root.ID()),
			})
			continue
		}
		if metadata.runMode == "" || root.LocalRootIdentity == nil && !toMake[root.ID()] || SyncedBy(roots, i) != nil {
			continue
		}
		if ShortcutRootExcludedByContentFilter(parentContentFilter, root.LocalPath) {
			continue
		}
		child := ShortcutChildRunCommand{
			ChildMountID: config.ChildMountID(namespaceID, root.ID()),
			DisplayName:  path.Base(cmp.Or(root.NamedPath(), root.LocalPath)),
			Engine: ShortcutChildEngineSpec{
				DriveRoot:         parentSyncRoot,
				LocalRoot:         shortcutLocalRoot(parentSyncRoot, root.LocalPath),
				RemoteDriveID:     root.RemoteDriveID.String(),
				RemoteItemID:      root.RemoteItemID,
				LocalRootIdentity: root.LocalRootIdentity,
				OtherFolders:      otherFolders(roots, i),
				ContentFilter:     parentContentFilter.In(root.LocalPath),
			},
			Mode:   metadata.runMode,
			AckRef: newShortcutChildAckRef(root.ID()),
		}
		snapshot.RunCommands = append(snapshot.RunCommands, child)
	}
	return snapshot
}

// otherFolders is the known folders of the shared folders beside the i-th.
func otherFolders(roots []ShortcutRootRecord, i int) []synctree.RootIdentity {
	var others []synctree.RootIdentity
	for j := range roots {
		if j != i && roots[j].LocalRootIdentity != nil {
			others = append(others, *roots[j].LocalRootIdentity)
		}
	}

	return others
}

// ShortcutRootExcludedByContentFilter reports whether the parent's content
// filter hides a shortcut's local path. A path the user's filters exclude is
// not touched: the shortcut gets no child run, no local folder and no local
// lifecycle step, and an existing folder there is left as it is. The child
// work publication and the parent's local lifecycle both ask this one rule.
func ShortcutRootExcludedByContentFilter(parentFilter syncdomain.ContentFilterConfig, localPath string) bool {
	return !syncdomain.NewContentFilter(parentFilter).Visible(localPath, syncdomain.ItemTypeFolder)
}

// shortcutLocalRoot is a shortcut root's folder under the parent sync root,
// empty when either is.
func shortcutLocalRoot(parentSyncRoot string, localPath string) string {
	if parentSyncRoot == "" || localPath == "" {
		return ""
	}
	return filepath.Join(parentSyncRoot, filepath.FromSlash(localPath))
}
