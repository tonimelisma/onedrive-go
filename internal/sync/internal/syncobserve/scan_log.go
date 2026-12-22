package syncobserve

import (
	"context"
	"log/slog"
	stdsync "sync"
	"sync/atomic"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// scanNoticeLimit bounds the per-item records of one kind a scan writes, and
// the ones remembered so that later scans do not repeat them. A tree with more
// is counted in the scan's closing record.
const scanNoticeLimit = 5000

// scanNotices is one kind of per-item scan record (entries skipped, content
// changes found). A watch session rescans every few minutes and finds the
// same symlinks and excluded files each time, so an item is logged when a scan
// first finds it in that condition and only counted by the scans after it.
type scanNotices struct {
	mu stdsync.Mutex // guards the fields below; hash workers note concurrently
	// previous holds what the last finished scan noted, current what the
	// running one has, both by path and condition.
	previous map[string]struct{}
	current  map[string]struct{}
	total    int
	logged   int
}

// note counts an item and reports whether its record is to be written.
func (n *scanNotices) note(path, condition string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.total++
	if len(n.current) >= scanNoticeLimit {
		return false
	}
	if n.current == nil {
		n.current = make(map[string]struct{})
	}
	key := path + "\x00" + condition
	_, repeated := n.previous[key]
	_, twice := n.current[key]
	n.current[key] = struct{}{}
	if repeated || twice {
		return false
	}
	n.logged++

	return true
}

// begin starts the count of a new scan. What an unfinished scan noted joins
// what is remembered, since its records are in the log.
func (n *scanNotices) begin() {
	n.mu.Lock()
	defer n.mu.Unlock()
	for key := range n.current {
		if len(n.previous) >= scanNoticeLimit {
			break
		}
		if n.previous == nil {
			n.previous = make(map[string]struct{})
		}
		n.previous[key] = struct{}{}
	}
	n.current, n.total, n.logged = nil, 0, 0
}

// finish makes this scan's items the remembered ones and returns its counts.
func (n *scanNotices) finish() (total, logged int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.previous, n.current = n.current, nil

	return n.total, n.logged
}

// scanLog is what the full scans of one observer have to say beyond their
// result: the per-item records and the counts of items that get none. A scan
// is running while active is set; only its walk and its hash workers write.
type scanLog struct {
	active  bool
	started time.Time
	skips   scanNotices
	changes scanNotices
	// unchanged counts files taken as unchanged from their metadata, and
	// cachedHashes new files whose recorded hash an earlier scan computed.
	unchanged    int
	cachedHashes int
	// sameContent counts files that were hashed and held the synced content;
	// unreadable the ones that could not be hashed.
	sameContent atomic.Int64
	// found counts the changes no earlier scan of this observer had found.
	found      atomic.Int64
	unreadable atomic.Int64
}

// scanLevel is Info for a scan of its own (a one-shot pass) and Debug for one
// inside a watch session, which repeats every few minutes for days.
func (o *LocalObserver) scanLevel() slog.Level {
	if o.localBatchCh != nil {
		return slog.LevelDebug
	}

	return slog.LevelInfo
}

func (o *LocalObserver) logScanStart(ctx context.Context, syncRoot string) {
	l := &o.scanLog
	l.started = o.clock.Now()
	l.active = true
	l.unchanged, l.cachedHashes = 0, 0
	l.sameContent.Store(0)
	l.found.Store(0)
	l.unreadable.Store(0)
	l.skips.begin()
	l.changes.begin()
	o.logger.Log(ctx, o.scanLevel(), "local observer starting full scan",
		slog.String("sync_root", syncRoot),
		slog.Int("baseline_entries", o.baseline.Len()),
	)
}

func (o *LocalObserver) logScanDone(ctx context.Context, result *ScanResult, observed map[string]bool, hashed int) {
	o.logMissing(observed)
	l := &o.scanLog
	skips, skipsLogged := l.skips.finish()
	changes, changesLogged := l.changes.finish()
	o.logger.Log(ctx, o.scanLevel(), "local observer completed full scan",
		slog.Int("rows", len(result.Rows)),
		slog.Int("observed", len(observed)),
		slog.Int("new_or_changed", len(result.Changed)),
		slog.Int("unchanged", l.unchanged),
		slog.Int("hashed", hashed),
		slog.Int64("hashed_same_content", l.sameContent.Load()),
		slog.Int64("hash_failed", l.unreadable.Load()),
		slog.Int("hashes_from_earlier_scan", l.cachedHashes),
		slog.Int("skipped", len(result.Skipped)),
		slog.Int("crossed_mounts", len(result.CrossedMounts)),
		slog.Int("skip_notices", skips),
		slog.Int("skip_notices_logged", skipsLogged),
		slog.Int("change_notices", changes),
		slog.Int("change_notices_logged", changesLogged),
		slog.Duration("elapsed", o.clock.Now().Sub(l.started)),
	)
}

// logSkip records an entry local observation leaves out or keeps as it was,
// and why. During a full scan it is written once per entry and condition
// (scanNotices); a watch handler's is written each time.
func (o *LocalObserver) logSkip(msg, path string, attrs ...slog.Attr) {
	condition := msg
	for _, attr := range attrs {
		condition += "\x00" + attr.Value.String()
	}
	if o.scanLog.active && !o.scanLog.skips.note(path, condition) {
		return
	}
	o.logItem(msg, path, attrs)
}

// logScanChange records what a full scan found new or changed at path;
// content names the state found, so an item waiting for its upload is not
// logged again by every scan until then.
func (o *LocalObserver) logScanChange(msg, path, content string, attrs ...slog.Attr) {
	if o.scanLog.changes.note(path, msg+"\x00"+content) {
		o.scanLog.found.Add(1)
		o.logItem(msg, path, attrs)
	}
}

// logMissing records the synced items the scan did not come across: deleted,
// moved away, or below something it could not read or skipped.
func (o *LocalObserver) logMissing(observed map[string]bool) {
	o.baseline.ForEachPath(func(path string, _ syncdomain.BaselineEntry) {
		if !observed[path] {
			o.logScanChange("a synced item was not found on disk", path, "")
		}
	})
}

func (o *LocalObserver) logItem(msg, path string, attrs []slog.Attr) {
	fields := []any{slog.String("path", path)}
	for _, attr := range attrs {
		fields = append(fields, attr)
	}
	o.logger.Debug(msg, fields...)
}

// logFilteredEntry records an entry the observation filter leaves out: with a
// reason when OneDrive could not hold it, without one when the configuration
// or a protected root excludes it.
func (o *LocalObserver) logFilteredEntry(path string, skip *syncdomain.SkippedItem) {
	if skip.Reason == "" {
		o.logSkip("skipping excluded entry", path)
		return
	}
	o.logSkip("skipping invalid entry", path,
		slog.String("reason", string(skip.Reason)), slog.String("detail", skip.Detail))
}

// logNameCollisions records the entries the collision check left out.
func (o *LocalObserver) logNameCollisions(collisions []syncdomain.SkippedItem) {
	for i := range collisions {
		o.logSkip("skipping an entry whose name collides with another", collisions[i].Path,
			slog.String("reason", string(collisions[i].Reason)), slog.String("detail", collisions[i].Detail))
	}
}
