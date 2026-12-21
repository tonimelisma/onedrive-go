package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/multisync"
	"github.com/tonimelisma/onedrive-go/internal/perf"
	"github.com/tonimelisma/onedrive-go/internal/sdnotify"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

func standaloneMountSelectionFromResolvedDrives(drives []*config.ResolvedDrive) multisync.StandaloneMountSelection {
	selection := multisync.StandaloneMountSelection{
		Mounts:         make([]multisync.StandaloneMountConfig, 0, len(drives)),
		StartupResults: make([]multisync.MountStartupResult, 0),
	}
	for i := range drives {
		mount, err := standaloneMountConfigFromResolvedDrive(i, drives[i])
		if err != nil {
			selection.StartupResults = append(selection.StartupResults, standaloneMountStartupFailure(i, drives[i], err))
			continue
		}
		selection.Mounts = append(selection.Mounts, mount)
	}

	return selection
}

func logStandaloneSelection(selection *multisync.StandaloneMountSelection, logger *slog.Logger) {
	for i := range selection.Mounts {
		mount := &selection.Mounts[i]
		logger.Debug("drive selected for sync",
			slog.String("drive", mount.CanonicalID.String()),
			slog.String("sync_dir", mount.SyncRoot),
			slog.String("state_db", mount.StatePath),
			slog.Bool("paused", mount.Paused),
			slog.Bool("websocket", mount.EnableWebsocket),
			slog.Bool("delta_capable", mount.RemoteRootDeltaCapable),
		)
	}
	for i := range selection.StartupResults {
		failed := &selection.StartupResults[i]
		logger.Debug("drive cannot start with its settings",
			slog.String("drive", failed.Identity.MountID), slog.Any("error", failed.Err))
	}
}

func standaloneMountConfigFromResolvedDrive(
	selectionIndex int,
	rd *config.ResolvedDrive,
) (multisync.StandaloneMountConfig, error) {
	if rd == nil {
		return multisync.StandaloneMountConfig{}, errors.New("resolved drive is required")
	}

	if !rd.Paused {
		if err := config.ValidateResolvedForSync(rd); err != nil {
			return multisync.StandaloneMountConfig{}, fmt.Errorf("validate sync config for %s: %w", rd.CanonicalID, err)
		}
	}

	statePath := rd.StatePath()
	if statePath == "" {
		return multisync.StandaloneMountConfig{}, fmt.Errorf("state path is required for %s", rd.CanonicalID)
	}

	tokenOwnerCanonical, err := config.TokenAccountCanonicalID(rd.CanonicalID)
	if err != nil {
		return multisync.StandaloneMountConfig{}, fmt.Errorf("token owner for %s: %w", rd.CanonicalID, err)
	}

	minFreeSpace, err := config.ParseSize(rd.MinFreeSpace)
	if err != nil {
		return multisync.StandaloneMountConfig{}, fmt.Errorf("invalid min_free_space %q for %s: %w", rd.MinFreeSpace, rd.CanonicalID, err)
	}

	accountEmail := tokenOwnerCanonical.Email()
	if accountEmail == "" {
		accountEmail = rd.CanonicalID.Email()
	}

	return multisync.StandaloneMountConfig{
		SelectionIndex:         selectionIndex,
		CanonicalID:            rd.CanonicalID,
		DisplayName:            rd.DisplayName,
		SyncRoot:               rd.SyncDir,
		StatePath:              statePath,
		RemoteDriveID:          rd.DriveID,
		RemoteRootItemID:       rd.RemoteRootItemID,
		TokenOwnerCanonical:    tokenOwnerCanonical,
		AccountEmail:           accountEmail,
		Paused:                 rd.Paused,
		EnableWebsocket:        rd.Websocket,
		RemoteRootDeltaCapable: rd.RemoteRootDeltaCapable,
		TransferWorkers:        rd.TransferWorkers,
		CheckWorkers:           rd.CheckWorkers,
		MinFreeSpaceBytes:      minFreeSpace,
		ContentFilter:          contentFilterConfigFor(&rd.DriveFilterConfig),
	}, nil
}

func standaloneMountStartupFailure(
	selectionIndex int,
	rd *config.ResolvedDrive,
	err error,
) multisync.MountStartupResult {
	result := multisync.MountStartupResult{
		SelectionIndex: selectionIndex,
		Status:         multisync.MountStartupFatal,
		Err:            err,
	}
	if rd != nil {
		result.Identity = multisync.MountIdentity{
			MountID:        rd.CanonicalID.String(),
			ProjectionKind: multisync.MountProjectionStandalone,
			CanonicalID:    rd.CanonicalID,
		}
		result.DisplayName = rd.DisplayName
	}

	return result
}

