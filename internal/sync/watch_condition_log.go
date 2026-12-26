package sync

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/humanunit"
	"github.com/tonimelisma/onedrive-go/internal/loglevel"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// logWatchSummary logs a periodic one-liner summary of active sync conditions
// in watch mode. The summary builder stays raw and machine-oriented; this
// boundary owns human-oriented log phrasing and churn suppression: each
// summary line is written only when what it says changed, never once per 10 s
// tick. A failing read of the conditions is logged like a failing housekeeping
// step instead: a warning per failure streak, repeats at Debug.
func (rt *engineFlow) logWatchSummary(ctx context.Context) {
	conditions, err := rt.deps.store.ReadDriveConditions(ctx)
	var sharedFolders []syncshortcut.ShortcutRootRecord
	if err == nil {
		sharedFolders, err = rt.deps.store.ListShortcutRoots(ctx)
	}
	if err != nil {
		// The next tick reads again. A failure warns once per failure streak
		// and logs its repeats at Debug (R-6.6.30).
		level := slog.LevelDebug
		if !rt.loop.summaryReadFailing {
			rt.loop.summaryReadFailing = true
			level = slog.LevelWarn
		}
		rt.deps.logger.Log(ctx, level, "could not read the sync conditions for the watch summary",
			slog.Any("error", err))
		return
	}
	if rt.loop.summaryReadFailing {
		rt.loop.summaryReadFailing = false
		rt.deps.logger.Info("reading the sync conditions for the watch summary works again")
	}
	rt.logHeldUpSharedFolders(ctx, sharedFolders)
	summary := buildWatchConditionSummary(&conditions)
	rt.logRemoteBlockedChanges(summary.RemoteBlocked)

	totalConditions := summary.ConditionTotal
	if totalConditions == 0 {
		if rt.loop.lastSummarySignature != "" {
			rt.deps.logger.Info("sync conditions cleared")
		}
		rt.loop.lastSummarySignature = ""
		rt.loop.lastSummaryBreakdown = ""
		return
	}

	signature := watchConditionSummaryFingerprint(summary)
	previous := rt.loop.lastSummarySignature
	breakdown := formatWatchConditionBreakdown(summary)
	if signature == previous {
		// Same kinds of condition: a count that moved is said at Debug, so
		// the summary is not re-warned on every count change, and an
		// unchanged breakdown is not said at all.
		if breakdown != rt.loop.lastSummaryBreakdown {
			rt.loop.lastSummaryBreakdown = breakdown
			rt.deps.logger.Debug("sync conditions changed",
				slog.Int("total", totalConditions),
				slog.String("breakdown", breakdown),
			)
		}
		return
	}

	rt.loop.lastSummarySignature = signature
	rt.loop.lastSummaryBreakdown = breakdown

	// The breakdown and the next step are already the message; repeating
	// them as attributes printed everything twice on the console. The count
	// stays as condition_total, a log-file-only field.
	total := slog.Int("condition_total", totalConditions)
	if watchConditionSummaryAddsActionable(summary, previous) {
		rt.deps.logger.Warn("Some files are not syncing: "+breakdown+". Run 'onedrive-go status' for details.", total)
		return
	}

	rt.deps.logger.Info("Sync conditions: "+breakdown+". Run 'onedrive-go status' for details.", total)
}

// logHeldUpSharedFolders says of each shared folder that something nobody asked for keeps
// from its place, or from syncing, what `status` says of it: once, and again when that
// changes. It is a notice and no warning, since some of it passes by itself.
func (rt *engineFlow) logHeldUpSharedFolders(ctx context.Context, folders []syncshortcut.ShortcutRootRecord) {
	heldUp := make(map[string]string)
	for i := range folders {
		path, why := folders[i].DisplayPath(), folders[i].StateDetail
		if why == "" || !folders[i].LeavesWork() {
			continue
		}
		heldUp[path] = why
		if rt.loop.lastHeldUpFolders[path] != why {
			rt.deps.logger.Log(ctx, loglevel.Notice, "Shared folder "+path+": "+why)
		}
	}
	for path := range rt.loop.lastHeldUpFolders {
		if _, still := heldUp[path]; !still {
			rt.deps.logger.Log(ctx, loglevel.Notice, "Shared folder "+path+" is not held up any more")
		}
	}
	rt.loop.lastHeldUpFolders = heldUp
}

