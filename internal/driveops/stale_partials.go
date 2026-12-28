package driveops

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// PartialOf names what a partial file, a rooted slash path, is a partial of: two
// have one name when both hold the same version of the same file. That is the
// path in stored form, without the tag of a single-use partial (partialPathFor).
func PartialOf(partialPath string) string {
	stem := strings.TrimSuffix(partialPath, downloadPartialSuffix)
	if tag := strings.LastIndex(stem, singleUsePartialTag); tag >= 0 {
		if _, err := strconv.ParseUint(stem[tag+len(singleUsePartialTag):], 10, 64); err == nil {
			stem = stem[:tag]
		}
	}

	return namekey.StoredPath(stem)
}

// PartialCleanupOptions says what CleanStalePartials leaves alone. Each question is
// about a folder, by its stored path, and one that is not set leaves none alone.
type PartialCleanupOptions struct {
	// IsSynced says that sync goes into the folder.
	IsSynced func(relPath string) bool
	// IsAnothers says of the folder found there that another engine syncs it, whose
	// downloads may be running.
	IsAnothers func(relPath string, info fs.FileInfo) bool
}

// CleanStalePartials deletes every partial file of the client under the sync
// tree, before the tree goes: while it is synced, each look at it finds what
// nothing wants any more. A *.partial file another program writes is not its to
// delete, even when ignore_junk_files keeps it out of sync.
//
// Like SessionStore.CleanStale it goes on past a partial it cannot remove and
// returns every such failure, joined with a failed walk, beside the count it
// did remove. Reporting them is the caller's.
func CleanStalePartials(
	tree *synctree.Root,
	logger *slog.Logger,
	opts PartialCleanupOptions,
) (int, error) {
	started := time.Now()
	deleted := 0
	var failures []error

	err := tree.WalkDir(func(relPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			// Debug only: the local scanner owns reporting unreadable paths.
			logger.Debug("couldn't check path for leftover download files",
				slog.String("path", relPath),
				slog.Any("error", walkErr),
			)

			return nil
		}

		if d.IsDir() {
			if relPath != "." && opts.leavesAlone(namekey.StoredPath(relPath), d) {
				return filepath.SkipDir
			}

			return nil
		}

		if !synctree.IsOwnedTransferArtifactName(d.Name()) {
			return nil
		}

		removeErr := tree.Remove(relPath)
		switch {
		case removeErr == nil:
			logger.Debug("deleted stale partial file", slog.String("path", relPath))

			deleted++
		case errors.Is(removeErr, fs.ErrNotExist):
			// Gone between the walk and the removal: nothing is left over,
			// and this cleanup did not remove it.
			logger.Debug("stale partial file was already gone", slog.String("path", relPath))
		default:
			failures = append(failures, fmt.Errorf("leftover download file: %w", removeErr))
		}

		return nil
	})
	if err != nil {
		failures = append(failures, fmt.Errorf("scanning for partial files: %w", err))
	}

	logger.Debug("looked for leftover download files",
		slog.Int("deleted", deleted),
		slog.Int("failed", len(failures)),
		slog.Duration("duration", time.Since(started)),
	)

	return deleted, errors.Join(failures...)
}

// leavesAlone reports whether nothing in the folder d at relPath is looked at. One that
// cannot be read may be another engine's.
func (o *PartialCleanupOptions) leavesAlone(relPath string, d fs.DirEntry) bool {
	if o.IsSynced != nil && !o.IsSynced(relPath) {
		return true
	}
	if o.IsAnothers == nil {
		return false
	}
	info, err := d.Info()

	return err != nil || o.IsAnothers(relPath, info)
}
