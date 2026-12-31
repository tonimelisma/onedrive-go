package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/multisync"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

type testSyncDaemonOrchestrator struct {
	called bool
	mode   syncdomain.SyncMode
	opts   syncengine.WatchOptions
	err    error
}

func (o *testSyncDaemonOrchestrator) RunWatch(_ context.Context, mode syncdomain.SyncMode, opts syncengine.WatchOptions) error {
	o.called = true
	o.mode = mode
	o.opts = opts
	return o.err
}

func loadSyncTestHolder(t *testing.T, cfgPath string) *config.Holder {
	t.Helper()

	cfg, err := config.LoadOrDefault(cfgPath, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	return config.NewHolder(cfg, cfgPath)
}

// Validates: R-2.8.1
func TestStandaloneMountSelectionFromResolvedDrives_PreservesMountBoundaryFields(t *testing.T) {
	t.Parallel()

	first := &config.ResolvedDrive{
		CanonicalID:            driveid.MustCanonicalID("personal:first-example-com"),
		DisplayName:            "First",
		SyncDir:                filepath.Join(t.TempDir(), "first"),
		DriveID:                driveid.New("first-drive"),
		AccountEmail:           "first@example.com",
		RemoteRootItemID:       "first-root",
		RemoteRootDeltaCapable: true,
		TransfersConfig: config.TransfersConfig{
			TransferWorkers: 7,
			CheckWorkers:    8,
		},
		SafetyConfig: config.SafetyConfig{MinFreeSpace: "3MiB"},
		SyncConfig:   config.SyncConfig{Websocket: true},
	}
	second := &config.ResolvedDrive{
		CanonicalID:  driveid.MustCanonicalID("business:second-example-com"),
		DisplayName:  "Second",
		SyncDir:      filepath.Join(t.TempDir(), "second"),
		DriveID:      driveid.New("second-drive"),
		Paused:       true,
		SafetyConfig: config.SafetyConfig{MinFreeSpace: "0"},
	}

	selection := standaloneMountSelectionFromResolvedDrives([]*config.ResolvedDrive{first, second})
	mounts := selection.Mounts
	require.Len(t, mounts, 2)
	assert.Empty(t, selection.StartupResults)

	assert.Equal(t, 0, mounts[0].SelectionIndex)
	assert.Equal(t, first.CanonicalID, mounts[0].CanonicalID)
	assert.Equal(t, first.DisplayName, mounts[0].DisplayName)
	assert.Equal(t, first.SyncDir, mounts[0].SyncRoot)
	assert.Equal(t, first.DriveID, mounts[0].RemoteDriveID)
	assert.Equal(t, first.RemoteRootItemID, mounts[0].RemoteRootItemID)
	assert.Equal(t, first.CanonicalID, mounts[0].TokenOwnerCanonical)
	assert.Equal(t, first.AccountEmail, mounts[0].AccountEmail)
	assert.True(t, mounts[0].EnableWebsocket)
	assert.True(t, mounts[0].RemoteRootDeltaCapable)
	assert.Equal(t, 7, mounts[0].TransferWorkers)
	assert.Equal(t, 8, mounts[0].CheckWorkers)
	assert.Equal(t, int64(3*1024*1024), mounts[0].MinFreeSpaceBytes)

	assert.Equal(t, 1, mounts[1].SelectionIndex)
	assert.True(t, mounts[1].Paused)
	assert.False(t, mounts[1].RemoteRootDeltaCapable)
}

// Validates: R-2.8.1
func TestStandaloneMountSelectionFromResolvedDrives_PausedDriveSkipsSyncDirValidation(t *testing.T) {
	t.Parallel()

	paused := &config.ResolvedDrive{
		CanonicalID:  driveid.MustCanonicalID("personal:paused-example-com"),
		DisplayName:  "Paused",
		SyncDir:      "relative-sync",
		DriveID:      driveid.New("paused-drive"),
		Paused:       true,
		SafetyConfig: config.SafetyConfig{MinFreeSpace: "0"},
	}
	runnable := &config.ResolvedDrive{
		CanonicalID:  driveid.MustCanonicalID("personal:runnable-example-com"),
		DisplayName:  "Runnable",
		SyncDir:      t.TempDir(),
		DriveID:      driveid.New("runnable-drive"),
		SafetyConfig: config.SafetyConfig{MinFreeSpace: "0"},
	}

	selection := standaloneMountSelectionFromResolvedDrives([]*config.ResolvedDrive{paused, runnable})
	require.Len(t, selection.Mounts, 2)
	assert.Empty(t, selection.StartupResults)

	assert.Equal(t, 0, selection.Mounts[0].SelectionIndex)
	assert.True(t, selection.Mounts[0].Paused)
	assert.Equal(t, paused.SyncDir, selection.Mounts[0].SyncRoot)
	assert.Equal(t, 1, selection.Mounts[1].SelectionIndex)
	assert.False(t, selection.Mounts[1].Paused)
	assert.Equal(t, runnable.SyncDir, selection.Mounts[1].SyncRoot)
}

// Validates: R-2.8.1
func TestStandaloneMountSelectionFromResolvedDrives_ASharedFolderUsesItsAccountsSignIn(t *testing.T) {
	setTestDriveHome(t)

	owner := driveid.MustCanonicalID("business:owner-example-com")
	seedCatalogAccount(t, owner, nil)
	sharedCID := driveid.MustCanonicalID("shared:owner-example-com:remote-drive:remote-root")

	drive := &config.ResolvedDrive{
		CanonicalID:      sharedCID,
		AccountEmail:     "owner@example.com",
		DisplayName:      "Shared",
		SyncDir:          t.TempDir(),
		DriveID:          driveid.New("remote-drive"),
		RemoteRootItemID: "remote-root",
	}

	selection := standaloneMountSelectionFromResolvedDrives([]*config.ResolvedDrive{drive})
	require.Len(t, selection.Mounts, 1)
	assert.Empty(t, selection.StartupResults)
	assert.Equal(t, owner, selection.Mounts[0].TokenOwnerCanonical)
	assert.Equal(t, "owner@example.com", selection.Mounts[0].AccountEmail)
	assert.Equal(t, "remote-root", selection.Mounts[0].RemoteRootItemID)
}

// Validates: R-2.8.1
func TestStandaloneMountSelectionFromResolvedDrives_InvalidMinFreeSpaceIsMountLocal(t *testing.T) {
	t.Parallel()

	drive := &config.ResolvedDrive{
		CanonicalID:  driveid.MustCanonicalID("personal:bad-size-example-com"),
		SyncDir:      t.TempDir(),
		DriveID:      driveid.New("bad-size-drive"),
		SafetyConfig: config.SafetyConfig{MinFreeSpace: "not-a-size"},
	}

	selection := standaloneMountSelectionFromResolvedDrives([]*config.ResolvedDrive{drive})
	assert.Empty(t, selection.Mounts)
	require.Len(t, selection.StartupResults, 1)
	assert.Equal(t, 0, selection.StartupResults[0].SelectionIndex)
	assert.Equal(t, testStandaloneMountIdentity(drive.CanonicalID), selection.StartupResults[0].Identity)
	assert.Equal(t, multisync.MountStartupFatal, selection.StartupResults[0].Status)
	require.Error(t, selection.StartupResults[0].Err)
	assert.Contains(t, selection.StartupResults[0].Err.Error(), "invalid min_free_space")
	assert.Contains(t, selection.StartupResults[0].Err.Error(), drive.CanonicalID.String())
}

// Validates: R-2.8.1
func TestStandaloneMountSelectionFromResolvedDrives_TokenOwnerFailureIsMountLocal(t *testing.T) {
	setTestDriveHome(t)

	sharedCID := driveid.MustCanonicalID("shared:missing-example-com:remote-drive:remote-root")
	// A catalog edited by hand so that the decoder refuses it (an account
	// whose key is no account ID): the token owner cannot be read.
	catalog := config.DefaultCatalog()
	catalog.UpsertAccount(&config.CatalogAccount{CanonicalID: "not-a-canonical-id"})
	writeCatalogFileForTest(t, catalog)

	drive := &config.ResolvedDrive{
		CanonicalID:      sharedCID,
		SyncDir:          t.TempDir(),
		DriveID:          driveid.New("remote-drive"),
		RemoteRootItemID: "remote-root",
	}

	selection := standaloneMountSelectionFromResolvedDrives([]*config.ResolvedDrive{drive})
	assert.Empty(t, selection.Mounts)
	require.Len(t, selection.StartupResults, 1)
	assert.Equal(t, testStandaloneMountIdentity(drive.CanonicalID), selection.StartupResults[0].Identity)
	assert.Equal(t, multisync.MountStartupFatal, selection.StartupResults[0].Status)
	require.Error(t, selection.StartupResults[0].Err)
	assert.Contains(t, selection.StartupResults[0].Err.Error(), "token owner")
}

// Validates: R-2.8.1
func TestReloadStandaloneMountsFunc_UsesWatchSelectors(t *testing.T) {
	t.Parallel()

	firstCID := driveid.MustCanonicalID("personal:first-reload-example-com")
	secondCID := driveid.MustCanonicalID("personal:second-reload-example-com")
	firstDir := t.TempDir()
	secondDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.Drives[firstCID] = config.Drive{
		SyncDir:     firstDir,
		DisplayName: "First",
	}
	cfg.Drives[secondCID] = config.Drive{
		SyncDir:     secondDir,
		DisplayName: "Second",
	}

	compile := reloadStandaloneMountsFunc([]string{"Second"}, slog.New(slog.DiscardHandler))
	selection, err := compile(cfg)
	require.NoError(t, err)
	mounts := selection.Mounts
	require.Len(t, mounts, 1)
	assert.Empty(t, selection.StartupResults)
	assert.Equal(t, secondCID, mounts[0].CanonicalID)
}

// Validates: R-2.8.1
func TestReloadStandaloneMountsFunc_AllowsMissingSyncDirForEngineStartup(t *testing.T) {
	t.Parallel()

	cid := driveid.MustCanonicalID("personal:missing-reload-example-com")
	syncDir := filepath.Join(t.TempDir(), "missing")
	cfg := config.DefaultConfig()
	cfg.Drives[cid] = config.Drive{
		SyncDir:     syncDir,
		DisplayName: "Missing",
	}

	compile := reloadStandaloneMountsFunc(nil, slog.New(slog.DiscardHandler))
	selection, err := compile(cfg)
	require.NoError(t, err)
	require.Len(t, selection.Mounts, 1)
	assert.Empty(t, selection.StartupResults)
	assert.Equal(t, syncDir, selection.Mounts[0].SyncRoot)
	_, statErr := os.Stat(syncDir)
	assert.True(t, os.IsNotExist(statErr))
}

// A section without a sync_dir names no folder, and none is made up for it:
// one that is computed is held against no other drive's, so two drives could
// sync into one folder, or one inside the other's (R-4.8.3).
//
// Validates: R-4.8.3, R-4.8.6
func TestReloadStandaloneMountsFunc_ADriveWithoutASyncDirDoesNotSync(t *testing.T) {
	setTestDriveHome(t)
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(cfgPath, []byte(`
["personal:first-example-com"]

["personal:second-example-com"]

["business:third-example-com"]
sync_dir = "~/OneDrive/Work"
`), 0o600))

	selection, err := reloadStandaloneMountsFunc(nil, slog.New(slog.DiscardHandler))(loadSyncTestHolder(t, cfgPath).Config())

	require.NoError(t, err)
	started := make([]string, 0, len(selection.Mounts))
	for i := range selection.Mounts {
		started = append(started, selection.Mounts[i].CanonicalID.String()+" in "+selection.Mounts[i].SyncRoot)
	}
	assert.Equal(t, []string{"business:third-example-com in " + config.ExpandTilde("~/OneDrive/Work")}, started)
	require.Len(t, selection.StartupResults, 2)
	for i, drive := range []string{"personal:first-example-com", "personal:second-example-com"} {
		assert.Equal(t, multisync.MountStartupFatal, selection.StartupResults[i].Status)
		assert.Equal(t, `drive "`+drive+`" has no sync folder. To give it one, run 'onedrive-go drive add `+drive+
			`', or write sync_dir = "/path/to/folder" in its section of the config file.`,
			formatStartupResultMessage(&selection.StartupResults[i]))
	}
}

