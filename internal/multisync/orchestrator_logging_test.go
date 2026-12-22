package multisync

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	synccontrol "github.com/tonimelisma/onedrive-go/internal/synccontrol"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// logWant is a record an operation has to leave: its level, its message, and
// the attributes that say what happened.
type logWant struct {
	level   slog.Level
	message string
	attrs   map[string]string
	// has are attributes whose value the test cannot know, such as durations.
	has []string
}

// matches reports whether record is the one w describes.
func (w *logWant) matches(record *synctest.CapturedRecord) bool {
	if record.Level != w.level || record.Message != w.message {
		return false
	}
	for key, value := range w.attrs {
		if record.Attrs[key] != value {
			return false
		}
	}
	for _, key := range w.has {
		if _, ok := record.Attrs[key]; !ok {
			return false
		}
	}

	return true
}

func assertLogged(t *testing.T, capture *synctest.LogCapture, wants []logWant) {
	t.Helper()

	records := capture.Records()
	for i := range wants {
		found := false
		var near []string
		for j := range records {
			found = found || wants[i].matches(&records[j])
			if records[j].Message == wants[i].message {
				near = append(near, slog.AnyValue(records[j].Attrs).String())
			}
		}
		assert.True(t, found, "no record %+v; the same message was logged with %v", wants[i], near)
	}
}

// The log of a watch names every step of its drives and every control request
// with its answer, and never the token of a confirmation.
//
// Validates: R-6.6.42
func TestRunWatch_LogsRunnersRequestsAndReloads(t *testing.T) {
	const token = "3fa9c1d2e4b5a6f7" //nolint:gosec // a held-set token, not a credential

	rd := testStandaloneMount(t, "personal:logged-watch@example.com", "Logged")
	cfgPath := writeTestConfig(t, rd.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
	cfg.ControlSocketPath = shortControlSocketPath(t)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	capture, logger := synctest.NewLogCapture()
	cfg.Logger = logger
	orch := NewOrchestrator(cfg)
	started := make(chan struct{}, 1)
	orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				started <- struct{}{}
				<-ctx.Done()
				return ctx.Err()
			},
			confirmFn: func(context.Context, syncdomain.HeldDeleteConfirmation) error {
				return syncengine.ErrNoHeldDeletes
			},
		}, nil
	}
	drive := rd.CanonicalID.String()

	cancel, done := runWatchInBackground(t, orch)
	receiveWithin(t, started, "the drive to start")
	getControlStatus(t, cfg.ControlSocketPath)
	status, _ := postControlConfirmDeletes(t, cfg.ControlSocketPath, `{"drive":"`+drive+`","count":3,"token":"`+token+`"}`)
	require.Equal(t, http.StatusConflict, status)
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, rd.CanonicalID, "paused", "true"))
	postControlReload(t, cfg.ControlSocketPath)
	stopWatch(t, cancel, done)

	assertLogged(t, capture, []logWant{
		{level: slog.LevelDebug, message: "control channel listening; this process owns the sync", attrs: map[string]string{
			"path": cfg.ControlSocketPath, "replaced_leftover_socket": "false",
		}},
		{level: slog.LevelDebug, message: "starting watch runner", attrs: map[string]string{
			"mount_id": drive, "generation": "1", "final_drain": "false",
		}},
		{level: slog.LevelInfo, message: "Started syncing drive", attrs: map[string]string{"mount_id": drive}, has: []string{"duration"}},
		{level: slog.LevelDebug, message: "control request", attrs: map[string]string{
			"method": http.MethodGet, "path": synccontrol.PathStatus, "status": "200",
		}, has: []string{"duration"}},
		{level: slog.LevelDebug, message: "held deletes confirmation handed to the drive", attrs: map[string]string{
			"mount_id": drive, "count": "3", "confirmed": "false",
		}},
		{level: slog.LevelDebug, message: "control request", attrs: map[string]string{
			"path": synccontrol.PathConfirmDeletes, "status": strconv.Itoa(http.StatusConflict),
			"code": string(synccontrol.ErrorNoHeldDeletes),
		}},
		{level: slog.LevelDebug, message: "applying the reloaded config", attrs: map[string]string{"drives": "1", "paused": "[" + drive + "]"}},
		{level: slog.LevelDebug, message: "asked watch runner to stop", attrs: map[string]string{"mount_id": drive}},
		{level: slog.LevelDebug, message: "watch runner returned", attrs: map[string]string{"mount_id": drive, "canceled": "true"}},
		{
			level: slog.LevelDebug, message: "watch runner stopped and its sync state closed",
			attrs: map[string]string{"mount_id": drive}, has: []string{"duration", "ran_for"},
		},
		{level: slog.LevelInfo, message: "Stopped syncing drive", attrs: map[string]string{"mount_id": drive, "reason": "removed_or_paused"}},
		{level: slog.LevelInfo, message: "Reloaded the config", attrs: map[string]string{"stopped": "1"}, has: []string{"duration"}},
		{level: slog.LevelDebug, message: "control request", attrs: map[string]string{
			"path": synccontrol.PathReload, "status": "200", "answer": string(synccontrol.StatusReloaded),
		}},
		{level: slog.LevelDebug, message: "control channel closed; this process no longer owns the sync", attrs: map[string]string{"clean": "true"}},
	})
	for _, record := range capture.Records() {
		for key, value := range record.Attrs {
			assert.NotContains(t, value, token, "%q attribute %s", record.Message, key)
		}
	}
}

