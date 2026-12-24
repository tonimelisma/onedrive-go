package syncshortcut

import (
	"path"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// ShortcutRootState is the parent-engine-owned lifecycle state for a shortcut
// alias root in the parent sync namespace. It is not child content retry state.
type ShortcutRootState string

const (
	ShortcutRootStateActive                     ShortcutRootState = "active"
	ShortcutRootStateTargetUnavailable          ShortcutRootState = "target_unavailable"
	ShortcutRootStateLocalRootUnavailable       ShortcutRootState = "local_root_unavailable"
	ShortcutRootStateBlockedPath                ShortcutRootState = "blocked_path"
	ShortcutRootStateRenameAmbiguous            ShortcutRootState = "rename_ambiguous"
	ShortcutRootStateAliasMutationBlocked       ShortcutRootState = "alias_mutation_blocked"
	ShortcutRootStateRemovedFinalDrain          ShortcutRootState = "removed_final_drain"
	ShortcutRootStateRemovedReleasePending      ShortcutRootState = "removed_release_pending"
	ShortcutRootStateRemovedCleanupBlocked      ShortcutRootState = "removed_cleanup_blocked"
	ShortcutRootStateRemovedChildCleanupPending ShortcutRootState = "removed_child_cleanup_pending"
	ShortcutRootStateDuplicateTarget            ShortcutRootState = "duplicate_target"
	ShortcutRootStateOwnFolderLeaving           ShortcutRootState = "own_folder_leaving"
	ShortcutRootStateOtherFolderLeaving         ShortcutRootState = "other_folder_leaving"
)

// ShortcutRootRecord is the persisted parent namespace truth for one shortcut
// placeholder observed by the parent engine.
type ShortcutRootRecord struct {
	NamespaceID       string
	BindingItemID     string
	RelativeLocalPath string
	LocalAlias        string
	RemoteDriveID     driveid.ID
	RemoteItemID      string
	RemoteIsFolder    bool
	State             ShortcutRootState
	ProtectedPaths    []string
	BlockedDetail     string
	LocalRootIdentity *synctree.FileIdentity
}

func ProtectedRootsForShortcutRoots(records []ShortcutRootRecord, namespaceID string) []ProtectedRoot {
	protectedRoots := make([]ProtectedRoot, 0)
	for i := range records {
		record := NormalizeShortcutRootRecord(&records[i])
		if record.NamespaceID != "" && record.NamespaceID != namespaceID {
			continue
		}
		for _, protectedPath := range shortcutRootKeptPaths(&record) {
			protectedRoot := ProtectedRoot{
				Path:           protectedPath,
				BindingID:      record.BindingItemID,
				RemoteDriveID:  record.RemoteDriveID,
				RemoteItemID:   record.RemoteItemID,
				RemoteIsFolder: record.RemoteIsFolder,
			}
			if record.LocalRootIdentity != nil {
				protectedRoot.Device = record.LocalRootIdentity.Device
				protectedRoot.Inode = record.LocalRootIdentity.Inode
				protectedRoot.BirthTime = record.LocalRootIdentity.BirthTime
				protectedRoot.HasIdentity = true
			}
			protectedRoots = append(protectedRoots, protectedRoot)
		}
	}
	return protectedRoots
}

// shortcutRootKeptPaths is the paths a normalized record keeps from the parent
// drive's own sync. One that waits for the drive's own folder to leave its path
// leaves that path to the drive, and keeps the others its folder may be at.
func shortcutRootKeptPaths(record *ShortcutRootRecord) []string {
	if record.State == ShortcutRootStateOwnFolderLeaving {
		return slices.DeleteFunc(slices.Clone(record.ProtectedPaths), func(kept string) bool {
			return kept == NormalizedProtectedRootPath(record.RelativeLocalPath)
		})
	}
	if !shortcutRootStateKeepsProtectedPaths(record.State) {
		return nil
	}

	return record.ProtectedPaths
}

// ShortcutRootWaitsForOwnFolder reports whether one of records waits for the
// parent drive's own folder to leave its path.
func ShortcutRootWaitsForOwnFolder(records []ShortcutRootRecord) bool {
	return slices.ContainsFunc(records, func(record ShortcutRootRecord) bool {
		return record.State == ShortcutRootStateOwnFolderLeaving
	})
}

func shortcutRootStateKeepsProtectedPaths(state ShortcutRootState) bool {
	metadata, ok := shortcutRootLifecycleMetadataFor(state)
	return ok && metadata.protectsPath
}

func NormalizeShortcutRootRecord(record *ShortcutRootRecord) ShortcutRootRecord {
	normalized := *record
	if normalized.LocalAlias == "" && normalized.RelativeLocalPath != "" {
		normalized.LocalAlias = path.Base(normalized.RelativeLocalPath)
	}
	normalized.ProtectedPaths = protectedPathsForShortcutRoot(normalized.RelativeLocalPath, normalized.ProtectedPaths)
	if normalized.State == "" {
		normalized.State = ShortcutRootStateActive
	}
	if normalized.State == ShortcutRootStateRemovedChildCleanupPending {
		normalized.ProtectedPaths = nil
		normalized.LocalRootIdentity = nil
		return normalized
	}
	return normalized
}

func protectedPathsForShortcutRoot(relativeLocalPath string, paths []string) []string {
	unique := make(map[string]struct{}, len(paths)+1)
	result := make([]string, 0, len(paths)+1)
	add := func(value string) {
		normalized := NormalizedProtectedRootPath(value)
		if normalized == "" {
			return
		}
		if _, exists := unique[normalized]; exists {
			return
		}
		unique[normalized] = struct{}{}
		result = append(result, normalized)
	}
	add(relativeLocalPath)
	for _, protectedPath := range paths {
		add(protectedPath)
	}
	return result
}

func shortcutRootRecordsEqual(a, b *ShortcutRootRecord) bool {
	if b == nil {
		return false
	}
	normalizedA := NormalizeShortcutRootRecord(a)
	normalizedB := NormalizeShortcutRootRecord(b)
	if normalizedA.NamespaceID != normalizedB.NamespaceID ||
		normalizedA.BindingItemID != normalizedB.BindingItemID ||
		normalizedA.RelativeLocalPath != normalizedB.RelativeLocalPath ||
		normalizedA.LocalAlias != normalizedB.LocalAlias ||
		normalizedA.RemoteDriveID.String() != normalizedB.RemoteDriveID.String() ||
		normalizedA.RemoteItemID != normalizedB.RemoteItemID ||
		normalizedA.RemoteIsFolder != normalizedB.RemoteIsFolder ||
		normalizedA.State != normalizedB.State ||
		normalizedA.BlockedDetail != normalizedB.BlockedDetail ||
		!slices.Equal(normalizedA.ProtectedPaths, normalizedB.ProtectedPaths) {
		return false
	}
	return shortcutRootIdentitiesEqual(normalizedA.LocalRootIdentity, normalizedB.LocalRootIdentity)
}

func shortcutRootIdentitiesEqual(a, b *synctree.FileIdentity) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return synctree.SameIdentity(*a, *b)
}