// A paused drive without a sync folder is not announced as one that is watched
// or waits to be: resuming it would not sync it either.
//
// Validates: R-4.8.6
func TestStandaloneMountSelection_APausedDriveWithoutASyncDirIsRefusedToo(t *testing.T) {
	setTestDriveHome(t)
	drive := driveid.MustCanonicalID("personal:user-example-com")

	selection := standaloneMountSelectionFromResolvedDrives([]*config.ResolvedDrive{{CanonicalID: drive, Paused: true}})

	assert.Empty(t, selection.Mounts)
	require.Len(t, selection.StartupResults, 1)
	var noFolder *config.NoSyncDirError
	assert.ErrorAs(t, selection.StartupResults[0].Err, &noFolder)
}

// The account of a drive was signed out before a single run comes to make the drive's
// engine, which it then does not: that would make a store for it anew.
//
// Validates: R-3.7.5
func TestRunSyncOnce_AnAccountTheCatalogNoLongerHoldsIsNotSynced(t *testing.T) {
	setTestDriveHome(t)
	logger := slog.New(slog.DiscardHandler)
	drive := driveid.MustCanonicalID("personal:signed-out-example-com")
	cc := newCommandContext(&bytes.Buffer{}, "")

	drives := []*config.ResolvedDrive{{
		CanonicalID: drive, DisplayName: "Own", SyncDir: t.TempDir(), DriveID: driveid.New("0000000000000001"),
	}}
	cfg := syncOrchestratorConfig(t.Context(), cc, config.NewHolder(&config.Config{}, ""), drives, logger,
		filepath.Join(synctest.ShortSocketDir(t), "control.sock"))

	result := runSyncOnce(t.Context(), cc, cfg, drives, syncdomain.SyncBidirectional, syncengine.RunOptions{})

	skipped := result.Startup.SkippedResults()
	require.Len(t, skipped, 1)
	assert.Equal(t, "find the account personal:signed-out-example-com: graph: not logged in. "+
		"Run 'onedrive-go login' first.", formatStartupResultMessage(&skipped[0]))
	assert.NoFileExists(t, config.DriveStatePath(drive))
}