// The log of a one-shot pass says what became of every drive, a paused one
// and one that did not start included.
//
// Validates: R-6.6.42
func TestRunOnce_LogsEveryDrivesOutcome(t *testing.T) {
	drives := map[string]StandaloneMountConfig{}
	mounts := make([]StandaloneMountConfig, 0, 4)
	for _, name := range []string{"good", "bad", "refused", "paused"} {
		mount := testStandaloneMount(t, "personal:"+name+"@example.com", name)
		mount.Paused = name == "paused"
		mount.SelectionIndex = len(mounts)
		drives[name] = mount
		mounts = append(mounts, mount)
	}
	setupXDGIsolation(t, drives["good"].CanonicalID, drives["bad"].CanonicalID, drives["refused"].CanonicalID)
	id := func(name string) string {
		mount := drives[name]
		return mount.CanonicalID.String()
	}

	cfg := testOrchestratorConfig(t, mounts...)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	capture, logger := synctest.NewLogCapture()
	cfg.Logger = logger
	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		name := req.Mount.displayName()
		if name == "refused" {
			return nil, errors.New("its folder is missing")
		}
		return &mockEngine{
			runOnceFn: func(context.Context, syncdomain.SyncMode, syncengine.RunOptions) (*syncengine.Report, error) {
				if name == "bad" {
					return nil, errors.New("the disk is full")
				}
				return &syncengine.Report{}, nil
			},
		}, nil
	}

	orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})

	assertLogged(t, capture, []logWant{
		{level: slog.LevelInfo, message: "Skipping paused drive", attrs: map[string]string{"mount_id": id("paused")}},
		{level: slog.LevelDebug, message: "drive did not start", attrs: map[string]string{
			"mount_id": id("refused"), "error": "its folder is missing",
		}},
		{level: slog.LevelDebug, message: "drive sync started", attrs: map[string]string{"mount_id": id("good")}},
		{
			level: slog.LevelDebug, message: "drive sync ended",
			attrs: map[string]string{"mount_id": id("good"), "succeeded": "true"}, has: []string{"duration"},
		},
		{level: slog.LevelDebug, message: "drive sync ended", attrs: map[string]string{
			"mount_id": id("bad"), "succeeded": "false", "error": "the disk is full",
		}},
		{
			level: slog.LevelInfo, message: "Sync pass finished",
			attrs: map[string]string{"drives": "2", "failed": "1"}, has: []string{"skipped", "duration"},
		},
	})
}

// A drive that keeps failing leaves its failure count and its wait, and a
// pass that finds it waiting says for how much longer.
//
// Validates: R-6.6.42
func TestWatchRestart_LogsTheBackoff(t *testing.T) {
	h := newBackoffHarness(t)
	h.reconcile()
	h.exit(errors.New("database is locked"))
	h.clock.advance(time.Second)
	h.reconcile()
	h.orch.releaseRunnerRestartWaits()

	assertLogged(t, h.capture, []logWant{
		{level: slog.LevelDebug, message: "drive restart scheduled", attrs: map[string]string{
			"mount_id": h.id.String(), "consecutive_failures": "1", "retry_in": "5s",
		}},
		{level: slog.LevelDebug, message: "waiting before restarting drive", attrs: map[string]string{
			"mount_id": h.id.String(), "wait": "4s",
		}},
		{level: slog.LevelDebug, message: "drives waiting to restart may start now", attrs: map[string]string{"drives": "1"}},
	})
}

