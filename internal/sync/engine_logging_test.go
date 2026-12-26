package sync

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// requireOneRecord is the one captured record with message, about path when
// one is given.
func requireOneRecord(t *testing.T, capture *synctest.LogCapture, message, path string) synctest.CapturedRecord {
	t.Helper()

	found := capture.With(message)
	if path != "" {
		found = capture.About(message, path)
	}
	require.Len(t, found, 1, "%q about %q", message, path)

	return found[0]
}

// runLoggedBidirectionalPass runs a one-shot sync that uploads local.txt and
// downloads remote.txt, and returns what it logged.
func runLoggedBidirectionalPass(t *testing.T) *synctest.LogCapture {
	t.Helper()

	capture, logger := synctest.NewLogCapture()
	eng, syncRoot := newTestEngineWithLogger(t, newRunOnceBidirectionalMock(driveid.New(syncfixture.EngineTestDriveID)), logger)
	syncfixture.WriteLocalFile(t, syncRoot, "local.txt", "local-content")
	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	require.Equal(t, 2, report.Succeeded)

	return capture
}

// Every action is followed by its action_id from the plan to a worker and its
// result, with the facts the plan decided it from.
//
// Validates: R-6.6.42
func TestEngineLog_FollowsEachActionFromThePlanToItsResult(t *testing.T) {
	t.Parallel()

	capture := runLoggedBidirectionalPass(t)

	for path, want := range map[string]struct{ step, side string }{
		"local.txt":  {step: "make on OneDrive", side: "local"},
		"remote.txt": {step: "make here", side: "remote"},
	} {
		planned := requireOneRecord(t, capture, "action planned", path)
		assert.Equal(t, want.step, planned.Attrs["step"])
		assert.Contains(t, planned.Attrs[want.side], "type=file", "the side that holds the file is the reason")
		for _, message := range []string{"action admitted", "action dispatched", "action completed"} {
			record := requireOneRecord(t, capture, message, path)
			assert.Equal(t, planned.Attrs["action_id"], record.Attrs["action_id"], message)
			assert.Equal(t, planned.Attrs["run_id"], record.Attrs["run_id"], message)
			assert.Equal(t, slog.LevelDebug, record.Level, "%s: an item's record is never above Debug", message)
		}
		completed := requireOneRecord(t, capture, "action completed", path)
		assert.Equal(t, "true", completed.Attrs["success"])
		assert.Equal(t, "success", completed.Attrs["failure_class"])
	}
}

// A failed action's result carries its class and error, and the record of the
// retry it became says when that is due.
//
// Validates: R-6.6.42
func TestEngineLog_SaysWhatAFailedActionBecame(t *testing.T) {
	t.Parallel()

	mock := newRunOnceBidirectionalMock(driveid.New(syncfixture.EngineTestDriveID))
	mock.DownloadFn = func(context.Context, driveid.ID, string, io.Writer) (int64, error) {
		return 0, io.ErrUnexpectedEOF
	}
	capture, logger := synctest.NewLogCapture()
	eng, _ := newTestEngineWithLogger(t, mock, logger)
	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)

	completed := capture.About("action completed", "remote.txt")
	require.NotEmpty(t, completed)
	assert.Equal(t, "false", completed[0].Attrs["success"])
	assert.Contains(t, completed[0].Attrs["error"], io.ErrUnexpectedEOF.Error())
	retries := capture.About("retry_work recorded", "remote.txt")
	require.NotEmpty(t, retries)
	assert.Equal(t, completed[0].Attrs["action_id"], retries[0].Attrs["action_id"])
	assert.NotEmpty(t, retries[0].Attrs["next_retry_at"])
}

// Every phase of a pass leaves a record with its counts and duration, and no
// record holds the change-list position, which is a pre-authenticated link.
//
// Validates: R-6.6.42
func TestEngineLog_RecordsEachPhaseOfAPassAndNoChangeListPosition(t *testing.T) {
	t.Parallel()

	capture := runLoggedBidirectionalPass(t)

	for message, count := range map[string]struct{ key, value string }{
		"sync startup checks complete":      {key: "synced_entries", value: "0"},
		"OneDrive state observed and saved": {key: "items", value: "1"},
		"sync folder observed and saved":    {key: "rows", value: "1"},
		"plan built":                        {key: "actions", value: "2"},
		"plan executed":                     {key: "succeeded", value: "2"},
		"sync pass complete":                {key: "succeeded", value: "2"},
	} {
		record := requireOneRecord(t, capture, message, "")
		assert.Equal(t, count.value, record.Attrs[count.key], message)
		assert.NotEmpty(t, record.Attrs["duration"], message)
	}
	assert.NotEmpty(t, requireOneRecord(t, capture, "housekeeping complete", "").Attrs["duration"])
	decision := requireOneRecord(t, capture, "chose between a full check of OneDrive and its change list", "")
	assert.Equal(t, "no saved change-list position", decision.Attrs["reason"])

	for _, record := range capture.Records() {
		for key, value := range record.Attrs {
			assert.NotContains(t, value, "token-after", "%s: %s", record.Message, key)
		}
	}
}