type syncDaemonOrchestrator interface {
	RunWatch(context.Context, syncdomain.SyncMode, syncengine.WatchOptions) error
}

type syncDaemonOrchestratorFactory func(*multisync.OrchestratorConfig) syncDaemonOrchestrator

func defaultSyncDaemonOrchestratorFactory(cfg *multisync.OrchestratorConfig) syncDaemonOrchestrator {
	return multisync.NewOrchestrator(cfg)
}

// runSyncDaemon starts multi-mount watch mode via the Orchestrator. The Unix
// control socket prevents duplicate sync owners and handles reload/status/user
// intent RPCs.
func runSyncDaemon(
	ctx context.Context,
	holder *config.Holder,
	selectors []string,
	mode syncdomain.SyncMode,
	opts syncengine.WatchOptions,
	logger *slog.Logger,
	statusWriter io.Writer,
	controlSocketPath string,
	console *syncConsole,
	notifier *sdnotify.Notifier,
) error {
	return runSyncDaemonWithFactory(
		ctx,
		holder,
		selectors,
		mode,
		opts,
		logger,
		statusWriter,
		controlSocketPath,
		console,
		notifier,
		defaultSyncDaemonOrchestratorFactory,
	)
}

// watchStartWarning writes the warning of a drive that did not start. One
// stderr refuses is recorded like a refused status line, for main to read
// once the watch has stopped.
func watchStartWarning(cc *CLIContext, statusWriter io.Writer, logger *slog.Logger) func(multisync.StartupWarning) {
	return func(warning multisync.StartupWarning) {
		err := writeWatchStartWarnings(statusWriter, warning)
		switch {
		case err == nil:
		case cc != nil:
			cc.recordStatusError(fmt.Errorf("write warning: %w", err))
		default:
			logger.Warn(startWarningUnwrittenMessage, slog.Any("error", err))
		}
	}
}

