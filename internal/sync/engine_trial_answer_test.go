package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.10.5, R-2.10.14
//
// What a trial that failed says of the scope it tried. An answer about the item is one that
// OneDrive gave: it is there, and throttles no one. It says nothing of any other scope.
func TestEngineFlow_WhatAFailedTrialSaysOfItsScope(t *testing.T) {
	t.Parallel()

	answered := func(status int) error { return &graph.GraphError{StatusCode: status, Err: graph.ErrBadRequest} }
	for _, tc := range []struct {
		name  string
		err   error
		opens bool
	}{
		{name: "400", err: answered(http.StatusBadRequest), opens: true},
		{
			name:  "400 for a path that is too long",
			err:   &graph.GraphError{StatusCode: http.StatusBadRequest, Message: "the name is too long", Err: graph.ErrBadRequest},
			opens: true,
		},
		{name: "403", err: answered(http.StatusForbidden), opens: true},
		{name: "404", err: answered(http.StatusNotFound), opens: true},
		{name: "409", err: answered(http.StatusConflict), opens: true},
		{name: "412", err: answered(http.StatusPreconditionFailed), opens: true},
		{
			name:  "412 that shows the plan to be stale",
			err:   fmt.Errorf("%w: %w", syncdomain.ErrActionPreconditionChanged, answered(http.StatusPreconditionFailed)),
			opens: true,
		},
		{name: "423", err: answered(http.StatusLocked), opens: true},
		{
			name:  "409 for a name that is taken",
			err:   fmt.Errorf("%w: %w", syncexec.NewRemoteNameTakenError("A.txt", "a.txt"), answered(http.StatusConflict)),
			opens: true,
		},
		{name: "malware", err: graph.ErrMalwareDetected, opens: true},

		{name: "408", err: answered(http.StatusRequestTimeout)},
		{name: "429", err: throttledFor(time.Minute)},
		{name: "500", err: answered(http.StatusInternalServerError)},
		{name: "501", err: answered(http.StatusNotImplemented)},
		{name: "503", err: answered(http.StatusServiceUnavailable)},
		{name: "503 with a time", err: &graph.GraphError{StatusCode: http.StatusServiceUnavailable, RetryAfter: time.Minute, Err: graph.ErrServerError}},
		{name: "507", err: answered(http.StatusInsufficientStorage)},
		{name: "a transfer address that refused its key", err: &graph.GraphError{StatusCode: http.StatusUnauthorized, Err: graph.ErrPreAuthURLRejected}},
		{name: "no answer", err: context.DeadlineExceeded},
		{name: "a name known to be taken, so not asked for", err: syncexec.NewRemoteNameTakenError("A.txt", "a.txt")},
		{name: "a full disk", err: syscall.ENOSPC},
		{name: "a file that cannot be read here", err: syscall.EIO},
		{name: "a file that changed here", err: syncdomain.ErrActionPreconditionChanged},
		{name: "an error of no known kind", err: errors.New("no known kind")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.opens, failedTrialOpensForTest(t, syncdomain.SKService(), tc.err), "the service")
			drive := newSingleOwnerEngine(t).driveID
			assert.Equal(t, tc.opens, failedTrialOpensForTest(t, syncdomain.SKThrottleDrive(drive), tc.err), "the throttled drive")
			assert.False(t, failedTrialOpensForTest(t, syncdomain.SKQuotaOwn(), tc.err), "the full OneDrive")
			assert.False(t, failedTrialOpensForTest(t, syncdomain.SKDiskLocal(), tc.err), "the full disk here")
		})
	}
}

