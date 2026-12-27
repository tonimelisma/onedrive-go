package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/multisync"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

func openActivityLogForTest(t *testing.T) (*activityLog, *bytes.Buffer) {
	t.Helper()
	setTestDriveHome(t)

	var logged bytes.Buffer
	logging := config.DefaultConfig().LoggingConfig
	activity := openActivityLog(&logging, slog.New(slog.NewTextHandler(&logged, nil)))
	require.NotNil(t, activity, "the activity log is on by default: %s", logged.String())

	return activity, &logged
}

func readActivityRecords(t *testing.T) []map[string]any {
	t.Helper()

	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(readLogFile(t, config.ActivityLogPath())), "\n") {
		var record map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &record), line)
		records = append(records, record)
	}

	return records
}

// Validates: R-4.7.6
func TestActivityLog_RecordsARunFromStartToEnd(t *testing.T) {
	activity, logged := openActivityLogForTest(t)

	var shown []string
	hook := activity.Hook(func(ma multisync.MountActivity) { shown = append(shown, ma.Activity.Path) })

	activity.Start([]multisync.StandaloneMountConfig{{DisplayName: "Personal", SyncRoot: "/sync"}},
		syncdomain.SyncBidirectional, false, false)
	hook(mountActivity(&syncengine.Activity{
		Kind: syncengine.ActivityUpload, Path: "a.txt", Size: 12, SizeKnown: true, Success: true,
	}))
	cause := errors.New("connection reset by peer")
	hook(mountActivity(&syncengine.Activity{
		Kind: syncengine.ActivityDownload, Path: "b.txt", WillRetry: true, Err: fmt.Errorf("download b.txt: %w", cause),
	}))
	activity.End(t.Context(), nil)

	records := readActivityRecords(t)
	require.Len(t, records, 5)
	assert.Equal(t, "run_start", records[0]["event"])
	assert.Contains(t, records[0], "version")
	assert.Equal(t, "drive", records[1]["event"])
	assert.Equal(t, "/sync", records[1]["sync_dir"])
	assert.Equal(t, "done", records[2]["status"])
	assert.InDelta(t, 12, records[2]["size"], 0)
	assert.Equal(t, "will_retry", records[3]["status"])
	assert.Equal(t, "download b.txt: connection reset by peer", records[3]["error"], "the whole chain, unlike the console")
	assert.Equal(t, "run_end", records[4]["event"])
	assert.Equal(t, "done", records[4]["status"])
	for _, record := range records {
		assert.Equal(t, records[0]["run"], record["run"], "every line names its run")
		assert.Contains(t, record, "time")
	}
	assert.Contains(t, logged.String(), fmt.Sprint("run=", records[0]["run"]), "the log file names the run too")
	assert.Equal(t, []string{"a.txt", "b.txt"}, shown, "the console hears of each action as well")

	info, err := os.Stat(config.ActivityLogPath())
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

// Validates: R-4.7.6
func TestActivityLog_LeavesOutWhatADryRunOnlyPlanned(t *testing.T) {
	activity, _ := openActivityLogForTest(t)

	activity.Hook(nil)(mountActivity(&syncengine.Activity{Kind: syncengine.ActivityUpload, Path: "a.txt", Planned: true}))
	activity.End(t.Context(), nil)

	records := readActivityRecords(t)
	require.Len(t, records, 1)
	assert.Equal(t, "run_end", records[0]["event"])
}

// Validates: R-4.7.6
func TestActivityLog_RecordsWatchTransitionsAndTheStop(t *testing.T) {
	activity, _ := openActivityLogForTest(t)

	var heard int
	lifecycle := activity.Lifecycle(func(*multisync.WatchLifecycleEvent) { heard++ })
	lifecycle(&multisync.WatchLifecycleEvent{
		Phase: multisync.WatchReady, SyncRoots: []string{"/sync"},
		Skipped: []multisync.MountStartupResult{{DisplayName: "Work", Err: errors.New("folder is gone")}},
		Paused:  []multisync.MountStartupResult{{DisplayName: "Shared"}},
	})
	lifecycle(&multisync.WatchLifecycleEvent{
		Phase: multisync.WatchReloaded, Reload: multisync.ReloadKeptPreviousSettings, Err: errors.New("bad config"),
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	activity.End(ctx, nil)

	records := readActivityRecords(t)
	require.Len(t, records, 5)
	assert.Equal(t, []any{"/sync"}, records[0]["sync_dirs"])
	assert.Equal(t, "folder is gone", records[1]["error"])
	assert.Equal(t, true, records[2]["paused"])
	assert.Equal(t, "bad config", records[3]["error"])
	assert.Equal(t, "interrupted", records[4]["status"])
	assert.Equal(t, 2, heard)
}

// Validates: R-4.7.7
func TestActivityLog_AFailedOpenWarnsAndTheSyncGoesOn(t *testing.T) {
	setTestDriveHome(t)
	require.NoError(t, os.MkdirAll(config.ActivityLogPath(), 0o700), "a folder where the log goes")

	var logged bytes.Buffer
	logging := config.DefaultConfig().LoggingConfig
	activity := openActivityLog(&logging, slog.New(slog.NewTextHandler(&logged, nil)))

	assert.Nil(t, activity)
	assert.Contains(t, logged.String(), "cannot open the activity log")

	var shown int
	activity.Start(nil, syncdomain.SyncBidirectional, true, false)
	activity.Hook(func(multisync.MountActivity) { shown++ })(mountActivity(&syncengine.Activity{}))
	activity.Lifecycle(func(*multisync.WatchLifecycleEvent) { shown++ })(&multisync.WatchLifecycleEvent{})
	activity.Summary(nil)
	activity.End(t.Context(), nil)
	assert.Equal(t, 2, shown)
}

// Validates: R-4.7.7
func TestActivityLog_AFailedWriteWarnsOnce(t *testing.T) {
	activity, logged := openActivityLogForTest(t)
	require.NoError(t, activity.file.Close())

	hook := activity.Hook(nil)
	for range 3 {
		hook(mountActivity(&syncengine.Activity{Kind: syncengine.ActivityUpload, Path: "a.txt", Success: true}))
	}

	assert.Equal(t, 1, strings.Count(logged.String(), "cannot write to the activity log"))
}

// Validates: R-4.7.6
func TestActivityLog_IsOffWhenTheConfigSaysSo(t *testing.T) {
	setTestDriveHome(t)

	logging := config.DefaultConfig().LoggingConfig
	logging.ActivityLog = false

	assert.Nil(t, openActivityLog(&logging, slog.New(slog.DiscardHandler)))
	assert.NoFileExists(t, config.ActivityLogPath())
}

// Validates: R-4.7.6
func TestActivityLog_DrivesRecordAtOnceWithoutMixingLines(t *testing.T) {
	activity, _ := openActivityLogForTest(t)
	hook := activity.Hook(nil)

	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 25 {
				hook(mountActivity(&syncengine.Activity{Kind: syncengine.ActivityUpload, Path: "a.txt", Success: true}))
			}
		})
	}
	wg.Wait()
	activity.End(t.Context(), nil)

	assert.Len(t, readActivityRecords(t), 201)
}