func runSyncDaemonWithFactory(
	ctx context.Context,
	holder *config.Holder,
	selectors []string,
	mode syncdomain.SyncMode,
	opts syncengine.WatchOptions,
	logger *slog.Logger,
	statusWriter io.Writer,
	controlSocketPath string,
	console *syncConsole,
	notifier *sdnotify.Notifier,
	orchestratorFactory syncDaemonOrchestratorFactory,
) (err error) {
	if orchestratorFactory == nil {
		orchestratorFactory = defaultSyncDaemonOrchestratorFactory
	}

	// Under a Type=notify unit (R-6.6.32): readiness, reload and stop
	// transitions come from the watch loop; a failed run leaves its reason
	// as the final STATUS=.
	serviceNotifier := newSyncNotifier(notifier, logger, console)
	defer func() { serviceNotifier.failed(err) }()
	// A helper goroutine of the watch that panics (the keepalive here, or one
	// of the command's: the signal handler, the performance logger) cancels
	// the watch with the panic as the cause; the watch drains as on a stop,
	// and the cause is its error.
	ctx, failWatch := context.WithCancelCause(ctx)
	defer failWatch(nil)
	stopWatchdog := startSyncWatchdog(ctx, serviceNotifier, failWatch)
	defer stopWatchdog()
	// Include paused drives — Orchestrator handles pause/resume internally.
	drives, err := config.ResolveDrives(holder.Config(), selectors, true, logger)
	if err != nil {
		return fmt.Errorf("resolve drives: %w", err)
	}

	if len(drives) == 0 {
		return errNoDrivesConfigured()
	}
	standaloneSelection := standaloneMountSelectionFromResolvedDrives(drives)
	logStandaloneSelection(&standaloneSelection, logger)

	cc := cliContextFrom(ctx)
	runtime := cc.syncSessionRuntime(holder, logger)

	debugEventHook, closeDebugEvents, err := openSyncDebugEventHookFromEnv(logger)
	if err != nil {
		return fmt.Errorf("open sync debug event sink: %w", err)
	}
	if closeDebugEvents != nil {
		defer func() {
			if closeErr := closeDebugEvents(); closeErr != nil {
				if err == nil {
					err = closeErr
					return
				}

				logger.Warn("debug event sink close failed", slog.Any("error", closeErr))
			}
		}()
	}

	activity := startActivityLog(holder, logger, standaloneSelection.Mounts, mode, true, false)
	defer func() { activity.End(ctx, err) }()

	orch := orchestratorFactory(&multisync.OrchestratorConfig{
		Holder:                 holder,
		StandaloneMounts:       standaloneSelection.Mounts,
		InitialStartupResults:  standaloneSelection.StartupResults,
		ReloadStandaloneMounts: reloadStandaloneMountsFunc(selectors, logger),
		Runtime:                runtime,
		DataDir:                config.DefaultDataDir(),
		Logger:                 logger,
		ControlSocketPath:      controlSocketPath,
		StartWarning:           watchStartWarning(cc, statusWriter, logger),
		DebugEventHook:         debugEventHook,
		ActivityHook:           activity.Hook(console.ActivityHook()),
		ProgressHook:           console.ProgressHook(),
		WatchLifecycle:         activity.Lifecycle(serviceNotifier.lifecycle),
		PerfParent:             perf.FromContext(ctx),
		ApplyLogLevel:          applyLogLevelFunc(ctx),
		AccountInCatalog:       catalogHoldsAccount,
	})

	if beating, ok := orch.(interface {
		LoopAlive() (bool, string, time.Duration)
	}); ok {
		alive := loopAliveFunc(beating.LoopAlive)
		serviceNotifier.loopAlive.Store(&alive)
	}

	console.Watching(standaloneSelection.Mounts, mode)

	// A keepalive's panic is the cause of this function's own context, which
	// main cannot see: it replaces the stop it caused and joins any failure
	// the watch ended with on its way out.
	stopProgress := console.StartProgress(ctx, logger)
	defer stopProgress()
	watchErr := withCommandPanic(ctx, orch.RunWatch(ctx, mode, opts))
	stopProgress()
	if watchErr != nil {
		// The terminal gets the message through main; the log file gets it
		// here, so a watch that refuses to start (its sync folder missing,
		// another sync owning the socket) leaves a trace where the rest of
		// its history is (R-6.6.35). The console leaves this record out, or
		// the terminal would print the failure twice.
		logger.Error(watchStoppedWithErrorMessage, slog.Any("error", watchErr), logFileOnly())
		// The orchestrator's error already says what failed; a "run watch
		// sync:" prefix only lengthened the line main prints.
		return formatWatchStartupError(watchErr)
	}

	console.Stopped()

	// A watch that stopped cleanly but could not write its output fails, as
	// a one-shot run does: the warning said so when it happened.
	return console.OutputError()
}

// watchStoppedWithErrorMessage is the log-file record of a watch that ended
// with an error (R-6.6.35).
const watchStoppedWithErrorMessage = "sync --watch stopped with an error"

func reloadStandaloneMountsFunc(
	selectors []string,
	logger *slog.Logger,
) func(*config.Config) (multisync.StandaloneMountSelection, error) {
	selectors = append([]string(nil), selectors...)

	return func(cfg *config.Config) (multisync.StandaloneMountSelection, error) {
		drives, err := config.ResolveDrives(cfg, selectors, false, logger)
		if err != nil {
			return multisync.StandaloneMountSelection{}, fmt.Errorf("resolve drives: %w", err)
		}

		selection := standaloneMountSelectionFromResolvedDrives(drives)
		logStandaloneSelection(&selection, logger)

		return selection, nil
	}
}

// parsePollInterval converts the config poll_interval string to a
// time.Duration. Returns 0 (use default) if the string is empty or invalid.
// The value has already been validated by config loading, so parse failure
// is not expected in practice.
func parsePollInterval(s string) time.Duration {
	return parseDurationOrZero(s)
}

// parseDurationOrZero converts a duration string to time.Duration, returning
// 0 (use default) if the string is empty or invalid. Config values have
// already been validated by config loading.
func parseDurationOrZero(s string) time.Duration {
	if s == "" {
		return 0
	}

	d, err := time.ParseDuration(s)
	if err != nil {
		return 0
	}

	return d
}

// catalogHoldsAccount reports whether the catalog holds account, the check a
// watch runner makes before it starts an engine
// (multisync.OrchestratorConfig.AccountInCatalog).
func catalogHoldsAccount(account driveid.CanonicalID) (bool, error) {
	catalog, err := config.LoadCatalog()
	if err != nil {
		return false, fmt.Errorf("load the catalog: %w", err)
	}
	_, found := catalog.AccountByCanonicalID(account)

	return found, nil
}
