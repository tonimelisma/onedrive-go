package sync

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// housekeeper runs the engine's non-critical cleanup: the leftover download
// files each look finds, and expired upload session files. It owns the
// failure streak of each step. Only the goroutine running the engine's
// RunOnce or RunWatch calls it, so its state is plain fields.
type housekeeper struct {
	syncTree      *synctree.Root
	sessionStore  *driveops.SessionStore
	contentFilter syncdomain.ContentFilterConfig
	roots         *protectedRootSet
	logger        *slog.Logger
	now           func() time.Time

	// These keep each step's failure to one Warn per failure streak
	// (R-6.6.30): a protected-root refresh, a leftover download file
	// cleanup and an expired upload session cleanup that keeps failing. Each clears when its step succeeds again, so the next
	// streak is reported once more.
	rootRefreshFailing    ownedStreak
	partialCleanupFailing ownedStreak
	sessionCleanupFailing ownedStreak
}

// afterSync runs the cleanup after a sync pass. It runs synchronously on the
// run's goroutine, so a one-shot sync that runs it has cleaned up before
// RunOnce returns.
//
// With releasing, before a removed shared folder's tree is released, it removes
// every partial of the client but those in the protected roots, and only when
// their list was refreshed for this pass: a stale one could let the parent
// delete a child mount's in-flight partials.
func (h *housekeeper) afterSync(ctx context.Context, releasing bool) {
	start := h.now()
	h.logger.Debug("housekeeping starting")
	if releasing && h.refreshRoots(ctx) {
		h.reportPartials(driveops.CleanStalePartials(h.syncTree, h.logger, driveops.PartialCleanupOptions{
			SkipDirs:     partialCleanupSkipDirs(h.contentFilter, h.roots.current()),
			IncludedDirs: h.contentFilter.IncludedDirs,
		}))
	}
	h.cleanSessions()
	h.logger.Debug("housekeeping complete",
		slog.Duration("duration", h.now().Sub(start)),
	)
}

// streakReport names one repeated step's failure streak and the three lines
// it can log.
type streakReport struct {
	failing   streakFlag
	warn      string // the first failure of a streak
	repeat    string // every later failure of the streak, at Debug
	recovered string // the first success after a streak, at Info
}

// streakFlag is whether a repeating step is in a failure streak. Swap sets
// it and returns what it was. A flag that one goroutine owns is an
// ownedStreak; one that two goroutines write is an atomic.Bool.
type streakFlag interface {
	Swap(failing bool) bool
}

// ownedStreak is a streakFlag that only one goroutine reads and writes.
type ownedStreak bool

// Swap sets the flag to failing and returns what it was.
func (f *ownedStreak) Swap(failing bool) bool {
	was := bool(*f)
	*f = ownedStreak(failing)

	return was
}

// reportStreakOutcome keeps the failure of a step that repeats to one Warn
// per streak (R-6.6.30). A step can run many times in one engine's life (every
// final drain of a removed shared folder releases its tree), and a condition that stays would
// otherwise warn each time: the first failure warns, repeats are Debug, and
// the first success after a streak says so at Info and ends it, so the next
// streak warns once more. attrs go on every line.
func reportStreakOutcome(logger *slog.Logger, report streakReport, err error, attrs ...any) {
	if err == nil {
		if report.failing.Swap(false) {
			logger.Info(report.recovered, attrs...)
		}

		return
	}

	failed := make([]any, 0, len(attrs)+1)
	failed = append(failed, attrs...)
	failed = append(failed, slog.Any("error", err))
	if report.failing.Swap(true) {
		logger.Debug(report.repeat, failed...)
		return
	}
	logger.Warn(report.warn, failed...)
}

// protectedRootRefreshRecoveredMessage is the line that ends a failure streak
// of the housekeeping refresh. It is logged after the refresh and before the
// cleanup reads the list.
const protectedRootRefreshRecoveredMessage = "shared-folder list refreshed again; transfer cleanup resumes"

// refreshRoots refreshes the protected-root list and
// reports whether housekeeping may walk the tree. A failure is one Warn per
// streak (R-6.6.30), Debug on repeats, and the streak ends when a refresh
// succeeds; the cleanup it guards is skipped for the pass, not run stale.
//
// A refresh that failed because ctx is done is a shutdown, not a failure: a
// watch bootstrap whose actions were canceled still reaches housekeeping, and
// a clean stop warns about nothing (R-6.6.21). It skips the cleanup at Debug
// and leaves the streak as it was, so a real failure later still warns once.
func (h *housekeeper) refreshRoots(ctx context.Context) bool {
	err := h.roots.refresh(ctx)
	if err != nil && ctx.Err() != nil {
		h.logger.Debug("skipping transfer cleanup: shutting down", slog.Any("error", err))
		return false
	}

	reportStreakOutcome(h.logger, streakReport{
		failing:   &h.rootRefreshFailing,
		warn:      "Could not refresh the shared-folder list; skipping transfer-leftover cleanup until it can be read",
		repeat:    "refresh protected roots before housekeeping failed again; skipping transfer cleanup",
		recovered: protectedRootRefreshRecoveredMessage,
	}, err)

	return err == nil
}

// removePartials removes the partial files at paths, which the plan just made
// wants no more, before its downloads start: no step holds one.
func (h *housekeeper) removePartials(paths []string) {
	removed := 0
	var failures []error
	for _, path := range paths {
		err := h.syncTree.Remove(h.syncTree.Spelling(path))
		switch {
		case err == nil:
			h.logger.Debug("deleted stale partial file", slog.String("path", path))
			removed++
		case !errors.Is(err, fs.ErrNotExist): // one gone since the look is nobody's concern
			failures = append(failures, fmt.Errorf("leftover download file: %w", err))
		}
	}
	h.reportPartials(removed, errors.Join(failures...))
}

// reportPartials says what a cleanup of leftover download files did. It cannot
// fail a pass, and says everything it could not remove in one line, once
// per streak (R-6.6.30): that is still there the next time.
func (h *housekeeper) reportPartials(removed int, err error) {
	reportStreakOutcome(h.logger, streakReport{
		failing:   &h.partialCleanupFailing,
		warn:      "Could not remove every leftover download file; the rest stay until this is fixed",
		repeat:    "could not remove every leftover download file (still failing)",
		recovered: "leftover download files can be removed again",
	}, err)
	if removed > 0 {
		h.logger.Info("cleaned stale partial files", slog.Int("count", removed))
	}
}

// cleanSessions removes expired upload session files, and reports like
// reportPartials.
func (h *housekeeper) cleanSessions() {
	if h.sessionStore == nil {
		return
	}
	removed, err := h.sessionStore.CleanStale()
	reportStreakOutcome(h.logger, streakReport{
		failing:   &h.sessionCleanupFailing,
		warn:      "Could not remove every expired upload session file; the rest stay until this is fixed",
		repeat:    "could not remove every expired upload session file (still failing)",
		recovered: "expired upload session files can be removed again",
	}, err)
	if removed > 0 {
		h.logger.Info("cleaned stale upload sessions", slog.Int("count", removed))
	}
}

func partialCleanupSkipDirs(filter syncdomain.ContentFilterConfig, protectedRoots []syncshortcut.ProtectedRoot) []string {
	return append(syncshortcut.ProtectedRootPaths(protectedRoots), filter.IgnoredDirs...)
}