// testSyncDaemonRun is a bidirectional watch of every drive in holder that
// newOrchestrator runs, for a command context of its own.
func testSyncDaemonRun(
	t *testing.T, holder *config.Holder, newOrchestrator syncDaemonOrchestratorFactory,
) *syncDaemonRun {
	t.Helper()

	cc := newCommandContext(&bytes.Buffer{}, "")

	return &syncDaemonRun{
		cc:                cc,
		holder:            holder,
		mode:              syncdomain.SyncBidirectional,
		logger:            slog.New(slog.DiscardHandler),
		controlSocketPath: "/tmp/control.sock",
		console:           newSyncConsole(cc, true),
		newOrchestrator:   newOrchestrator,
	}
}

// Validates: R-2.1, R-2.10.3
func TestRunSyncDaemon_NoDrivesConfigured(t *testing.T) {
	t.Parallel()

	holder := config.NewHolder(&config.Config{}, "")

	run := testSyncDaemonRun(t, holder, nil)
	err := runSyncDaemon(t.Context(), run)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no drives configured")
}

// Validates: R-2.1, R-2.10.3
func TestRunSyncDaemon_ReportsInvalidSyncDirThroughStartupResults(t *testing.T) {
	cid := driveid.MustCanonicalID("personal:missing-sync-dir-example-com")
	holder := config.NewHolder(&config.Config{
		Drives: map[driveid.CanonicalID]config.Drive{
			cid: {SyncDir: "relative-sync"},
		},
	}, "")

	orch := &testSyncDaemonOrchestrator{}
	factoryCalls := 0
	run := testSyncDaemonRun(t, holder, func(cfg *multisync.OrchestratorConfig) syncDaemonOrchestrator {
		factoryCalls++
		assert.Empty(t, cfg.StandaloneMounts)
		require.Len(t, cfg.InitialStartupResults, 1)
		assert.Equal(t, multisync.MountStartupFatal, cfg.InitialStartupResults[0].Status)
		require.Error(t, cfg.InitialStartupResults[0].Err)
		assert.Contains(t, cfg.InitialStartupResults[0].Err.Error(), "sync_dir must be absolute")
		return orch
	})
	err := runSyncDaemon(t.Context(), run)
	require.NoError(t, err)
	assert.Equal(t, 1, factoryCalls)
	assert.True(t, orch.called)
}