// A held delete is named in the log, below what the console prints.
//
// Validates: R-6.6.42
func TestEngineLog_NamesEachHeldDeleteAtDebug(t *testing.T) {
	t.Parallel()

	capture, logger := synctest.NewLogCapture()
	remote := seedDeleteSafetyRemote(t, 200)
	eng, syncRoot := newTestEngineWithLogger(t, remote.client(t), logger)
	runScenarioPass(t, eng)
	for i := range 70 {
		require.NoError(t, os.Remove(deleteSafetyFilePath(syncRoot, i)))
	}
	require.Equal(t, 70, runScenarioPass(t, eng).HeldRemoteDeletes)

	held := capture.With("delete held for confirmation")
	require.Len(t, held, 70)
	for _, record := range held {
		assert.Equal(t, slog.LevelDebug, record.Level)
	}
	requireOneRecord(t, capture, "delete held for confirmation", "Docs/f001.txt")
}

// A watch's log follows its lifecycle from the bootstrap to a clean stop.
//
// Validates: R-6.6.42
func TestEngineLog_FollowsTheWatchLifecycle(t *testing.T) {
	t.Parallel()

	polling := make(chan struct{})
	mock := bootstrapThenHoldDeltaMock(func(ctx context.Context) error {
		close(polling)
		<-ctx.Done()
		return ctx.Err()
	})
	capture, logger := synctest.NewLogCapture()
	eng, _ := newTestEngineWithLogger(t, mock, logger)
	cancel, done := runWatchInBackground(t, eng, syncdomain.SyncBidirectional, quietWatchOptions())
	<-polling
	cancel()
	require.NoError(t, <-done)

	var phases []string
	for _, record := range capture.With("run phase changed") {
		phases = append(phases, record.Attrs["from"]+" "+record.Attrs["to"])
	}
	assert.Equal(t, []string{"starting syncing", "syncing ready", "ready watching", "watching draining", "draining stopped"}, phases)
	complete := requireOneRecord(t, capture, "bootstrap sync complete: no changes detected", "")
	assert.NotEmpty(t, complete.Attrs["duration"])
	requireOneRecord(t, capture, "shutdown drain ended", "")
	assert.Equal(t, "true", requireOneRecord(t, capture, "watch run ended", "").Attrs["clean"])
}

// An action a new plan replaces before it ran is named, not only counted.
//
// Validates: R-6.6.42
func TestEngineLog_NamesEachActionANewPlanRetires(t *testing.T) {
	t.Parallel()

	capture, logger := synctest.NewLogCapture()
	eng := newSingleOwnerEngineWith(t, func(inputs *engineInputs) { inputs.Logger = logger })
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	queued := rt.sched.Track(&syncexec.StepWork{
		Step:    syncexec.DownloadForTest(0, "old-item"),
		Path:    "old.txt",
		DriveID: eng.driveID,
	})
	rt.sched.Queued(queued)
	rt.replaceOutbox([]*syncexec.StepWork{queued})

	rt.queuePendingReplan()

	retired := requireOneRecord(t, capture, "action not run: a new plan replaces the one it is from", "old.txt")
	assert.Equal(t, "1", retired.Attrs["action_id"])
	assert.Equal(t, "make here", retired.Attrs["step"])
}

// A shared folder whose state changes says what it was, what it is and why.
//
// Validates: R-6.6.42
func TestEngineLog_SaysWhyASharedFolderIsBlocked(t *testing.T) {
	t.Parallel()

	capture, logger := synctest.NewLogCapture()
	eng, syncRoot := caseInsensitiveShortcutEngine(t, func(inputs *engineInputs) { inputs.Logger = logger })
	require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, "x2"), 0o700))

	placeSharedFolders(t, eng)

	changed := capture.With("shared folder state changed")
	require.Len(t, changed, 2, "when it is recorded, and when it is blocked")
	assert.Equal(t, string(syncshortcut.ShortcutRootStateActive), changed[1].Attrs["from"])
	assert.Equal(t, string(syncshortcut.ShortcutRootStateWaiting), changed[1].Attrs["to"])
	assert.NotEmpty(t, changed[1].Attrs["detail"])
}
