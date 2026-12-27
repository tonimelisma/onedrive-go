package driveops

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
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

// PartialCleanupOptions says where CleanStalePartials looks. SkipDirs are
// rooted slash paths it leaves untouched, and IsAnothers, when set, says of the
// folder found at a stored path that another engine syncs it, whose downloads may be
// running. IncludedDirs narrows it to these folders and what is in them, as sync's
// include filter does.
type PartialCleanupOptions struct {
	SkipDirs     []string
	IsAnothers   func(relPath string, info fs.FileInfo) bool
	IncludedDirs []string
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
	skipDirs := normalizePartialCleanupSkipDirs(opts.SkipDirs)
	includedDirs := normalizePartialCleanupDirList(opts.IncludedDirs)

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
			if shouldSkipPartialCleanupDir(relPath, skipDirs, includedDirs) || opts.isAnothers(relPath, d) {
				return filepath.SkipDir
			}

			return nil
		}

		if !synctree.IsOwnedTransferArtifactName(d.Name()) {
			return nil
		}

		if !partialCleanupPathInIncludedScope(relPath, false, includedDirs) {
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
		slog.Int("skip_dirs", len(skipDirs)),
		slog.Int("included_dirs", len(includedDirs)),
		slog.Duration("duration", time.Since(started)),
	)

	return deleted, errors.Join(failures...)
}

// isAnothers reports whether the folder d at relPath is another engine's. One that
// cannot be read may be.
func (o *PartialCleanupOptions) isAnothers(relPath string, d fs.DirEntry) bool {
	if o.IsAnothers == nil || relPath == "." {
		return false
	}
	info, err := d.Info()

	return err != nil || o.IsAnothers(namekey.StoredPath(relPath), info)
}

func normalizePartialCleanupSkipDirs(skipDirs []string) map[string]struct{} {
	normalizedList := normalizePartialCleanupDirList(skipDirs)
	normalized := make(map[string]struct{}, len(normalizedList))
	for _, skipDir := range normalizedList {
		normalized[skipDir] = struct{}{}
	}

	return normalized
}

func normalizePartialCleanupDirList(dirs []string) []string {
	normalized := make([]string, 0, len(dirs))
	seen := make(map[string]struct{}, len(dirs))
	for _, dir := range dirs {
		dir = path.Clean(strings.TrimPrefix(filepath.ToSlash(dir), "/"))
		if dir == "." || dir == "" {
			continue
		}

		if _, ok := seen[dir]; ok {
			continue
		}
		seen[dir] = struct{}{}
		normalized = append(normalized, dir)
	}

	return normalized
}

func shouldSkipPartialCleanupDir(relPath string, skipDirs map[string]struct{}, includedDirs []string) bool {
	relPath = path.Clean(filepath.ToSlash(relPath))
	if relPath == "." || relPath == "" {
		return false
	}

	if _, skip := skipDirs[relPath]; skip {
		return true
	}

	return !partialCleanupPathInIncludedScope(relPath, true, includedDirs)
}

func partialCleanupPathInIncludedScope(relPath string, isDir bool, includedDirs []string) bool {
	if len(includedDirs) == 0 {
		return true
	}

	relPath = path.Clean(filepath.ToSlash(relPath))
	if relPath == "." || relPath == "" {
		return isDir
	}

	for _, includedDir := range includedDirs {
		if relPath == includedDir {
			return isDir
		}
		if strings.HasPrefix(relPath, includedDir+"/") {
			return true
		}
		if isDir && strings.HasPrefix(includedDir, relPath+"/") {
			return true
		}
	}

	return false
}
