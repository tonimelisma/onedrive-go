package cli

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/multisync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

func syncStateResetCommand(canonicalID driveid.CanonicalID) string {
	return fmt.Sprintf("onedrive-go drive reset-sync-state --drive %s", shellQuoteArg(canonicalID.String()))
}

func syncPauseDriveCommand(canonicalID driveid.CanonicalID) string {
	return fmt.Sprintf("onedrive-go pause --drive %s", shellQuoteArg(canonicalID.String()))
}

func formatStartupResultMessage(result *multisync.MountStartupResult) string {
	if result == nil {
		return ""
	}

	switch result.Status {
	case multisync.MountStartupRunnable:
		return ""
	case multisync.MountStartupPaused:
		return "mount is paused"
	case multisync.MountStartupIncompatibleStore:
		return formatStateStoreIncompatibleMessage(&result.Identity, result.Err)
	case multisync.MountStartupFatal:
		if result.Err == nil {
			return ""
		}
		return result.Err.Error() + startupSignInAdvice(result.Err)
	}

	return ""
}

// startupSignInAdvice ends the message of a drive that could not start with
// the command that signs its account in, "" when signing in would not help.
func startupSignInAdvice(err error) string {
	var unknown *driveops.UnknownDriveError
	switch {
	case errors.As(err, &unknown):
		return "; run 'onedrive-go login --account " + unknown.AccountEmail + "' to set it up again"
	case errors.Is(err, graph.ErrNotLoggedIn):
		return "; run 'onedrive-go login' first"
	default:
		return ""
	}
}

func formatStateStoreIncompatibleMessage(identity *multisync.MountIdentity, err error) string {
	var incompatibleErr *syncstore.StateStoreIncompatibleError
	if !errors.As(err, &incompatibleErr) {
		if err == nil {
			return ""
		}
		return err.Error()
	}

	if identity.IsStandalone() && incompatibleErr.Reason == syncstore.StateStoreIncompatibleReasonNewerVersion {
		// A reset does not fix a store a newer version wrote; it throws that
		// version's state away. The newer binary comes first (R-2.5.9).
		return fmt.Sprintf(
			"%s. To continue, run the newer onedrive-go that wrote it; to keep syncing other drives "+
				"meanwhile, pause this one ('%s'); or, to start this drive's sync state over with this version, "+
				"run '%s'.",
			incompatibleErr.Error(),
			syncPauseDriveCommand(identity.CanonicalID),
			syncStateResetCommand(identity.CanonicalID),
		)
	}
	if identity.IsStandalone() {
		return fmt.Sprintf(
			"%s. To continue, pause this drive ('%s'), rerun sync with --drive naming only the other drives, "+
				"or start this drive's sync state over with '%s'.",
			incompatibleErr.Error(),
			syncPauseDriveCommand(identity.CanonicalID),
			syncStateResetCommand(identity.CanonicalID),
		)
	}

	label := identity.Label()
	if label == "" {
		label = "managed child mount"
	}
	statePath := ""
	if identity != nil && identity.MountID != "" {
		statePath = config.MountStatePath(identity.MountID)
	}
	if statePath != "" {
		return fmt.Sprintf(
			"%s. Managed shortcut mount %s is controlled by its parent drive and OneDrive shortcut. "+
				"Inspect its state DB at %s, or remove/recreate the shortcut if this persists.",
			incompatibleErr.Error(),
			label,
			statePath,
		)
	}

	return fmt.Sprintf(
		"%s. Managed shortcut mount %s is controlled by its parent drive and OneDrive shortcut.",
		incompatibleErr.Error(),
		label,
	)
}

func formatStateStoreIncompatibleError(identity *multisync.MountIdentity, err error) error {
	message := formatStateStoreIncompatibleMessage(identity, err)
	if message == "" {
		return err
	}

	return newPresentedError(message, err)
}

// formatWatchStartupError presents a watch that could not start from its
// drives' startup results. A recovered panic the error carries (a keepalive
// that panicked while the start failed, joined by withCommandPanic) is kept
// beside the presented message: its message and stack still reach the user
// and the log, and the exit status is 1 (R-6.3.10), never the sign-in or
// config one the drives alone would give.
func formatWatchStartupError(err error) error {
	var startupErr *multisync.WatchStartupError
	if !errors.As(err, &startupErr) {
		return err
	}
	if startupErr.Summary.StartupResultCount() == 0 {
		return err
	}

	failures := startupErr.Summary.SkippedResults()
	var presented error
	if len(failures) == 1 {
		presented = startupFailureError(formatStartupResultMessage(&failures[0]), failures)
	} else {
		parts := make([]string, 0, len(failures))
		for i := range failures {
			parts = append(parts, formatStartupResultMessage(&failures[i]))
		}
		presented = startupFailureError("watch startup failed: "+strings.Join(parts, "; "), failures)
	}

	if recovered := panicCarriedBy(err); recovered != nil {
		return errors.Join(recovered, presented)
	}

	return presented
}

// startupFailureError keeps the drives' causes reachable for the exit status
// (R-6.6.31) only when every failed drive failed for the same reason that a
// restart cannot fix: all need sign-in, all have invalid config, or all have
// a saved sync state that needs the user. A mixed
// set exits 1, because restarting may still bring the other drives up.
func startupFailureError(message string, failures []multisync.MountStartupResult) error {
	causes := make([]error, 0, len(failures))
	allSignIn, allConfig, allStateStore := len(failures) > 0, len(failures) > 0, len(failures) > 0
	for i := range failures {
		cause := failures[i].Err
		causes = append(causes, cause)
		allSignIn = allSignIn && cause != nil && isSignInRequired(cause)
		allConfig = allConfig && cause != nil && errors.Is(cause, config.ErrInvalidConfig)
		allStateStore = allStateStore && cause != nil && syncstore.IsStateStoreIncompatible(cause)
	}

	if allSignIn || allConfig || allStateStore {
		return newPresentedError(message, errors.Join(causes...))
	}

	return errors.New(message)
}

// startWarningUnwrittenMessage is the watch logger's record of a startup
// warning the status stream refused, for a watch run without a command
// context.
const startWarningUnwrittenMessage = "could not write a drive's startup warning"

// writeWatchStartWarnings writes one warning per drive that did not start and
// returns the writes' errors, which the watch's start-warning hook records in
// the command context.
func writeWatchStartWarnings(output io.Writer, warning multisync.StartupWarning) error {
	results := warning.Summary.SkippedResults()

	var errs []error
	for i := range results {
		result := results[i]
		errs = append(errs, writeWarningf(output, "Warning: %s did not start: %s\n",
			startupResultLabel(&result),
			formatStartupResultMessage(&result),
		))
	}

	return errors.Join(errs...)
}

func shellQuoteArg(value string) string {
	if value == "" {
		return "''"
	}

	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

// startupResultLabel names a drive by its display name, falling back to the
// internal mount label only when there is none.
func startupResultLabel(result *multisync.MountStartupResult) string {
	if result.DisplayName != "" {
		return result.DisplayName
	}

	return result.Identity.Label()
}