// Validates: R-4.7.8
func TestMainWithWriters_LogsToTheDefaultFileAtDebugLevel(t *testing.T) {
	setTestDriveHome(t)

	var stdout, stderr bytes.Buffer
	code := mainWithWriters([]string{"drive", "list"}, &stdout, &stderr)
	require.Equal(t, 0, code, "stderr: %s", stderr.String())

	assert.Contains(t, readLogFile(t, config.DefaultLogFilePath()), `"level":"DEBUG"`)
	assert.NotContains(t, stderr.String(), "DEBUG", "the console stays as quiet as before")
}

// Validates: R-4.7.8
func TestMainWithWriters_AnEmptyLogFileTurnsTheLogOff(t *testing.T) {
	setTestDriveHome(t)
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("log_file = \"\"\n"), 0o600))

	var stdout, stderr bytes.Buffer
	code := mainWithWriters([]string{"--config", cfgPath, "drive", "list"}, &stdout, &stderr)
	require.Equal(t, 0, code, "stderr: %s", stderr.String())

	assert.NoFileExists(t, config.DefaultLogFilePath())
}

// Validates: R-4.7.8
//
// The command most in need of a log is the one whose config is broken.
func TestMainWithWriters_AnUnreadableConfigStillLogsToTheDefaultFile(t *testing.T) {
	setTestDriveHome(t)
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("not toml ["), 0o600))

	var stdout, stderr bytes.Buffer
	mainWithWriters([]string{"--config", cfgPath, "drive", "list"}, &stdout, &stderr)

	assert.Contains(t, readLogFile(t, config.DefaultLogFilePath()), "config unreadable")
}
