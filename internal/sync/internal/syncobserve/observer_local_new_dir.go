// Watch-mode handling of a created directory: its watch registration and
// the scan of what it already holds.

package syncobserve

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// observeCreatedDirectory registers and emits a created directory, then scans
// what it already holds. It reports whether it skipped an entry there that
// a full scan must record. A folder that leads back to one it is in, of those in above, is
// a row like any other, with no watch and nothing in it.
func (o *LocalObserver) observeCreatedDirectory(
	ctx context.Context, tree *synctree.Root,
	fsPath, dbRelPath string, info os.FileInfo, watcher FsWatcher, above folderChain,
) bool {
	row := observedRow(dbRelPath, syncdomain.ItemTypeFolder, info)

	// A Create for a directory already registered with the same
	// identity is a duplicate (fsnotify's event racing the new-directory
	// scan, or a directory that left and came back as the same inode):
	// its watches are valid, so its subtree is not dropped, re-added and
	// re-hashed.
	if o.isRegisteredSameDirectory(fsPath, info) {
		o.logger.Debug("watch: folder is already watched, not scanning it again", slog.String("path", dbRelPath))
		o.sendRow(ctx, &row)

		return false
	}

	// A directory created at a path that still has watched descendants
	// replaced one that was deleted or moved away while watched: the
	// delete event was ignored because the path exists again, or has not
	// arrived yet. Those descendant registrations belong to the old
	// inodes, so they are dropped before the new tree is registered; the
	// scan below re-adds whatever the new directory holds.
	o.forgetWatchedDescendants(watcher, fsPath, dbRelPath)

	chain, enter, err := o.enterFolder(above, fsPath, dbRelPath)
	if err != nil {
		o.logger.Debug("not going into a new folder that cannot be resolved",
			slog.String("path", dbRelPath), slog.Any("error", err))
	}
	if !enter {
		o.sendRow(ctx, &row)

		return false
	}

	if addErr := watcher.Add(fsPath); addErr != nil {
		o.reportWatchAddFailure("failed to add watch on new directory", dbRelPath, addErr)
	} else {
		o.watchedDirs.add(fsPath, info)
	}

	// The directory's own row goes out before its contents are scanned.
	// When it is the destination half of a folder rename, its identity
	// pairs the move; emitting it only after hashing a large tree left
	// the replan seeing just the delete half.
	o.sendRow(ctx, &row)

	// Scan directory contents for files created before the watch was
	// registered. An entry fsnotify reports as well is harmless: both set
	// the same row.
	return o.scanNewDirectory(ctx, tree, fsPath, dbRelPath, watcher, chain)
}

// scanNewDirectory observes every entry a newly-created directory already
// holds, each as if its own create event had arrived. This catches files created between
// the directory's creation and the fsnotify watch registration.
func (o *LocalObserver) scanNewDirectory(
	ctx context.Context, tree *synctree.Root, dirPath, dirRelPath string,
	watcher FsWatcher, chain folderChain,
) bool {
	entries, err := localpath.ReadDir(dirPath)
	if err != nil {
		o.logger.Debug("scan new directory failed",
			slog.String("path", dirRelPath), slog.Any("error", err))

		return false
	}

	o.logger.Debug("watch: scanning a new folder",
		slog.String("path", dirRelPath), slog.Int("entries", len(entries)))
	needsScan := false
	for _, entry := range entries {
		if ctx.Err() != nil {
			break
		}
		entryRelPath := joinObservedPath(dirRelPath, namekey.Stored(entry.Name()))
		if o.observeCreated(ctx, tree, filepath.Join(dirPath, entry.Name()), entryRelPath, watcher, chain) {
			needsScan = true
		}
	}

	return needsScan
}
