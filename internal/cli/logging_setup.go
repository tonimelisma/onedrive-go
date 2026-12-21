// The command logger's construction: console and file handlers, level
// resolution, and swapping the logger once the config is loaded. The writers
// it logs to come from root.go, which owns the process's stdout and stderr.

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/logfile"
	"github.com/tonimelisma/onedrive-go/internal/loglevel"
	"github.com/tonimelisma/onedrive-go/internal/sharedref"
)

// Log format constants for the log_format config setting.
const (
	logFormatText = "text"
	logFormatJSON = "json"
	logFormatAuto = "auto"
)

// parseLogLevel maps a config log_level string to the corresponding
// slog.Level. Returns (level, true) for recognized values, (0, false)
// otherwise. Uses a switch instead of a map to avoid package-level
// mutable state — only 4 entries, so a switch is clearer and faster.
func parseLogLevel(s string) (slog.Level, bool) {
	switch s {
	case "debug":
		return slog.LevelDebug, true
	case "info":
		return slog.LevelInfo, true
	case "warn":
		return slog.LevelWarn, true
	case "error":
		return slog.LevelError, true
	default:
		return 0, false
	}
}

func (cc *CLIContext) replaceCommandLogger(logger *slog.Logger, closer io.Closer) error {
	if cc == nil {
		if closer != nil {
			if closeErr := closer.Close(); closeErr != nil {
				return fmt.Errorf("close replacement command logger: %w", closeErr)
			}
		}

		return nil
	}

	if err := cc.closeCommandLogger(); err != nil {
		if closer != nil {
			if closeErr := closer.Close(); closeErr != nil {
				return errors.Join(err, fmt.Errorf("close replacement command logger: %w", closeErr))
			}
		}

		return err
	}

	if logger != nil {
		cc.Logger = logger
	}
	if cc.logSlot != nil {
		cc.logSlot.Store(cc.Logger)
	}
	cc.logCloser = closer
	if cc.PerfSession != nil && cc.Logger != nil {
		cc.PerfSession.SetLogger(cc.Logger)
	}

	return nil
}

// useLoggingConfig builds the command logger from logging: the console half
// follows the CLI flags, the log-file half follows logging. Called again with
// the settings it already uses, it keeps the current logger, so a command that
// re-reads its config does not reopen the log file or repeat its warnings.
func (cc *CLIContext) useLoggingConfig(logging config.LoggingConfig) error {
	if cc.hasLogging && cc.logging == logging {
		return nil
	}

	drive := &config.ResolvedDrive{LoggingConfig: logging}
	logger, closer, openErr := buildLoggerDualWithStatusWriter(drive, cc.Flags, cc.Status())
	cc.warnAboutLogging(drive, closer != nil, openErr)
	if err := cc.replaceCommandLogger(logger, closer); err != nil {
		return err
	}

	cc.fileLogLevel = nil
	if handle, ok := closer.(*logFileHandle); ok {
		cc.fileLogLevel = handle.level
	}
	cc.logging = logging
	cc.hasLogging = true

	return nil
}

// warnAboutLogging tells the user which logging settings the command logger
// built from drive could not follow: a log file it could not open (openErr;
// the console logs alone), an unknown log_format (the console uses auto) and,
// when the log file is open, an unknown log_level (the file logs at info).
func (cc *CLIContext) warnAboutLogging(drive *config.ResolvedDrive, logFileOpen bool, openErr error) {
	if openErr != nil {
		cc.warnf("Warning: cannot open log file %q: %v\n", drive.LogFilePath(), openErr)
	}
	if _, known := consoleLogFormat(drive); !known {
		cc.warnf("Warning: unknown log_format %q in the config; using auto.\n", drive.LogFormat)
	}
	if _, known := parseLogLevel(drive.LogLevel); logFileOpen && drive.LogLevel != "" && !known {
		cc.warnf("Warning: unknown log_level %q in the config; logging to the log file at info.\n", drive.LogLevel)
	}
}