// Validates: R-2.1, R-2.10.3
func TestRunSyncDaemon_CallsOrchestrator(t *testing.T) {
	setTestDriveHome(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := driveid.MustCanonicalID("personal:watch-example-com")
	syncDir := t.TempDir()
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, syncDir))
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, cid, "sync_dir", syncDir))
	holder := loadSyncTestHolder(t, cfgPath)

	orch := &testSyncDaemonOrchestrator{}
	factoryCalls := 0
	logger := slog.New(slog.DiscardHandler)
	opts := syncengine.WatchOptions{PollInterval: 3}
	run := testSyncDaemonRun(t, holder, func(cfg *multisync.OrchestratorConfig) syncDaemonOrchestrator {
		factoryCalls++
		require.Same(t, holder, cfg.Holder)
		require.Len(t, cfg.StandaloneMounts, 1)
		assert.Empty(t, cfg.InitialStartupResults)
		assert.Equal(t, cid, cfg.StandaloneMounts[0].CanonicalID)
		assert.NotNil(t, cfg.ReloadStandaloneMounts)
		assert.Same(t, logger, cfg.Logger)
		assert.Equal(t, "/tmp/control.sock", cfg.ControlSocketPath)
		assert.NotNil(t, cfg.Runtime)
		return orch
	})
	run.opts = opts
	run.logger = logger
	err := runSyncDaemon(t.Context(), run)
	require.NoError(t, err)
	assert.Equal(t, 1, factoryCalls)
	assert.True(t, orch.called)
	assert.Equal(t, syncdomain.SyncBidirectional, orch.mode)
	assert.Equal(t, opts, orch.opts)
}

