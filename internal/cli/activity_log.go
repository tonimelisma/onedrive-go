package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/logfile"
	"github.com/tonimelisma/onedrive-go/internal/multisync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// activityLog is the durable record of what `sync` did to the user's files:
// one JSON line per run started, drive, finished or failed file action, watch
// transition, drive summary and run ended. It answers "what happened to my
// file?" whatever the console showed (--quiet, a closed terminal), and keeps
// its history apart from the log file's, whose debug volume would rotate it
// away. Losing it never stops a sync.
//
// A nil *activityLog is a log that is off; every method accepts it.
type activityLog struct {
	file   *logfile.File
	logger *slog.Logger
	now    func() time.Time
	run    string

	// mu guards failing: engine goroutines of several drives record at once.
	mu sync.Mutex
	// failing is set while records cannot be written, so a full disk is
	// warned about once rather than per file.
	failing bool
}

// activityRecord is one line: when, which run, and the `sync --json` event.
// Unlike the console's event, its error is the whole chain.
type activityRecord struct {
	Time time.Time `json:"time"`
	// Run is the same on every line of one `sync` process, and on the log
	// file's "sync run started" record.
	Run string `json:"run"`
	syncJSONEvent

	// Version and Watch are set on the start record only.
	Version string `json:"version,omitempty"`
	Watch   bool   `json:"watch,omitempty"`
	// SyncDirs are the folders being watched, on a ready or reloaded record.
	SyncDirs []string `json:"sync_dirs,omitempty"`
}

// The events only the activity log has; the rest are `sync --json`'s.
const (
	activityEventRunStart = "run_start"
	activityEventDrive    = "drive"
	activityEventRunEnd   = "run_end"

	// activityStatusInterrupted is a run the user or the service manager
	// stopped.
	activityStatusInterrupted = "interrupted"
)

// openActivityLog opens the activity log logging asks for. It returns nil
// when the log is off, and, with a warning, when it cannot be opened.
func openActivityLog(logging *config.LoggingConfig, logger *slog.Logger) *activityLog {
	path := config.ActivityLogPath()
	if !logging.ActivityLog || path == "" {
		logger.Debug("activity log is off", slog.Bool("activity_log", logging.ActivityLog), slog.String("path", path))

		return nil
	}

	if err := logfile.RemoveExpired(path, logging.LogRetentionDays); err != nil {
		logger.Warn("could not remove expired activity logs", slog.String("path", path), slog.Any("error", err))
	}
	file, err := logfile.Open(path, diskLogLimits())
	if err != nil {
		logger.Warn("cannot open the activity log; this sync is not recorded in it",
			slog.String("path", path), slog.Any("error", err))
		return nil
	}

	now := time.Now

	return &activityLog{
		file:   file,
		logger: logger,
		now:    now,
		run:    fmt.Sprintf("%s-%d", now().UTC().Format("20060102T150405Z"), os.Getpid()),
	}
}

// startActivityLog opens the activity log the config asks for and records the
// run in it.
func startActivityLog(
	holder *config.Holder, logger *slog.Logger, mounts []multisync.StandaloneMountConfig,
	mode syncdomain.SyncMode, watch, dryRun bool,
) *activityLog {
	activity := openActivityLog(&holder.Config().LoggingConfig, logger)
	activity.Start(mounts, mode, watch, dryRun)

	return activity
}

// Start records a run and the drives it covers.
func (l *activityLog) Start(mounts []multisync.StandaloneMountConfig, mode syncdomain.SyncMode, watch, dryRun bool) {
	if l == nil {
		return
	}

	l.logger.Info("sync run started", slog.String("run", l.run), slog.String("activity_log", config.ActivityLogPath()))
	l.write(&activityRecord{
		syncJSONEvent: syncJSONEvent{Event: activityEventRunStart, Mode: syncModeJSON(mode), DryRun: dryRun},
		Version:       version,
		Watch:         watch,
	})
	for i := range mounts {
		l.write(&activityRecord{syncJSONEvent: *mountJSONEvent(activityEventDrive, &mounts[i], mode, dryRun)})
	}
}

