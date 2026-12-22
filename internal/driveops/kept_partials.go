package driveops

import (
	"encoding/hex"
	"log/slog"
	"path"
	"path/filepath"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
)

// partialOwner names the download a partial file belongs to, whatever
// version of the file it holds: its path with the digits of the version tag
// zeroed, in stored form, so a folder or file spelled otherwise on disk still
// matches. It is empty for a partial no later download resumes: one with no
// version tag, or with a single-use tag after it.
func partialOwner(partialPath string) string {
	name := filepath.Base(partialPath)
	stem, owned := strings.CutSuffix(name, downloadPartialSuffix)
	digits := len(stem) - partialVersionTagHexLen
	if !owned || digits < 0 || !strings.HasSuffix(stem[:digits], partialVersionTagPrefix) {
		return ""
	}
	if _, err := hex.DecodeString(stem[digits:]); err != nil {
		return ""
	}

	return ownerOf(filepath.Dir(partialPath), stem[:digits]+strings.Repeat("0", partialVersionTagHexLen)+downloadPartialSuffix)
}

func ownerOf(dir, name string) string {
	return namekey.StoredPath(path.Join(filepath.ToSlash(dir), name))
}

// ResumesDownloadsOf returns which partials a download of one of targets, slash
// paths relative to the sync folder, would go on from, at least when the file
// on OneDrive is still the version the partial holds.
func ResumesDownloadsOf(targets []string) func(partialPath string) bool {
	owners := make(map[string]struct{}, len(targets))
	for _, target := range targets {
		name := downloadPartialName(path.Base(target), partialVersionTagPrefix+strings.Repeat("0", partialVersionTagHexLen))
		owners[ownerOf(path.Dir(target), name)] = struct{}{}
	}

	return func(partialPath string) bool {
		owner := partialOwner(partialPath)
		_, due := owners[owner]

		return owner != "" && due
	}
}

// keepPartial leaves the partial of a failed attempt for a later one to
// resume, and remembers it until a download ends it or its owner drops it.
func (tm *TransferManager) keepPartial(partialPath string, cause error) {
	tm.partialsMu.Lock()
	if tm.keptPartials == nil {
		tm.keptPartials = make(map[string]string)
	}
	tm.keptPartials[keptPartialKey(partialPath)] = partialPath
	tm.partialsMu.Unlock()

	tm.logger.Debug("kept the partial download to resume it later",
		slog.String("path", partialPath),
		slog.Any("error", cause),
	)
}

// keptPartialKey is what a kept partial is remembered by: its download, or its
// own path when no later download resumes it (a canceled one of no version).
func keptPartialKey(partialPath string) string {
	if owner := partialOwner(partialPath); owner != "" {
		return owner
	}

	return partialPath
}

// takeKeptPartial forgets the partial kept for the download partialPath
// belongs to, which is starting, and returns it: that download resumes it, or
// it holds another version of the file, which nothing wants any more.
func (tm *TransferManager) takeKeptPartial(partialPath string) string {
	owner := keptPartialKey(partialPath)

	tm.partialsMu.Lock()
	defer tm.partialsMu.Unlock()

	kept := tm.keptPartials[owner]
	delete(tm.keptPartials, owner)

	return kept
}

// dropSupersededPartial removes the partial an earlier attempt kept for the
// file partialPath is about to receive when it holds another version of it.
func (tm *TransferManager) dropSupersededPartial(target TargetFS, partialPath string) {
	if kept := tm.takeKeptPartial(partialPath); kept != "" && kept != partialPath {
		tm.removePartial(target, kept)
	}
}

// KeepsPartialsBeyond reports whether this manager keeps a partial that
// resumes says no download is due for; nil says that of every one.
func (tm *TransferManager) KeepsPartialsBeyond(resumes func(partialPath string) bool) bool {
	tm.partialsMu.Lock()
	defer tm.partialsMu.Unlock()

	for _, kept := range tm.keptPartials {
		if resumes == nil || !resumes(kept) {
			return true
		}
	}

	return false
}

// ForgetPartialsBeyond forgets the kept partials that resumes says no
// download is due for, once their owner removed them.
func (tm *TransferManager) ForgetPartialsBeyond(resumes func(partialPath string) bool) {
	tm.partialsMu.Lock()
	defer tm.partialsMu.Unlock()

	for owner, kept := range tm.keptPartials {
		if resumes == nil || !resumes(kept) {
			delete(tm.keptPartials, owner)
		}
	}
}