// applyFileLogLevel moves the log file's level to the config's log_level,
// which a running `sync --watch` reads again on every config reload
// (R-2.8.1). An unknown value keeps the current level and is reported once
// per value, the way the startup warning reports it.
func (cc *CLIContext) applyFileLogLevel(level string) {
	if cc == nil || cc.fileLogLevel == nil {
		return
	}
	if level == "" {
		cc.setFileLogLevel(slog.LevelInfo)
		return
	}
	mapped, ok := parseLogLevel(level)
	if !ok {
		if cc.Logger != nil && cc.lastBadLogLevel != level {
			cc.lastBadLogLevel = level
			cc.Logger.Warn("unknown log_level in the config; keeping the log file's current level",
				slog.String("log_level", level),
			)
		}
		return
	}
	cc.setFileLogLevel(mapped)
}

// setFileLogLevel moves the log file to level and records the change at
// whichever of the two levels still takes an Info record.
func (cc *CLIContext) setFileLogLevel(level slog.Level) {
	from := cc.fileLogLevel.Level()
	if from == level {
		return
	}
	record := func() {
		if cc.Logger != nil {
			cc.Logger.Info("log file level changed", slog.String("from", from.String()), slog.String("to", level.String()))
		}
	}
	if level > from {
		record()
		cc.fileLogLevel.Set(level)
		return
	}
	cc.fileLogLevel.Set(level)
	record()
}

// applyLogLevelFunc returns the command's log-level setter for the watch
// orchestrator to call after a reload, or nil outside a CLI context.
func applyLogLevelFunc(ctx context.Context) func(string) {
	cc := cliContextFrom(ctx)
	if cc == nil {
		return nil
	}

	return cc.applyFileLogLevel
}

// logFileHandle is the log file plus the level variable its handler reads,
// so a reload can move the level without reopening the file.
type logFileHandle struct {
	io.Closer
	level *slog.LevelVar
}

// attachConfiguredLogging gives the command the log file the config asks for
// before any command work runs. Commands that skip the strict config load
// (auth, drive, status, sync, shared targets) used to keep the flag-only
// bootstrap logger, so their INFO records -- the performance summary above
// all -- never reached the log file. A config that cannot be
// read logs to the default place, and the command reports the problem itself
// if it needs the config. bootstrapLogger takes what the config read logs.
func (cc *CLIContext) attachConfiguredLogging(bootstrapLogger *slog.Logger) error {
	rawCfg, _, err := config.LoadOrDefaultLenient(cc.CfgPath, bootstrapLogger)
	if err != nil {
		if logErr := cc.useLoggingConfig(config.DefaultConfig().LoggingConfig); logErr != nil {
			return logErr
		}
		cc.Logger.Debug("config unreadable; logging with the default settings", slog.Any("error", err))

		return nil
	}

	return cc.useLoggingConfig(rawCfg.LoggingConfig)
}

// commandLogSlotKey is the context key of the slot the command logger is
// published in.
type commandLogSlotKey struct{}

// withCommandLogSlot returns ctx with an empty slot for the command logger.
// The signal handler starts before the command has a logger and runs beside
// it, so it reads the logger from here (recordSignal).
func withCommandLogSlot(ctx context.Context) context.Context {
	return context.WithValue(ctx, commandLogSlotKey{}, new(atomic.Pointer[slog.Logger]))
}

// commandLogSlotFrom is ctx's slot for the command logger, or nil.
func commandLogSlotFrom(ctx context.Context) *atomic.Pointer[slog.Logger] {
	slot, ok := ctx.Value(commandLogSlotKey{}).(*atomic.Pointer[slog.Logger])
	if !ok {
		return nil
	}

	return slot
}

// logCommandStarted records which command runs, where and with what. Any
// flag or argument may hold a sharing link, so each goes through
// sharedref.RedactLinks.
func (cc *CLIContext) logCommandStarted(cmd *cobra.Command, args []string) {
	cc.startedAt = time.Now()
	cc.commandPath = cmd.CommandPath()

	var flags []string
	cmd.Flags().Visit(func(flag *pflag.Flag) {
		value := flag.Value.String()
		if list, ok := flag.Value.(pflag.SliceValue); ok {
			value = strings.Join(list.GetSlice(), ",")
		}
		flags = append(flags, flag.Name+"="+sharedref.RedactLinks(value))
	})
	safeArgs := make([]string, len(args))
	for i, arg := range args {
		safeArgs[i] = sharedref.RedactLinks(arg)
	}

	cc.Logger.Info("command started",
		slog.String("command", cc.commandPath),
		slog.Any("flags", flags),
		slog.Any("args", safeArgs),
		slog.String("version", version),
		slog.String("os", runtime.GOOS),
		slog.String("arch", runtime.GOARCH),
		slog.String("go_version", runtime.Version()),
		slog.Int("pid", os.Getpid()),
		slog.String("config_path", cc.CfgPath),
		slog.String("data_dir", config.DefaultDataDir()),
		slog.String("log_file", cc.logging.LogFilePath()),
		slog.String("log_level", cc.logging.LogLevel),
		slog.String("log_format", cc.logging.LogFormat),
		slog.Int("log_retention_days", cc.logging.LogRetentionDays),
	)
}