// The cleanup of a removed shortcut leaves why it ran and how it ended.
//
// Validates: R-6.6.42
func TestShortcutArtifactCleanup_LogsReasonAndOutcome(t *testing.T) {
	t.Parallel()

	const parent = "personal:parent@example.com"
	acknowledge := func(
		context.Context, syncshortcut.ShortcutChildArtifactCleanupAck,
	) (syncshortcut.ShortcutChildWorkSnapshot, error) {
		return syncshortcut.ShortcutChildWorkSnapshot{}, nil
	}
	for _, tc := range []struct {
		name      string
		removeErr error
		want      logWant
	}{
		{name: "cleaned", want: logWant{message: "the drive recorded that its removed shortcut is cleaned up"}},
		{name: "kept", removeErr: errors.New("permission denied"), want: logWant{
			message: "a removed shortcut was not cleaned up; the next pass tries again", has: []string{"error"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			child := config.ChildMountID(parent, "binding-"+tc.name)
			capture, logger := synctest.NewLogCapture()
			orch := NewOrchestrator(&OrchestratorConfig{Logger: logger})
			orch.artifactCleanup = shortcutChildArtifactCleanupExecutor{
				dataDir:              t.TempDir(),
				logger:               logger,
				remove:               func(string) error { return tc.removeErr },
				deleteUploadSessions: func(string, string) error { return nil },
			}
			err := orch.purgeShortcutChildArtifactsForDecisions(t.Context(), &runtimeWorkSet{
				CleanupChildren: []shortcutChildArtifactCleanup{{
					mountID:     child,
					namespaceID: parent,
					ackRef:      testShortcutChildAckRef(t, "binding-"+tc.name),
					localRoot:   filepath.Join(t.TempDir(), "Shortcut"),
					reason:      syncshortcut.ShortcutChildArtifactCleanupParentRemoved,
				}},
			}, map[mountID]shortcutChildAckHandle{parent: mockShortcutChildAckHandle{ackCleanupFn: acknowledge}}, nil)
			require.ErrorIs(t, err, tc.removeErr)

			tc.want.level = slog.LevelDebug
			tc.want.attrs = map[string]string{"mount_id": child, "parent_mount_id": parent}
			assertLogged(t, capture, []logWant{
				{level: slog.LevelDebug, message: "cleaning up a removed shortcut", attrs: map[string]string{
					"mount_id": child, "parent_mount_id": parent,
					"source": string(shortcutChildArtifactCleanupSourcePublished),
					"reason": string(syncshortcut.ShortcutChildArtifactCleanupParentRemoved),
				}},
				tc.want,
			})
		})
	}
}

// A perf capture that could not run leaves what was asked for and why it was
// refused.
//
// Validates: R-6.6.42
func TestPerfCapture_LogsTheRequestAndItsAnswer(t *testing.T) {
	capture, logger := synctest.NewLogCapture()
	orch := NewOrchestrator(&OrchestratorConfig{Logger: logger, ControlSocketPath: shortControlSocketPath(t)})
	orch.perfRuntime = nil
	control, err := orch.startControlServer(t.Context(), synccontrol.OwnerModeWatch, make(chan controlCommand), nil)
	require.NoError(t, err)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		synccontrol.HTTPBaseURL+synccontrol.PathPerfCapture, strings.NewReader(`{"duration_ms":1000}`))
	require.NoError(t, err)
	// #nosec G704 -- fixed Unix-domain test socket client.
	resp, err := controlTestClient(orch.cfg.ControlSocketPath).Do(req)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	closeWithin(t, "the control server", control.Close)

	assertLogged(t, capture, []logWant{
		{level: slog.LevelDebug, message: "perf capture started", attrs: map[string]string{"duration": "1s", "trace": "false"}},
		{level: slog.LevelDebug, message: "control request", attrs: map[string]string{
			"path": synccontrol.PathPerfCapture, "status": strconv.Itoa(http.StatusConflict),
			"code": string(synccontrol.ErrorCaptureUnavailable),
		}},
	})
}
