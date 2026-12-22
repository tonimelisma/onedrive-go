package cli

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/tonimelisma/onedrive-go/internal/synccontrol"
)

func newPauseCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "pause [duration]",
		Short: "Pause syncing for a drive",
		Long: `Pause syncing for the specified drive. An optional duration argument
(e.g., "2h", "30m", "1d") schedules automatic resume after the interval.

Without a duration, the drive stays paused until manually resumed.
A running sync --watch picks up the change immediately.

Examples:
  onedrive-go pause --drive personal:user@example.com
  onedrive-go pause --drive personal:user@example.com 2h
  onedrive-go pause --drive personal:user@example.com 1d`,
		Annotations: map[string]string{skipConfigAnnotation: skipConfigValue},
		RunE:        runPause,
		Args:        cobra.MaximumNArgs(1),
	}
}

func runPause(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()

	return runPauseCommand(ctx, mustCLIContext(ctx), time.Now, args)
}

// notifyDaemon attempts to ask a running sync owner to reload configuration.
// Non-fatal: if no daemon is running, prints a note instead.
func notifyDaemon(ctx context.Context, cc *CLIContext) {
	notifyDaemonWithOptions(ctx, cc, true)
}

func notifyDaemonIfRunning(ctx context.Context, cc *CLIContext) {
	notifyDaemonWithOptions(ctx, cc, false)
}

// daemonBusyNote is the outcome when a running watch did not answer in time.
// It is true because the change is already saved and a running watch rereads
// its config file on its own (watch_config_file.go): it applies the change
// once its loop is free, whether or not this command waited for it.
const daemonBusyNote = "The running 'sync --watch' is busy; it will pick up the change when it is free.\n"

// notifyDaemonWithOptions tells the user, after a config change is saved, what
// the running sync did with it. Each outcome has its own sentence, and "the
// change applies when sync next starts" is said only when no running watch
// will apply it.
func notifyDaemonWithOptions(ctx context.Context, cc *CLIContext, reportNoDaemon bool) {
	probe, err := probeControlOwner(ctx, cc.Logger)
	switch probe.state {
	case controlOwnerStateWatchOwner:
	case controlOwnerStatePathUnavailable:
		cc.Statusf("Note: onedrive-go cannot use its control socket path (%v), so a running 'sync --watch' "+
			"cannot be told; the change applies when sync next starts.\n", err)
		return
	case controlOwnerStateNoSocket:
		if !reportNoDaemon {
			return
		}
		cc.Statusf("No 'sync --watch' is running; the change applies the next time sync runs.\n")
		return
	case controlOwnerStateOneShotOwner:
		cc.Statusf("Note: a one-time sync is running; the change applies the next time sync runs.\n")
		return
	case controlOwnerStateUnresponsive:
		cc.Statusf(daemonBusyNote)
		return
	case controlOwnerStateProbeFailed:
		cc.Statusf("Note: could not check for a running 'sync --watch' (%v); one that is running picks the change up "+
			"from the config file, otherwise the change applies when sync next starts.\n", err)
		return
	}

	reloadStatus, err := probe.client.reload(ctx)
	if err != nil {
		reportDaemonReloadError(cc, err)
		return
	}
	if reloadStatus == synccontrol.StatusReloadInProgress {
		cc.Statusf("The running 'sync --watch' is applying the change.\n")
		return
	}
	cc.Statusf("The running 'sync --watch' picked up the change.\n")
}

func reportDaemonReloadError(cc *CLIContext, err error) {
	var daemonErr *controlDaemonError
	switch {
	case errors.As(err, &daemonErr) && daemonErr.code == synccontrol.ErrorReloadFailed:
		// The change is saved, but the running sync rejected it and kept
		// its old settings: that needs the user's attention.
		cc.warnf("Warning: %s\n", daemonErr.message)
	case controlOwnerDidNotAnswer(err):
		cc.Statusf(daemonBusyNote)
	case isControlSocketGone(err):
		cc.Statusf("Note: the running 'sync --watch' stopped before it could be told; the change applies when sync next starts.\n")
	default:
		cc.Statusf("Note: could not tell the running 'sync --watch' about the change (%v); it rereads its config file "+
			"on its own and picks the change up.\n", err)
	}
}

const day = 24 * time.Hour

// parseDuration parses a pause's duration: Go's syntax ("2h30m"), with whole
// days in front if wanted ("1d", "1d12h").
func parseDuration(s string) (time.Duration, error) {
	errFormat := errors.New("expected format like 30m, 2h, 1d, or 1h30m")
	if s == "" {
		return 0, errFormat
	}

	var total time.Duration
	rest := s
	if days, after, found := strings.Cut(s, "d"); found {
		n, err := strconv.ParseUint(days, 10, 63)
		if errors.Is(err, strconv.ErrRange) || n > uint64(math.MaxInt64/day) {
			return 0, errors.New("duration is too long")
		}
		if err != nil {
			return 0, errFormat
		}
		total, rest = time.Duration(n)*day, after
	}
	if rest != "" {
		d, err := time.ParseDuration(rest)
		if err != nil || d < 0 && total > 0 {
			return 0, errFormat
		}
		if total > math.MaxInt64-max(d, 0) {
			return 0, errors.New("duration is too long")
		}
		total += d
	}
	if total <= 0 {
		return 0, errors.New("duration must be positive")
	}

	return total, nil
}