// logCommandFinished records how the command ended, before main writes its
// error: that is the last line the terminal shows, at every verbosity. A
// command whose context was never built has no log to say it in.
func logCommandFinished(cmd *cobra.Command, exitCode int, stopRequested bool, err error) {
	cc := rootCLIContext(cmd)
	if cc == nil || cc.Logger == nil {
		return
	}

	attrs := []slog.Attr{
		slog.String("command", cc.commandPath),
		slog.Int("exit_code", exitCodeAfterStatusStream(exitCode, cc.StatusError())),
		slog.Bool("stop_requested", stopRequested),
		slog.Int64("duration_ms", time.Since(cc.startedAt).Milliseconds()),
	}
	if err != nil {
		attrs = append(attrs, slog.String("error", sharedref.RedactLinks(err.Error())))
	}
	cc.Logger.LogAttrs(cmd.Context(), slog.LevelInfo, "command finished", attrs...)
}

func (cc *CLIContext) closeCommandLogger() error {
	if cc == nil || cc.logCloser == nil {
		return nil
	}

	closer := cc.logCloser
	cc.logCloser = nil
	if err := closer.Close(); err != nil {
		return fmt.Errorf("close command logger: %w", err)
	}

	return nil
}

// buildLoggerWithStatusWriter creates an slog.Logger configured by CLI flags
// for console output on statusWriter (stderr when nil). Configured log_level
// applies only to file logging so ordinary command output stays quiet unless
// the user asks for verbosity with --verbose or --debug.
func buildLoggerWithStatusWriter(cfg *config.ResolvedDrive, flags CLIFlags, statusWriter io.Writer) *slog.Logger {
	level := resolveConsoleLogLevel(flags)
	opts := &slog.HandlerOptions{Level: level}

	return slog.New(buildHandlerWithStatusWriter(statusWriterOrDefault(statusWriter), cfg, opts))
}

// resolveConsoleLogLevel sets the console half of the command logger. The
// console and the log file have separate levels by design (R-6.6.2, R-6.6.3):
// INFO records are operational history -- performance summaries (R-6.6.14),
// plan counts, runner lifecycle -- that the log file keeps at its default
// level, while the default console starts at NOTICE and shows them only with
// --verbose/--debug. NOTICE is the all-clear after a warning (R-6.6.30), so a
// console that showed the warning also shows its recovery. What a person must
// see at default verbosity (activity, summaries, startup lines) is written by
// the command itself, not logged.
func resolveConsoleLogLevel(flags CLIFlags) slog.Level {
	level := loglevel.Notice

	if flags.Verbose {
		level = slog.LevelInfo
	}

	if flags.Debug {
		level = slog.LevelDebug
	}

	if flags.Quiet {
		level = slog.LevelError
	}

	return level
}

// resolveFileLogLevel is the log file's level: the config's log_level, or
// info when it is empty or names no level (useLoggingConfig warns about it).
func resolveFileLogLevel(cfg *config.ResolvedDrive) slog.Level {
	if cfg != nil && cfg.LogLevel != "" {
		if mapped, ok := parseLogLevel(cfg.LogLevel); ok {
			return mapped
		}
	}

	return slog.LevelInfo
}

// buildHandlerWithStatusWriter creates the console's slog.Handler on w, the
// status stream (typically os.Stderr), in the format consoleLogFormat reads
// from cfg, so the bootstrap logger (a nil cfg) and the configured logger
// render the same way.
func buildHandlerWithStatusWriter(w io.Writer, cfg *config.ResolvedDrive, opts *slog.HandlerOptions) slog.Handler {
	format, _ := consoleLogFormat(cfg)
	switch format {
	case logFormatJSON:
		return slog.NewJSONHandler(w, withLevelNames(opts))
	case logFormatText:
		return slog.NewTextHandler(w, withLevelNames(opts))
	default:
		return autoConsoleHandler(w, opts)
	}
}

