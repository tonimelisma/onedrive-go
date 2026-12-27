package syncobserve

import (
	"context"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// A write marks the sync folder as changed only once the file is quiet. Every
// mark leads to a full scan and a plan, which would upload a file in mid-write.
const (
	// writeQuiet is how long a file must go without a write.
	writeQuiet = 500 * time.Millisecond

	// maxWriteWait bounds how long writes that keep arriving can put off the mark.
	maxWriteWait = 30 * time.Second

	// A file that full scans found with new content unstableChanges times within
	// unstableWriteWindow is unstable: the next mark waits
	// unstableWriteInitialBackoff, and after each scan that finds it changed again
	// twice as long, up to unstableWriteMaxBackoff. Without it a log or database
	// written every second is uploaded as often as a plan can be made. Writes of
	// the same bytes upload nothing and count for nothing.
	unstableChanges             = 3
	unstableWriteWindow         = 2 * time.Minute
	unstableWriteInitialBackoff = time.Minute
	unstableWriteMaxBackoff     = 30 * time.Minute
)

// fileWrites is what the watch remembers of the writes to one file. A burst is
// the writes that one mark stands for. Watch-loop goroutine only.
type fileWrites struct {
	// began is when the last burst did, marked when its mark is or was due, and
	// timer makes it.
	began, marked time.Time
	timer         syncdomain.SyncTimer
	// content is what the scans last had for the file, as a hash, when a burst
	// began, and changes is how often since counted that was not what it was before.
	content string
	counted time.Time
	changes int
	// backoff is the least wait before the next mark, zero while the file is
	// stable, and warned that the user was told of it.
	backoff time.Duration
	warned  bool
}

// handleWrite marks the sync folder as changed once the file at dbRelPath is
// quiet. Whether the write changed anything is for the scan to say.
func (o *LocalObserver) handleWrite(ctx context.Context, dbRelPath string) {
	now := o.clock.Now()
	file := o.writes[dbRelPath]
	if file == nil || file.isSettled(now) {
		file = &fileWrites{}
		if o.writes == nil {
			o.writes = make(map[string]*fileWrites)
		}
		o.writes[dbRelPath] = file
	}

	switch {
	case !now.Before(file.marked):
		o.beginBurst(ctx, dbRelPath, file, now)
	case file.backoff > 0 || now.Sub(file.began) >= maxWriteWait:
		return // the mark is made when it is due, even while writes go on
	default:
		file.timer.Stop()
	}

	quiet := writeQuiet
	if o.hooks.WriteQuiet > 0 {
		quiet = o.hooks.WriteQuiet
	}
	wait := max(quiet, file.backoff)
	file.marked = now.Add(wait)
	file.timer = o.clock.AfterFunc(wait, o.changed)
}

// beginBurst starts a new burst, after it has judged by what the scans found of
// those before it whether the file is unstable.
func (o *LocalObserver) beginBurst(ctx context.Context, path string, file *fileWrites, now time.Time) {
	if !file.began.IsZero() && o.hasNewContent(ctx, path, file) {
		if now.Sub(file.counted) > unstableWriteWindow {
			file.counted, file.changes = now, 0
		}
		file.changes++
		if file.changes >= unstableChanges || file.backoff > 0 {
			file.backoff = min(max(2*file.backoff, unstableWriteInitialBackoff), unstableWriteMaxBackoff)
		}
		if file.backoff > 0 && !file.warned {
			file.warned = true
			// Info: self-managing; the file still syncs, only less often.
			o.logger.Info("A file keeps changing; it will be uploaded less often until it settles. "+
				"If it is a log or database, consider excluding it with ignored_paths",
				slog.String("path", path), slog.Duration("next_check_after", file.backoff))
		}
	}
	file.began = now
	o.logger.Debug("watch: file written, marking the sync folder as changed once it is quiet",
		slog.String("path", path), slog.Duration("wait", max(writeQuiet, file.backoff)))
}

// hasNewContent reports whether the last full scan had other content for the
// file than when it was last asked.
func (o *LocalObserver) hasNewContent(ctx context.Context, path string, file *fileWrites) bool {
	content, err := o.scannedHash(ctx, path)
	if err != nil {
		o.logger.Debug("watch: cannot tell whether a written file changed",
			slog.String("path", path), slog.Any("error", err))
	}
	was := file.content
	if content != "" {
		file.content = content
	}

	return was != "" && was != file.content
}

// isSettled reports whether the file has gone without a write for twice its
// backoff, and at least the window that tells an unstable file, since its last
// mark.
func (f *fileWrites) isSettled(now time.Time) bool {
	return now.Sub(f.marked) >= max(unstableWriteWindow, 2*f.backoff)
}

// forgetSettledWrites drops the files that are settled, so that a long watch
// does not remember every file ever written.
func (o *LocalObserver) forgetSettledWrites() {
	now := o.clock.Now()
	for path, file := range o.writes {
		if file.isSettled(now) {
			delete(o.writes, path)
		}
	}
}

// forgetWrites drops them all, with the marks that are still to be made: a watch
// that ends is followed by a full scan.
func (o *LocalObserver) forgetWrites() {
	for _, file := range o.writes {
		file.timer.Stop()
	}
	clear(o.writes)
}