// failedTrialOpensForTest reports whether the trial of scope that failed with err lets out
// the other step that waits for scope.
func failedTrialOpensForTest(t *testing.T, scope syncdomain.ScopeKey, err error) bool {
	t.Helper()

	eng := newSingleOwnerEngine(t)
	flow := testEngineFlow(t, eng)
	setTestBlockScope(t, eng, &syncdomain.BlockScope{Key: scope, TrialInterval: time.Minute, NextTrialAt: eng.nowFunc()})
	step := func(name string) *syncexec.StepWork {
		seedWaitingForTest(t, eng, testRetryWork(name, "", "make on OneDrive"), scope)

		return flow.sched.Track(&syncexec.StepWork{
			Step: syncexec.UploadForTest(syncfixture.ItemAt(name)), Path: name, DriveID: eng.driveID,
		})
	}
	other, trial := step("other.txt"), step("trial.txt")
	flow.sched.Hold(other, syncsched.HeldScope, scope, time.Time{})

	failed := syncexec.CompletionForTest(&syncexec.Completion{StepWork: trialForTest(trial, scope), Err: err, ErrMsg: err.Error()})
	decision := classifyResult(failed)
	ready, applyErr := flow.applyCompletionForTest(t.Context(), &decision, failed)
	require.NoError(t, applyErr)
	require.Equal(t, len(ready) == 0, flow.sched.IsHeldForTest(other.Step.Task()))

	return len(ready) > 0
}

// Validates: R-2.10.5
//
// Ten files are locked on OneDrive when an outage ends. The first of them that is tried
// shows that OneDrive is back: the others cost no wait of their own. Steps are tried in the
// order of their IDs here, so the locked ones come first.
func TestRunOnce_ALockedFileShowsThatOneDriveIsBack(t *testing.T) {
	t.Parallel()

	for name, refusal := range outages() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			for i := range 10 {
				remote.addFile(t, fmt.Sprintf("a-locked%d", i), scenarioRootID, fmt.Sprintf("a%d", i), "x")
			}
			for i := range 2 {
				remote.addFile(t, fmt.Sprintf("z-good%d", i), scenarioRootID, fmt.Sprintf("z%d", i), "x")
			}
			client := remote.client(t)
			download, isOut := client.DownloadFn, true
			client.DownloadFn = func(ctx context.Context, drive driveid.ID, item string, w io.Writer) (int64, error) {
				switch {
				case isOut:
					return 0, refusal
				case strings.HasPrefix(item, "a-locked"):
					return 0, &graph.GraphError{StatusCode: http.StatusLocked, Err: graph.ErrLocked}
				default:
					return download(ctx, drive, item, w)
				}
			}
			eng, root := newTestEngine(t, client)
			eng.hooks.serializeWorkers = true
			clock := syncfixture.NewManualClock(time.Date(2025, 6, 15, 12, 0, 0, 0, time.UTC))
			installManualClockForTestEngine(eng, clock)
			sync := func() {
				_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
				require.NoError(t, err)
			}
			sync()
			require.Empty(t, harnessLocalTree(t, root))

			isOut = false
			clock.Advance(time.Minute)
			sync()
			require.Equal(t, map[string]string{"z0": "x", "z1": "x"}, harnessLocalTree(t, root))
		})
	}
}

// Validates: R-2.10.3
//
// OneDrive refuses every upload because it is read-only for a while. That holds back no
// download: what is new on OneDrive arrives in the next sync.
func TestRunOnce_DownloadsGoOnWhileOneDriveRefusesEveryUploadAsReadOnly(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	client, refused := remote.client(t), 0
	client.UploadCreatingFn = func(
		context.Context, string, string, io.ReaderAt, int64, graph.CreatedFunc,
	) (*graph.Item, error) {
		refused++

		return nil, &graph.GraphError{
			StatusCode: http.StatusForbidden, Code: "accessDenied", InnerCodes: []string{"serviceReadOnly"}, Err: graph.ErrForbidden,
		}
	}
	eng, root := newTestEngine(t, client)
	eng.hooks.serializeWorkers = true
	clock := syncfixture.NewManualClock(time.Date(2025, 6, 15, 12, 0, 0, 0, time.UTC))
	installManualClockForTestEngine(eng, clock)
	sync := func() {
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
	}
	for i := range 10 {
		syncfixture.WriteLocalFile(t, root, fmt.Sprintf("up%d", i), "x")
	}
	sync()
	assert.Equal(t, 10, refused, "each upload is asked for, and none waits for the others")

	remote.addFile(t, "new", scenarioRootID, "new", "x")
	clock.Advance(10 * time.Second)
	sync()
	require.Equal(t, "x", harnessLocalTree(t, root)["new"])
}