// consoleLogFormat is the console format cfg's log_format names: json, text
// or auto, with auto for a nil config or an empty value. known is false for a
// value that names no format, which means auto too (useLoggingConfig warns
// about it).
func consoleLogFormat(cfg *config.ResolvedDrive) (format string, known bool) {
	if cfg == nil || cfg.LogFormat == "" {
		return logFormatAuto, true
	}

	switch cfg.LogFormat {
	case logFormatJSON, logFormatText, logFormatAuto:
		return cfg.LogFormat, true
	default:
		return logFormatAuto, false
	}
}

// autoConsoleHandler picks the console log style for the default "auto"
// format. The console is for people, so it is never JSON here (structured
// history belongs in log_file): the journal gets priority-prefixed lines
// without timestamps, default verbosity gets plain "Warning: ..." lines, and
// --verbose/--debug get full timestamped key=value detail. At default
// verbosity both styles also drop the sync log schema identifiers
// (isInternalLogField); the log file and --verbose/--debug keep them.
func autoConsoleHandler(w io.Writer, opts *slog.HandlerOptions) slog.Handler {
	if isWriterJournal(w) {
		journal := newConsoleLogHandler(w, opts.Level, consoleLogJournal)
		journal.showInternalFields = opts.Level != nil && journalShowsInternalFields(opts.Level.Level())

		return journal
	}

	if opts.Level != nil && opts.Level.Level() >= loglevel.Notice {
		return newConsoleLogHandler(w, opts.Level, consoleLogHuman)
	}

	return slog.NewTextHandler(w, withLevelNames(opts))
}

// withLevelNames returns opts with NOTICE printed by name instead of slog's
// "INFO+2". The caller's options are not modified.
func withLevelNames(opts *slog.HandlerOptions) *slog.HandlerOptions {
	named := slog.HandlerOptions{ReplaceAttr: loglevel.ReplaceLevelName}
	if opts != nil {
		named = *opts
		if named.ReplaceAttr == nil {
			named.ReplaceAttr = loglevel.ReplaceLevelName
		}
	}

	return &named
}

// journalShowsInternalFields reports whether journal lines at consoleLevel
// keep the sync log schema fields: only --verbose/--debug (below WARN) do.
func journalShowsInternalFields(consoleLevel slog.Level) bool {
	return consoleLevel < loglevel.Notice
}

// isWriterJournal reports whether w is a file that systemd connected to the
// journal.
func isWriterJournal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}

	return fileIsJournalStream(f, os.Getenv("JOURNAL_STREAM"))
}

// fdProvider is implemented by types that expose a file descriptor (e.g., *os.File).
type fdProvider interface {
	Fd() uintptr
}

// isWriterTTY checks whether w is a terminal. Returns false for non-file
// writers (buffers, pipes, log files), ensuring "auto" format selects JSON
// when output is redirected.
func isWriterTTY(w io.Writer) bool {
	f, ok := w.(fdProvider)
	if !ok {
		return false
	}

	return isatty.IsTerminal(f.Fd())
}

// multiHandler fans out log records to multiple slog.Handler instances.
// Each handler independently filters by level, so a console handler at Error
// and a file handler at Debug can coexist without the console being flooded.
type multiHandler struct {
	handlers []slog.Handler
}

// Enabled returns true if any handler accepts the level (OR semantics).
func (m *multiHandler) Enabled(ctx context.Context, level slog.Level) bool {
	for _, h := range m.handlers {
		if h.Enabled(ctx, level) {
			return true
		}
	}

	return false
}

// Handle dispatches the record to every handler that accepts its level.
//
// One handler failing must not deprive the others of the record. The console
// and file handlers exist precisely because they fail independently: a
// terminal that goes away when output is piped into a command that exits
// early, or a log file on a full disk. Returning at the first error would let
// a broken console silently stop file logging, which is the half most worth
// keeping.
//
//nolint:gocritic // slog.Handler interface requires value receiver for Record
func (m *multiHandler) Handle(ctx context.Context, r slog.Record) error {
	var errs []error

	for _, h := range m.handlers {
		if !h.Enabled(ctx, r.Level) {
			continue
		}

		if err := h.Handle(ctx, r); err != nil {
			errs = append(errs, fmt.Errorf("handle log record: %w", err))
		}
	}

	return errors.Join(errs...)
}

