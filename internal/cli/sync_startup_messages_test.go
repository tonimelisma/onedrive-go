package cli

import (
	"errors"
	"fmt"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/multisync"
	"github.com/tonimelisma/onedrive-go/internal/panicguard"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

func TestShellQuoteArg_EscapesSingleQuotes(t *testing.T) {
	t.Parallel()

	assert.Equal(t, `'owner'"'"'s drive'`, shellQuoteArg("owner's drive"))
}

func TestSyncStateResetCommand_QuotesCanonicalID(t *testing.T) {
	t.Parallel()

	cid := driveid.MustCanonicalID("personal:user-example-com")
	assert.Equal(t,
		"onedrive-go drive reset-sync-state --drive 'personal:user-example-com'",
		syncStateResetCommand(cid),
	)
}

func TestFormatStartupResultMessage_StandaloneIncompatibleStoreUsesDriveCommands(t *testing.T) {
	t.Parallel()

	cid := driveid.MustCanonicalID("personal:user-example-com")
	message := formatStartupResultMessage(&multisync.MountStartupResult{
		Identity: testStandaloneMountIdentity(cid),
		Status:   multisync.MountStartupIncompatibleStore,
		Err: &syncstore.StateStoreIncompatibleError{
			Reason: syncstore.StateStoreIncompatibleReasonIncompatibleSchema,
		},
	})

	assert.Contains(t, message, "onedrive-go pause --drive 'personal:user-example-com'")
	assert.Contains(t, message, "onedrive-go drive reset-sync-state --drive 'personal:user-example-com'")
	assert.Contains(t, message, "start this drive's sync state over", "a reset is named for what it does")
	assert.NotContains(t, message, "parent drives", "a standalone drive has no parent")
}

// A store a newer onedrive-go wrote is not fixed by a reset: the guidance
// names the newer version first, and the reset only as the way to give up
// that version's state.
//
// Validates: R-2.5.9
func TestFormatStartupResultMessage_StandaloneNewerStoreSaysToRunTheNewerVersion(t *testing.T) {
	t.Parallel()

	cid := driveid.MustCanonicalID("personal:user-example-com")
	message := formatStartupResultMessage(&multisync.MountStartupResult{
		Identity: testStandaloneMountIdentity(cid),
		Status:   multisync.MountStartupIncompatibleStore,
		Err: &syncstore.StateStoreIncompatibleError{
			Reason: syncstore.StateStoreIncompatibleReasonNewerVersion,
		},
	})

	assert.Contains(t, message, "written by a newer version of onedrive-go")
	assert.Contains(t, message, "run the newer onedrive-go")
	assert.Contains(t, message, "onedrive-go pause --drive 'personal:user-example-com'")
	assert.Contains(t, message, "onedrive-go drive reset-sync-state --drive 'personal:user-example-com'")
	assert.NotContains(t, message, "fix the DB")
}

func TestFormatStartupResultMessage_ChildIncompatibleStoreUsesMountStatePath(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	message := formatStartupResultMessage(&multisync.MountStartupResult{
		Identity: multisync.MountIdentity{
			MountID: "child-docs",
			Kind:    multisync.MountKindChild,
		},
		Status: multisync.MountStartupIncompatibleStore,
		Err: &syncstore.StateStoreIncompatibleError{
			Reason: syncstore.StateStoreIncompatibleReasonIncompatibleSchema,
		},
	})

	assert.Contains(t, message, "child-docs")
	assert.Contains(t, message, config.MountStatePath("child-docs"))
	assert.NotContains(t, message, "--drive")
	assert.NotContains(t, message, "drive reset-sync-state")
}

// Validates: R-6.6.31, R-2.5.9
func TestFormatWatchStartupError_ExitStatusFollowsSharedCause(t *testing.T) {
	t.Parallel()

	signIn := fmt.Errorf("create drive session: %w", graph.ErrNotLoggedIn)
	badConfig := fmt.Errorf("validate sync config: %w", config.ErrInvalidConfig)
	transient := fmt.Errorf("list: %w", graph.ErrServerError)
	newerStore := &syncstore.StateStoreIncompatibleError{Reason: syncstore.StateStoreIncompatibleReasonNewerVersion}
	startupErr := func(causes ...error) error {
		results := make([]multisync.MountStartupResult, 0, len(causes))
		for i, cause := range causes {
			results = append(results, multisync.MountStartupResult{
				SelectionIndex: i,
				DisplayName:    fmt.Sprintf("Drive %d", i),
				Status:         multisync.MountStartupFatal,
				Err:            cause,
			})
		}
		return &multisync.WatchStartupError{Summary: multisync.StartupSelectionSummary{Results: results}}
	}

	tests := []struct {
		name string
		err  error
		want int
	}{
		{name: "one drive needs sign-in", err: startupErr(signIn), want: exitSignInRequired},
		{name: "every drive needs sign-in", err: startupErr(signIn, signIn), want: exitSignInRequired},
		{name: "one drive has bad config", err: startupErr(badConfig), want: exitConfigInvalid},
		{name: "every drive has bad config", err: startupErr(badConfig, badConfig), want: exitConfigInvalid},
		{name: "sign-in plus transient may recover", err: startupErr(signIn, transient), want: exitFailure},
		{name: "sign-in plus config is mixed", err: startupErr(signIn, badConfig), want: exitFailure},
		{name: "transient", err: startupErr(transient), want: exitFailure},
		{name: "every drive's state store needs the user", err: startupErr(newerStore, newerStore), want: exitStateStoreNeedsUser},
		{name: "state store plus transient may recover", err: startupErr(newerStore, transient), want: exitFailure},
		{name: "state store plus sign-in is mixed", err: startupErr(newerStore, signIn), want: exitFailure},
	}

	for _, tt := range tests {
		formatted := formatWatchStartupError(tt.err)
		assert.Equal(t, tt.want, commandExitCode(formatted, false), tt.name)
		assert.NotContains(t, formatted.Error(), "%!", tt.name)
	}

	assert.Equal(t, "Drive 0 could not start syncing: create drive session: graph: not logged in",
		startupErr(signIn).Error(), "the multisync summary names the drive and the cause")
	assert.Equal(t, "create drive session: graph: not logged in. Run 'onedrive-go login' first.", formatWatchStartupError(startupErr(signIn)).Error())
}

// A drive without its ID on OneDrive is named, with the one command that asks
// for the ID again: a sign-in for an account's own drive, drive add for a library.
//
// Validates: R-6.6.11, R-6.6.22
func TestUnknownDriveError_NamesTheDriveAndTheCommandThatSetsItUp(t *testing.T) {
	t.Parallel()

	for drive, command := range map[string]string{
		"personal:user-example-com":                    "onedrive-go login --account user@example.com",
		"business:user-example-com":                    "onedrive-go login --account user@example.com",
		"sharepoint:user-example-com:harbor:Documents": "onedrive-go drive add 'sharepoint:user-example-com:harbor:Documents'",
	} {
		err := fmt.Errorf("create drive session: %w", &driveops.UnknownDriveError{
			Drive: driveid.MustCanonicalID(drive), AccountEmail: "user@example.com",
		})
		startupErr := &multisync.WatchStartupError{Summary: multisync.StartupSelectionSummary{
			Results: []multisync.MountStartupResult{{Status: multisync.MountStartupFatal, Err: err}},
		}}

		assert.Equal(t, "create drive session: no OneDrive drive ID is recorded for "+drive+". To set it up again, run: "+command,
			formatWatchStartupError(startupErr).Error())
		assert.Equal(t, "Error: onedrive-go doesn't know the drive ID OneDrive gave "+drive+
			". To set it up again, run: "+command, commandErrorText(err, false))
	}
}

// A panic the error carries survives the startup error's presentation: a
// watch whose every drive needs sign-in while its keepalive panicked still
// answers to panicguard.ErrPanic with its stack, says which drive could not
// start, and exits 1, not 77.
//
// Validates: R-6.3.10, R-6.6.31
func TestFormatWatchStartupError_KeepsAPanicTheErrorCarries(t *testing.T) {
	t.Parallel()

	signIn := fmt.Errorf("create drive session: %w", graph.ErrNotLoggedIn)
	startupErr := &multisync.WatchStartupError{Summary: multisync.StartupSelectionSummary{
		Results: []multisync.MountStartupResult{{
			SelectionIndex: 0,
			DisplayName:    "Drive 0",
			Status:         multisync.MountStartupFatal,
			Err:            signIn,
		}},
	}}
	recovered := testPanicError(t)
	require.Equal(t, exitSignInRequired, commandExitCode(formatWatchStartupError(startupErr), false),
		"without the panic, the drive's sign-in cause sets the status")

	formatted := formatWatchStartupError(errors.Join(recovered, startupErr))

	require.ErrorIs(t, formatted, panicguard.ErrPanic)
	assert.Equal(t, panicguard.Stack(recovered), panicguard.Stack(formatted), "the panic's stack is kept")
	assert.NotEmpty(t, panicguard.Stack(formatted))
	assert.Contains(t, formatted.Error(), "boom", "the panic's message is kept")
	assert.Contains(t, formatted.Error(), "not logged in", "the presented startup message stays")
	assert.Equal(t, exitFailure, commandExitCode(formatted, false))
}

// What a running watch tells status to do about a drive that did not start is for its
// cause: a failure that lasts until the user acts names the act, and only one that can
// pass is left to the watch, which does not read the settings again by itself.
//
// Validates: R-2.3.3, R-2.5.5, R-6.6.22
func TestWatchStartFailure_TheAdviceIsForTheCause(t *testing.T) {
	t.Parallel()

	drive := driveid.MustCanonicalID("personal:user-example-com")
	settings := standaloneMountStartupFailure(0, &config.ResolvedDrive{CanonicalID: drive}, errors.New("sync_dir is a file"))
	for name, tt := range map[string]struct {
		err    error
		cause  string
		advice string
	}{
		"damaged store": {
			&syncstore.StateStoreIncompatibleError{Reason: syncstore.StateStoreIncompatibleReasonCorrupt},
			"its database file is damaged",
			"onedrive-go drive reset-sync-state --drive 'personal:user-example-com'",
		},
		"signed out": {graph.ErrNotLoggedIn, "its account needs a new sign-in", "Run 'onedrive-go login' first."},
		"not set up": {
			&driveops.UnknownDriveError{Drive: drive},
			"it is not set up completely", "To set it up again, run: onedrive-go login",
		},
		"bad settings": {settings.Err, "its settings or its sync folder can't be used", watchReadsSettingsAgain},
		"no sync folder in the config": {
			&config.NoSyncDirError{Drive: drive},
			"it has no sync folder", "To give it one, run 'onedrive-go drive add personal:user-example-com'",
		},
		"full disk": {syscall.ENOSPC, "the local disk is full", watchKeepsTrying},
		"a missing sync folder": {
			syncdomain.ErrMountRootUnavailable,
			"its sync folder is missing, is another folder or can't be read", watchKeepsTrying,
		},
		"another error": {errors.New("personal:user-example-com is odd"), "an error stopped it", watchKeepsTrying},
	} {
		result := settings
		result.Err = fmt.Errorf("create sync engine: %w", tt.err)

		failure := watchStartFailure(&result)
		assert.Contains(t, failure.Action, tt.advice, name)
		assert.Contains(t, failure.Cause, tt.cause, name)
		assert.NotContains(t, failure.Cause, drive.String(), "%s: the ID of a drive is for --verbose", name)
		assert.Equal(t, result.Err.Error(), failure.Detail, name)
		if tt.advice != watchKeepsTrying {
			assert.NotContains(t, failure.Action, watchKeepsTrying, name)
		}
	}
}