// watchConditionSummaryFingerprint is the churn-suppression key for one raw
// summary: the set of condition kinds present, not their counts, so the
// summary is reported when a kind of problem appears or clears rather than
// every time a count moves.
func watchConditionSummaryFingerprint(summary watchConditionSummary) string {
	keys := make([]string, 0, len(summary.Counts))
	for i := range summary.Counts {
		keys = append(keys, string(summary.Counts[i].Key))
	}

	return strings.Join(keys, "|")
}

// watchConditionSummaryAddsActionable reports whether the summary contains a
// condition kind absent from the previous fingerprint that the user may need
// to act on. A condition that clears automatically (throttling, a service
// outage; ConditionClearsAutomatically) never makes this summary a warning.
func watchConditionSummaryAddsActionable(summary watchConditionSummary, previousFingerprint string) bool {
	previous := make(map[string]struct{})
	for _, key := range strings.Split(previousFingerprint, "|") {
		previous[key] = struct{}{}
	}

	for i := range summary.Counts {
		key := summary.Counts[i].Key
		if syncdomain.ConditionClearsAutomatically(key) {
			continue
		}
		if _, seen := previous[string(key)]; !seen {
			return true
		}
	}

	return false
}

// conditionNoun is what count items of a condition are called.
func conditionNoun(words *syncdomain.ConditionWords, count int) string {
	if words.Folders {
		return humanunit.Noun(count, "folder")
	}

	return humanunit.Noun(count, "file")
}

// conditionLabel names a condition kind in user words for console text.
func conditionLabel(key syncdomain.ConditionKey, count int) string {
	words := syncdomain.WordsOfCondition(key)

	return conditionNoun(&words, count) + " " + words.Label
}

func formatWatchConditionBreakdown(summary watchConditionSummary) string {
	parts := make([]string, 0, len(summary.Counts))
	for i := range summary.Counts {
		parts = append(parts, fmt.Sprintf("%d %s", summary.Counts[i].Count,
			conditionLabel(summary.Counts[i].Key, summary.Counts[i].Count)))
	}

	return strings.Join(parts, ", ")
}

func (rt *engineFlow) logRemoteBlockedChanges(groups []watchRemoteBlockedGroup) {
	current := make(map[syncdomain.ScopeKey]string, len(groups))

	for i := range groups {
		group := groups[i]
		if !group.ScopeKey.IsPermRemoteWrite() {
			continue
		}
		boundary := group.ScopeKey.Humanize()

		signature := strings.Join(group.BlockedPaths, "\x00")
		current[group.ScopeKey] = signature

		switch previous, ok := rt.loop.lastRemoteBlocked[group.ScopeKey]; {
		case !ok:
			rt.deps.logger.Warn("Can't upload changes in "+boundary+": you have read-only access to this shared folder. "+
				"Ask the owner for edit access or move the files elsewhere",
				slog.Int("blocked_writes", len(group.BlockedPaths)),
			)
		case previous != signature:
			// Info: the block was already reported; only its file set moved.
			rt.deps.logger.Info("shared-folder writes still blocked",
				slog.String("boundary", boundary),
				slog.Int("blocked_writes", len(group.BlockedPaths)),
			)
		}
	}

	for scopeKey := range rt.loop.lastRemoteBlocked {
		if _, ok := current[scopeKey]; ok {
			continue
		}
		rt.deps.logger.Info("shared-folder write block cleared",
			slog.String("boundary", scopeKey.Humanize()),
		)
	}

	rt.loop.lastRemoteBlocked = current
}