// WithAttrs returns a new multiHandler where each inner handler has the attrs.
func (m *multiHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	handlers := make([]slog.Handler, len(m.handlers))
	for i, h := range m.handlers {
		handlers[i] = h.WithAttrs(attrs)
	}

	return &multiHandler{handlers: handlers}
}

// withTimestamps returns a new multiHandler whose human console handlers
// (consoleTimestamper) stamp each line with the time of day now returns; the
// other handlers are kept as they are.
func (m *multiHandler) withTimestamps(now func() time.Time) slog.Handler {
	handlers := make([]slog.Handler, len(m.handlers))
	for i, h := range m.handlers {
		handlers[i] = h
		if stamper, ok := h.(consoleTimestamper); ok {
			handlers[i] = stamper.withTimestamps(now)
		}
	}

	return &multiHandler{handlers: handlers}
}

// WithGroup returns a new multiHandler where each inner handler has the group.
func (m *multiHandler) WithGroup(name string) slog.Handler {
	handlers := make([]slog.Handler, len(m.handlers))
	for i, h := range m.handlers {
		handlers[i] = h.WithGroup(name)
	}

	return &multiHandler{handlers: handlers}
}

// Each log on disk, the log file and the activity log, keeps at most
// diskLogRotations+1 files of diskLogMaxBytes: 100 MB.
const (
	diskLogMaxBytes  = 20 * 1000 * 1000
	diskLogRotations = 4
)

func diskLogLimits() logfile.Limits {
	return logfile.Limits{MaxBytes: diskLogMaxBytes, Rotations: diskLogRotations}
}

// buildLoggerDualWithStatusWriter creates an slog.Logger with optional dual
// output. When cfg.LogFile is set, logs go to both statusWriter (stderr when
// nil; console format, CLI-flag-driven level) and the file (JSON format,
// config log_level-driven level). Returns an io.Closer for the log file (nil
// when no file is used) and, when the file could not be opened, why: the
// logger then writes to the console alone. It writes no warning itself; the
// command context does (useLoggingConfig).
func buildLoggerDualWithStatusWriter(
	cfg *config.ResolvedDrive, flags CLIFlags, statusWriter io.Writer,
) (*slog.Logger, io.Closer, error) {
	if cfg == nil || cfg.LogFilePath() == "" {
		return buildLoggerWithStatusWriter(cfg, flags, statusWriter), nil, nil
	}

	// Retention runs before the open, so an expired current log is removed and
	// the open starts it afresh. What it could not do is reported once, through
	// the logger built here; it never keeps the log from opening.
	retentionErr := logfile.RemoveExpired(cfg.LogFilePath(), cfg.LogRetentionDays)
	logger, closer, openErr := buildFileLogger(cfg, flags, statusWriter)
	if retentionErr != nil {
		logger.Warn("could not remove expired log files",
			slog.String("log_file", cfg.LogFilePath()),
			slog.Any("error", retentionErr),
		)
	}

	return logger, closer, openErr
}

// buildFileLogger opens cfg.LogFile and builds the dual console and file
// logger on it, falling back to the console alone, and returning why, when
// the file cannot be opened.
func buildFileLogger(cfg *config.ResolvedDrive, flags CLIFlags, statusWriter io.Writer) (*slog.Logger, io.Closer, error) {
	f, err := logfile.Open(cfg.LogFilePath(), diskLogLimits())
	if err != nil {
		// The warning names the log file and prints this as its reason.
		return buildLoggerWithStatusWriter(cfg, flags, statusWriter), nil, err
	}

	// Console handler: CLI-flag-driven level, config-driven format.
	consoleLevel := resolveConsoleLogLevel(flags)
	consoleHandler := buildHandlerWithStatusWriter(
		statusWriterOrDefault(statusWriter),
		cfg,
		&slog.HandlerOptions{Level: consoleLevel},
	)

	// File handler: config-driven level, always JSON for machine parsing.
	// The level is a variable so a config reload can move it (R-2.8.1).
	fileLevel := new(slog.LevelVar)
	fileLevel.Set(resolveFileLogLevel(cfg))
	fileHandler := slog.NewJSONHandler(f, &slog.HandlerOptions{Level: fileLevel, ReplaceAttr: loglevel.ReplaceLevelName})

	return slog.New(&multiHandler{handlers: []slog.Handler{consoleHandler, fileHandler}}), &logFileHandle{Closer: f, level: fileLevel}, nil
}