// Hook returns next preceded by the recording of each activity, so a console
// that cannot be written to costs no record.
func (l *activityLog) Hook(next func(multisync.MountActivity)) func(multisync.MountActivity) {
	if l == nil {
		return next
	}

	return func(ma multisync.MountActivity) {
		// A dry run's planned actions did not happen.
		if !ma.Activity.Planned {
			l.write(&activityRecord{syncJSONEvent: *activityJSONEvent(&ma, wholeErrorText)})
		}
		if next != nil {
			next(ma)
		}
	}
}

// Lifecycle returns next preceded by the recording of each watch transition.
func (l *activityLog) Lifecycle(next func(multisync.WatchLifecycleEvent)) func(multisync.WatchLifecycleEvent) {
	if l == nil {
		return next
	}

	return func(event multisync.WatchLifecycleEvent) {
		l.recordLifecycle(&event)
		next(event)
	}
}

func (l *activityLog) recordLifecycle(event *multisync.WatchLifecycleEvent) {
	record := &activityRecord{SyncDirs: event.SyncRoots}
	switch event.Phase {
	case multisync.WatchReady:
		record.Event = "ready"
	case multisync.WatchReloading:
		record.Event = "reloading"
	case multisync.WatchReloaded:
		record.Event = "reloaded"
		if event.Err != nil {
			record.Status = syncJSONStatusFailed
			record.Error = wholeErrorText(event.Err)
		}
	case multisync.WatchStopping:
		record.Event = "stopping"
	case multisync.WatchSignInSaveChanged:
		return // about the saved sign-in, not files; the log file has it
	}
	l.write(record)

	for i := range event.Skipped {
		skipped := &event.Skipped[i]
		l.write(&activityRecord{syncJSONEvent: syncJSONEvent{
			Event: activityEventDrive, Drive: skipped.DisplayName,
			Status: syncJSONStatusFailed, Error: wholeErrorText(skipped.Err),
		}})
	}
	for i := range event.Paused {
		l.write(&activityRecord{syncJSONEvent: syncJSONEvent{
			Event: activityEventDrive, Drive: event.Paused[i].DisplayName, Paused: true,
		}})
	}
}

// Summary records how each drive of a one-shot run ended.
func (l *activityLog) Summary(events []*syncJSONEvent) {
	if l == nil {
		return
	}

	for _, event := range events {
		l.write(&activityRecord{syncJSONEvent: *event})
	}
}

// End records how the run ended and closes the log.
func (l *activityLog) End(ctx context.Context, runErr error) {
	if l == nil {
		return
	}

	record := &activityRecord{syncJSONEvent: syncJSONEvent{Event: activityEventRunEnd, Status: syncJSONStatusDone}}
	switch {
	case errors.Is(context.Cause(ctx), context.Canceled):
		record.Status = activityStatusInterrupted
	case runErr != nil:
		record.Status = syncJSONStatusFailed
	}
	if runErr != nil {
		record.Error = wholeErrorText(runErr)
	}
	l.write(record)
	l.logger.Info("sync run finished", slog.String("run", l.run), slog.String("status", record.Status))

	if err := l.file.Close(); err != nil {
		l.logger.Warn("could not close the activity log", slog.Any("error", err))
	}
}

// write appends one record. A failure is warned about once, until a record
// is written again.
func (l *activityLog) write(record *activityRecord) {
	record.Time = l.now()
	record.Run = l.run
	err := writeJSONLine(l.file, record)

	l.mu.Lock()
	first := err != nil && !l.failing
	l.failing = err != nil
	l.mu.Unlock()

	if first {
		l.logger.Warn("cannot write to the activity log; what sync does now is not recorded in it", slog.Any("error", err))
	}
}

// wholeErrorText is an error's whole chain, for a record read to find out why.
func wholeErrorText(err error) string {
	if err == nil {
		return unknownErrorText
	}

	return err.Error()
}
