package cli

import (
	"cmp"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/multisync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	synccontrol "github.com/tonimelisma/onedrive-go/internal/synccontrol"
)

func syncStateResetCommand(canonicalID driveid.CanonicalID) string {
	return fmt.Sprintf("onedrive-go drive reset-sync-state --drive %s", shellQuoteArg(canonicalID.String()))
}

func syncPauseDriveCommand(canonicalID driveid.CanonicalID) string {
	return fmt.Sprintf("onedrive-go pause --drive %s", shellQuoteArg(canonicalID.String()))
}

func formatStartupResultMessage(result *multisync.MountStartupResult) string {
	switch result.Status {
	case multisync.MountStartupRunnable:
		return ""
	case multisync.MountStartupPaused:
		return "mount is paused"
	case multisync.MountStartupIncompatibleStore, multisync.MountStartupFatal:
		return formatStartFailure(&result.Identity, result.Err)
	}

	return ""
}

// formatStartFailure is why a drive did not start and, where a command ends that, which.
func formatStartFailure(identity *multisync.MountIdentity, err error) string {
	if err == nil {
		return ""
	}
	var noFolder *config.NoSyncDirError
	if errors.As(err, &noFolder) {
		// It names the drive and says what to do.
		return noFolder.Error()
	}
	cause := err.Error()
	var incompatible *syncstore.StateStoreIncompatibleError
	if errors.As(err, &incompatible) {
		cause = incompatible.Error() + sharedFolderStore(identity)
	}
	if advice := judgeStartFailure(identity, err).Action; advice != "" {
		return cause + ". " + advice
	}

	return cause
}

// sharedFolderStore names the sync state of a shared folder, which no command takes; ""
// for a drive.
func sharedFolderStore(identity *multisync.MountIdentity) string {
	if identity.IsStandalone() {
		return ""
	}

	return fmt.Sprintf(" (mount %s, %s)", identity.MountID, config.MountStatePath(identity.MountID))
}

const (
	// watchReadsSettingsAgain is the advice for a drive whose settings were refused: the
	// watch looks at them again only when it reads the config file again.
	watchReadsSettingsAgain = "Correct what 'onedrive-go status --verbose' names, then save config.toml again: " +
		"the running sync then reads it and starts the drive."
	// watchKeepsTrying is said of every other failure without advice of its own.
	watchKeepsTrying = "The running sync keeps trying. If this does not pass, correct what " +
		"'onedrive-go status --verbose' names."
)

// watchStartFailure is what a running watch tells status about a drive that did not start.
func watchStartFailure(result *multisync.MountStartupResult) synccontrol.StartFailure {
	failure := judgeStartFailure(&result.Identity, result.Err)
	var settings *driveSettingsError
	switch {
	case failure.Action != "":
	case errors.As(result.Err, &settings):
		failure.Action = watchReadsSettingsAgain
	default:
		failure.Action = watchKeepsTrying
	}

	return failure
}

// driveSettingsError is a drive that cannot start with its settings, before anything of
// it was opened.
type driveSettingsError struct{ err error }

func (e *driveSettingsError) Error() string { return e.err.Error() }

func (e *driveSettingsError) Unwrap() error { return e.err }

// judgeStartFailure is why a drive did not start, in plain words, the command that ends
// it, "" when none does, and the error itself.
func judgeStartFailure(identity *multisync.MountIdentity, err error) synccontrol.StartFailure {
	if err == nil {
		return synccontrol.StartFailure{Cause: "it gave no reason"}
	}
	failure := synccontrol.StartFailure{Detail: err.Error()}
	var incompatible *syncstore.StateStoreIncompatibleError
	var unknown *driveops.UnknownDriveError
	var noFolder *config.NoSyncDirError
	var settings *driveSettingsError
	switch {
	case errors.As(err, &noFolder):
		failure.Cause = noFolder.Cause()
		failure.Action = noFolder.Action()
	case errors.As(err, &incompatible):
		failure.Cause = incompatible.Error()
		failure.Detail += sharedFolderStore(identity)
		failure.Action = stateStoreAdvice(identity, incompatible)
	case errors.As(err, &unknown):
		failure.Cause = "it is not set up completely"
		failure.Action = "To set it up again, run: " + setUpDriveCommand(unknown)
	case isSignInRequired(err):
		failure.Cause = "its account needs a new sign-in"
		failure.Action = "Run 'onedrive-go login' first."
	case syncstore.IsLocalDiskFull(err):
		failure.Cause = "the local disk is full"
	case errors.As(err, &settings):
		failure.Cause = "its settings or its sync folder can't be used"
	case errors.Is(err, syncdomain.ErrMountRootUnavailable):
		failure.Cause = "its sync folder is missing, is another folder or can't be read"
	default:
		failure.Cause = cmp.Or(networkErrorReason(err), "an error stopped it")
	}

	return failure
}

func stateStoreAdvice(identity *multisync.MountIdentity, incompatible *syncstore.StateStoreIncompatibleError) string {
	if identity.IsStandalone() && incompatible.Reason == syncstore.StateStoreIncompatibleReasonNewerVersion {
		// A reset does not fix a store a newer version wrote; it throws that
		// version's state away. The newer binary comes first (R-2.5.9).
		return fmt.Sprintf(
			"To continue, run the newer onedrive-go that wrote it; to keep syncing other drives "+
				"meanwhile, pause this one ('%s'); or, to start this drive's sync state over with this version, "+
				"run '%s'.",
			syncPauseDriveCommand(identity.CanonicalID),
			syncStateResetCommand(identity.CanonicalID),
		)
	}
	if identity.IsStandalone() {
		return fmt.Sprintf(
			"To continue, pause this drive ('%s'), rerun sync with --drive naming only the other drives, "+
				"or start this drive's sync state over with '%s'.",
			syncPauseDriveCommand(identity.CanonicalID),
			syncStateResetCommand(identity.CanonicalID),
		)
	}

	return "This shared folder is managed through its parent drive: remove its shortcut on OneDrive and add it again."
}

// formatStateStoreIncompatibleMessage is formatStartFailure for the end of a run, whose
// other failures are said without advice.
func formatStateStoreIncompatibleMessage(identity *multisync.MountIdentity, err error) string {
	if err != nil && !syncstore.IsStateStoreIncompatible(err) {
		return err.Error()
	}

	return formatStartFailure(identity, err)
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

	return result.Identity.MountID
}
