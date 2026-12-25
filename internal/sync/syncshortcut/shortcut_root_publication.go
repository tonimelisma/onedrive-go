package syncshortcut

import (
	"path"
	"path/filepath"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

func ShortcutChildWorkSnapshotFromRootsWithParentRoot(
	namespaceID string,
	parentSyncRoot string,
	parentContentFilter syncdomain.ContentFilterConfig,
	roots []ShortcutRootRecord,
) ShortcutChildWorkSnapshot {
	snapshot := ShortcutChildWorkSnapshot{
		NamespaceID: namespaceID,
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
		if metadata.runMode == "" || root.LocalRootIdentity == nil || SyncedBy(roots, i) != nil {
			continue
		}
		childFilter, visible := shortcutChildContentFilter(parentContentFilter, root.LocalPath)
		if !visible {
			continue
		}
		child := ShortcutChildRunCommand{
			ChildMountID: config.ChildMountID(namespaceID, root.ID()),
			DisplayName:  path.Base(root.LocalPath),
			Engine: ShortcutChildEngineSpec{
				LocalRoot:         shortcutLocalRoot(parentSyncRoot, root.LocalPath),
				RemoteDriveID:     root.RemoteDriveID.String(),
				RemoteItemID:      root.RemoteItemID,
				LocalRootIdentity: root.LocalRootIdentity,
				OtherFolders:      otherFolders(roots, i),
				ContentFilter:     childFilter,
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
	_, visible := shortcutChildContentFilter(parentFilter, localPath)
	return !visible
}

func shortcutChildContentFilter(
	parentFilter syncdomain.ContentFilterConfig, rootPath string,
) (syncdomain.ContentFilterConfig, bool) {
	rootPath = syncdomain.NormalizeContentFilterPath(rootPath)
	if rootPath == "" || rootPath == "." {
		return syncdomain.CloneContentFilterConfig(parentFilter), true
	}

	if !syncdomain.NewContentFilter(parentFilter).Visible(rootPath, syncdomain.ItemTypeFolder) {
		return syncdomain.ContentFilterConfig{}, false
	}

	childFilter := syncdomain.ContentFilterConfig{
		IgnoredDirs:      childIgnoredDirs(parentFilter.IgnoredDirs, rootPath),
		IncludedDirs:     childIncludedDirs(parentFilter.IncludedDirs, rootPath),
		IgnoredPaths:     childIgnoredPaths(parentFilter.IgnoredPaths, rootPath),
		IgnoreDotfiles:   parentFilter.IgnoreDotfiles,
		IgnoreJunkFiles:  parentFilter.IgnoreJunkFiles,
		FollowSymlinks:   parentFilter.FollowSymlinks,
		CrossFilesystems: parentFilter.CrossFilesystems,
	}
	return childFilter, true
}

func childIgnoredDirs(parentIgnoredDirs []string, rootPath string) []string {
	kept := make([]string, 0, len(parentIgnoredDirs))
	for _, ignoredDir := range parentIgnoredDirs {
		ignoredDir = syncdomain.NormalizeContentFilterPath(ignoredDir)
		if ignoredDir == "" || ignoredDir == "." {
			continue
		}
		if childPath, ok := trimContentFilterPathBelowRoot(rootPath, ignoredDir); ok && childPath != "." {
			kept = appendUniqueFilterPath(kept, childPath)
		}
	}
	return kept
}

func childIncludedDirs(parentIncludedDirs []string, rootPath string) []string {
	if len(parentIncludedDirs) == 0 {
		return nil
	}

	kept := make([]string, 0, len(parentIncludedDirs))
	for _, includedDir := range parentIncludedDirs {
		includedDir = syncdomain.NormalizeContentFilterPath(includedDir)
		if includedDir == "" || includedDir == "." {
			continue
		}
		if includedDir == rootPath || syncdomain.IsAncestorPath(includedDir, rootPath) {
			return nil
		}
		if childPath, ok := trimContentFilterPathBelowRoot(rootPath, includedDir); ok && childPath != "." {
			kept = appendUniqueFilterPath(kept, childPath)
		}
	}
	return kept
}

func childIgnoredPaths(parentIgnoredPaths []string, rootPath string) []string {
	kept := make([]string, 0, len(parentIgnoredPaths))
	rootParts := strings.Split(rootPath, "/")
	for _, ignoredPath := range parentIgnoredPaths {
		ignoredPath = syncdomain.NormalizeContentFilterPath(ignoredPath)
		if ignoredPath == "" || ignoredPath == "." {
			continue
		}
		if !strings.Contains(ignoredPath, "/") {
			kept = appendUniqueFilterPath(kept, ignoredPath)
			continue
		}
		if childPath, ok := trimContentFilterPathBelowRoot(rootPath, ignoredPath); ok && childPath != "." {
			kept = appendUniqueFilterPath(kept, childPath)
			continue
		}
		if childPattern, ok := slashGlobBelow(ignoredPath, rootParts); ok && childPattern != "." {
			kept = appendUniqueFilterPath(kept, childPattern)
		}
	}
	return kept
}

func trimContentFilterPathBelowRoot(rootPath string, path string) (string, bool) {
	rootPath = syncdomain.NormalizeContentFilterPath(rootPath)
	path = syncdomain.NormalizeContentFilterPath(path)
	switch {
	case path == rootPath:
		return ".", true
	case syncdomain.IsAncestorPath(rootPath, path):
		return strings.TrimPrefix(path, rootPath+"/"), true
	default:
		return "", false
	}
}

func slashGlobBelow(pattern string, rootParts []string) (string, bool) {
	patternParts := strings.Split(pattern, "/")
	if len(patternParts) <= len(rootParts) {
		return "", false
	}
	for i, rootPart := range rootParts {
		matched, err := filepath.Match(patternParts[i], rootPart)
		if err != nil || !matched {
			return "", false
		}
	}
	return strings.Join(patternParts[len(rootParts):], "/"), true
}

func appendUniqueFilterPath(paths []string, path string) []string {
	for _, existing := range paths {
		if existing == path {
			return paths
		}
	}
	return append(paths, path)
}

// shortcutLocalRoot is a shortcut root's folder under the parent sync root,
// empty when either is.
func shortcutLocalRoot(parentSyncRoot string, localPath string) string {
	if parentSyncRoot == "" || localPath == "" {
		return ""
	}
	return filepath.Join(parentSyncRoot, filepath.FromSlash(localPath))
}