func TestRunSyncDaemon_PassesMissingSyncDirToOrchestrator(t *testing.T) {
	setTestDriveHome(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := driveid.MustCanonicalID("personal:watch-example-com")
	syncDir := filepath.Join(t.TempDir(), "missing", "watch-sync-root")
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, syncDir))
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, cid, "sync_dir", syncDir))
	holder := loadSyncTestHolder(t, cfgPath)

	called := false
	run := testSyncDaemonRun(t, holder, func(cfg *multisync.OrchestratorConfig) syncDaemonOrchestrator {
		called = true
		require.Len(t, cfg.StandaloneMounts, 1)
		assert.Empty(t, cfg.InitialStartupResults)
		assert.Equal(t, cid, cfg.StandaloneMounts[0].CanonicalID)
		assert.Equal(t, syncDir, cfg.StandaloneMounts[0].SyncRoot)
		return &testSyncDaemonOrchestrator{}
	})
	err := runSyncDaemon(t.Context(), run)
	require.NoError(t, err)
	assert.True(t, called)
	_, statErr := os.Stat(syncDir)
	assert.True(t, os.IsNotExist(statErr))
}

func TestRunSyncDaemon_FormatsResetGuidanceWhenNoMountStarts(t *testing.T) {
	setTestDriveHome(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := driveid.MustCanonicalID("personal:watch-example-com")
	syncDir := t.TempDir()
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, syncDir))
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, cid, "sync_dir", syncDir))
	holder := loadSyncTestHolder(t, cfgPath)

	run := testSyncDaemonRun(t, holder, func(_ *multisync.OrchestratorConfig) syncDaemonOrchestrator {
		return &testSyncDaemonOrchestrator{
			err: &multisync.WatchStartupError{
				Summary: multisync.StartupSelectionSummary{
					Results: []multisync.MountStartupResult{{
						Identity: testStandaloneMountIdentity(cid),
						Status:   multisync.MountStartupIncompatibleStore,
						Err: &syncstore.StateStoreIncompatibleError{
							Reason: syncstore.StateStoreIncompatibleReasonIncompatibleSchema,
						},
					}},
				},
			},
		}
	})
	err := runSyncDaemon(t.Context(), run)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "drive reset-sync-state --drive '"+cid.String()+"'")
}

