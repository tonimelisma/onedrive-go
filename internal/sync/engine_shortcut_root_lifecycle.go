package sync

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// shortcutRoots owns the shortcut roots below this mount: their rows in the
// store, their folders in the sync tree, and the child-work
// snapshot it publishes to the multisync orchestrator. The watch loop, a
// one-shot pass and the orchestrator's ack handle (on its own goroutine) all
// enter it, so it touches only the store, the protected-root set (which
// guards itself), the sync tree and values fixed at construction. Each record
// changes in the store by itself, and only from what was read
// (recordRootChange), so neither goroutine undoes the other's change.
type shortcutRoots struct {
	store         *syncstore.SyncStore
	syncTree      *synctree.Root
	syncRoot      string
	roots         *protectedRootSet
	items         ItemClient
	driveID       driveid.ID
	namespaceID   string
	sink          syncshortcut.ShortcutChildWorkSink
	contentFilter syncdomain.ContentFilterConfig
	// changes and lister list a shared folder, to know its folder here by what is in it.
	changes   FolderDeltaFetcher
	lister    RecursiveLister
	nameRules syncdomain.LocalObservationRules
	// dataDir holds the shared folders' own stores.
	dataDir string
	// mode is the run's: which side it may change.
	mode   syncdomain.SyncMode
	logger *slog.Logger
	// preview is set in a dry run, which puts nothing anywhere.
	preview *placementPreview
}

// shortcutRoots is the engine's shortcut roots as configured now. A run takes
// them once (flowInputs); the ack handle takes them per acknowledgement.
func (e *Engine) shortcutRoots() *shortcutRoots {
	return &shortcutRoots{
		store:         e.store,
		syncTree:      e.syncTree,
		syncRoot:      e.syncRoot,
		roots:         e.protectedRoots,
		items:         e.itemsClient,
		driveID:       e.driveID,
		namespaceID:   e.shortcutNamespaceID,
		sink:          e.shortcutChildWorkSink,
		contentFilter: e.contentFilter,
		lister:        e.recursiveLister,
		changes:       e.folderDelta,
		nameRules:     e.localRules,
		dataDir:       e.dataDir,
		mode:          syncdomain.SyncMode(e.syncMode.Load()),
		logger:        e.logger,
	}
}

// notPreviewed is the shared folders of which a preview does not say all, each with the
// reason, in the words of status: what holds one up, until the rest of the sync has run or for
// good.
func (s *shortcutRoots) notPreviewed(ctx context.Context) ([]NotPreviewed, error) {
	records, err := s.store.ListShortcutRoots(ctx)
	if err != nil {
		return nil, fmt.Errorf("sync: read what a preview cannot say of the shared folders: %w", err)
	}
	records = slices.DeleteFunc(records, func(r syncshortcut.ShortcutRootRecord) bool { return !r.LeavesWork() })
	views := syncshortcut.ShortcutRootStatusViewsFromRecords(records, s.namespaceID, s.syncRoot)
	left := make([]NotPreviewed, 0, len(views))
	for i := range views {
		left = append(left, NotPreviewed{Path: views[i].SortPath, Why: views[i].Reason})
	}

	return left, nil
}

// recordRootChange stores what one shared folder's record became, once its
// effects on OneDrive or here are done, and reports whether it did: a record
// changed by the other goroutine since before was read stays as that left it,
// and the next pass reconciles it.
func (s *shortcutRoots) recordRootChange(
	ctx context.Context, before, after *syncshortcut.ShortcutRootRecord,
) (bool, error) {
	stored, err := s.store.ReplaceShortcutRoot(ctx, before, after)
	if err != nil {
		return false, fmt.Errorf("sync: persist a shortcut root's change: %w", err)
	}
	if !stored {
		s.logger.Debug("shared folder's record changed while it was reconciled; checking it again next time",
			slog.String("binding_id", before.BindingItemID), slog.String("path", before.DisplayPath()))

		return false, nil
	}

	return true, nil
}

// shortcutRootOnDisk returns a stored (NFC) shortcut-root path as the
// filesystem spells it, for every operation on an entry that may already
// exist (R-2.13.2): on a byte-exact filesystem a folder with an NFD name on
// disk is missing under its stored spelling.
func (s *shortcutRoots) shortcutRootOnDisk(storedPath string) string {
	return s.syncTree.Spelling(filepath.FromSlash(storedPath))
}

// removeEmptiedFolder removes a removed shared folder's folder here
// once the child's final drain has taken its content out by the local delete
// rule (engine_shortcut_release.go). It goes only as an empty
// directory: this engine never walks a tree it does not sync, and one that
// still holds something is the child's to release.
func (s *shortcutRoots) removeEmptiedFolder(localPath string) syncshortcut.ShortcutRootReleaseResult {
	relativePath := s.shortcutRootOnDisk(localPath)
	if err := s.syncTree.ValidateNoSymlinkAncestors(relativePath); err != nil {
		return syncshortcut.ShortcutRootReleaseResult{Err: fmt.Errorf("checking the removed shared folder's local folder: %w", err)}
	}
	state, err := s.syncTree.PathStateNoFollow(relativePath)
	if err != nil {
		return syncshortcut.ShortcutRootReleaseResult{Err: fmt.Errorf("reading the removed shared folder's local folder: %w", err)}
	}
	if !state.Exists {
		return syncshortcut.ShortcutRootReleaseResult{}
	}
	if !state.IsDir {
		return syncshortcut.ShortcutRootReleaseResult{
			Err: fmt.Errorf("%w: the shared folder's local path is not a directory", synctree.ErrUnsafePath),
		}
	}
	if notEmpty, err := s.shortcutRootHoldsEntries(relativePath); err != nil || notEmpty {
		return syncshortcut.ShortcutRootReleaseResult{NotEmpty: notEmpty, Err: err}
	}
	if s.preview != nil {
		return syncshortcut.ShortcutRootReleaseResult{Removed: true}
	}
	removeErr := s.syncTree.RemoveEmptyDirNoFollow(relativePath)
	if removeErr == nil {
		return syncshortcut.ShortcutRootReleaseResult{Removed: true}
	}
	// An entry that arrived after the check refuses the removal; that is the
	// child's again, not a blocked cleanup.
	if notEmpty, err := s.shortcutRootHoldsEntries(relativePath); err == nil && notEmpty {
		return syncshortcut.ShortcutRootReleaseResult{NotEmpty: true}
	}

	return syncshortcut.ShortcutRootReleaseResult{Err: fmt.Errorf("removing the removed shared folder's local folder: %w", removeErr)}
}

// shortcutRootHoldsEntries reports whether the shared folder's folder at
// its on-disk spelling holds any entry.
func (s *shortcutRoots) shortcutRootHoldsEntries(onDisk string) (bool, error) {
	empty, err := s.syncTree.DirEmptyNoFollow(onDisk)
	if err != nil {
		return false, fmt.Errorf("reading the removed shared folder's local folder: %w", err)
	}

	return !empty, nil
}