func TestRunSyncDaemon_WarnsWhenSomeDrivesAreSkipped(t *testing.T) {
	setTestDriveHome(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := driveid.MustCanonicalID("personal:watch-example-com")
	syncDir := t.TempDir()
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, syncDir))
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, cid, "sync_dir", syncDir))
	holder := loadSyncTestHolder(t, cfgPath)

	status := &bytes.Buffer{}
	run := testSyncDaemonRun(t, holder, func(cfg *multisync.OrchestratorConfig) syncDaemonOrchestrator {
		require.NotNil(t, cfg.StartWarning)
		cfg.StartWarning(multisync.StartupWarning{
			Summary: multisync.StartupSelectionSummary{
				Results: []multisync.MountStartupResult{{
					Identity: testStandaloneMountIdentity(cid),
					Status:   multisync.MountStartupIncompatibleStore,
					Err: &syncstore.StateStoreIncompatibleError{
						Reason: syncstore.StateStoreIncompatibleReasonIncompatibleSchema,
					},
				}},
			},
		})
		return &testSyncDaemonOrchestrator{
			err: nil,
		}
	})
	run.cc.StatusWriter = status
	err := runSyncDaemon(t.Context(), run)
	require.NoError(t, err)
	assert.Contains(t, status.String(), "pause --drive '"+cid.String()+"'")
	assert.Contains(t, status.String(), "drive reset-sync-state --drive '"+cid.String()+"'")
	assert.Contains(t, status.String(), "rerun sync with --drive naming only the other drives")
}

// A watch that stops with an error leaves the reason in the log file and
// shows it on the terminal once: main prints the presented error, so the
// log record that carries it into the file is kept off the console.
//
// Validates: R-6.6.35
func TestRunSyncDaemon_StopErrorReachesTheLogFileAndTheTerminalOnce(t *testing.T) {
	setTestDriveHome(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := driveid.MustCanonicalID("personal:watch-stop-example-com")
	syncDir := t.TempDir()
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, syncDir))
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, cid, "sync_dir", syncDir))
	holder := loadSyncTestHolder(t, cfgPath)
	logger, console, logPath := dualLoggerForTest(t, CLIFlags{})

	watchErr := errors.New("another onedrive-go sync is already syncing this folder")
	run := testSyncDaemonRun(t, holder, func(_ *multisync.OrchestratorConfig) syncDaemonOrchestrator {
		return &testSyncDaemonOrchestrator{err: watchErr}
	})
	run.logger = logger
	err := runSyncDaemon(t.Context(), run)
	require.ErrorIs(t, err, watchErr)

	record := logFileRecord(t, readLogFile(t, logPath), watchStoppedWithErrorMessage)
	assert.Equal(t, "ERROR", record["level"])
	assert.Contains(t, record["error"], "already syncing this folder", "the log file says why")
	assert.NotContains(t, console.String(), watchStoppedWithErrorMessage,
		"the terminal gets the reason once, from main")
}

// A sync's identity probe and its engines use one session runtime, the
// command's, so one process keeps one token source per sign-in file
// (R-6.8.27): the watch's orchestrator gets the runtime the probe used, and
// the command built no other.
//
// Validates: R-6.8.27
func TestRunSync_ProbeAndEngineShareOneSessionRuntime(t *testing.T) {
	setTestDriveHome(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := driveid.MustCanonicalID("personal:one-runtime-example-com")
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, t.TempDir()))

	cc := &CLIContext{
		Logger:       slog.New(slog.DiscardHandler),
		OutputWriter: io.Discard,
		StatusWriter: io.Discard,
		CfgPath:      cfgPath,
	}
	orch := &testSyncDaemonOrchestrator{}
	var engineRuntime *driveops.SessionRuntime
	cc.seams.syncDaemonOrchestrator = func(cfg *multisync.OrchestratorConfig) syncDaemonOrchestrator {
		engineRuntime = cfg.Runtime
		return orch
	}
	ctx := context.WithValue(t.Context(), cliContextKey{}, cc)

	require.NoError(t, runSyncCommand(ctx, cc, syncCommandOptions{Mode: syncdomain.SyncBidirectional, Watch: true}))

	require.True(t, orch.called)
	require.NotNil(t, engineRuntime)
	assert.Same(t, cc.Runtime, engineRuntime, "the engines run on the command's runtime")
	assert.Len(t, cc.runtimes, 1, "the command built one runtime for its probe and its engines")
}

// The daemon reuses a runtime the command already has instead of building a
// second one beside it.
//
// Validates: R-6.8.27
func TestSyncSessionRuntime_ReusesTheCommandsRuntime(t *testing.T) {
	t.Parallel()

	cc := &CLIContext{Logger: slog.New(slog.DiscardHandler)}
	first := cc.syncSessionRuntime(cc.Logger)

	assert.Same(t, first, cc.syncSessionRuntime(cc.Logger))
	assert.Same(t, first, cc.runtime(), "the probe's runtime is the same one")
	assert.Len(t, cc.runtimes, 1)
}
