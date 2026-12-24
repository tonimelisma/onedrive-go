package sync

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.1.7, R-2.17.7
//
// OneDrive renamed a folder while the user edited a file inside it (the
// two-writer live test). The rename is applied locally first and the edit is
// planned only once the move has been made, so one `sync` used to apply the
// rename, report success and leave the edit unuploaded until the next run.
// One RunOnce now finishes it.
func TestRunOnce_OneShotUploadsLocalEditInsideFolderRenamedOnline(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-doc", "root", "doc")
	remote.addFile(t, "item-plan", "item-doc", "plan.txt", "plan v1\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	remote.moveAt(t, "doc", "docs-renamed")
	syncfixture.WriteLocalFile(t, h.syncRoot, "doc/plan.txt", "plan v2 locally\n")

	report := runScenarioPass(t, h.eng)

	assert.Equal(t, map[string]string{"docs-renamed": "/", "docs-renamed/plan.txt": "plan v2 locally\n"}, remote.tree(),
		"one sync uploads the edit as the same item at its new path")
	assert.Equal(t, "item-plan", requireScenarioRemoteID(t, remote, "docs-renamed/plan.txt"))
	requireScenarioLocalFile(t, h.syncRoot, "docs-renamed/plan.txt", "plan v2 locally\n")
	assert.NoDirExists(t, filepath.Join(h.syncRoot, "doc"))
	assert.Equal(t, 1, report.Moves, "the report covers the rename pass")
	assert.Equal(t, 1, report.Uploads, "and the follow-up pass that uploaded the edit")
	assert.Equal(t, report.Moves+report.Uploads, report.Succeeded)
	assertSyncInvariants(t, h)
	requireScenarioQuietPlan(t, h.eng)
}

// Validates: R-2.1.7, R-2.1.5
//
// A dry run previews one pass and never follows up: it executes nothing, so
// there is nothing a second pass could see differently.
func TestRunOnce_OneShotDryRunPlansOnePass(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-doc", "root", "doc")
	remote.addFile(t, "item-plan", "item-doc", "plan.txt", "plan v1\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	h.beginRound(t)
	remote.moveAt(t, "doc", "docs-renamed")
	syncfixture.WriteLocalFile(t, h.syncRoot, "doc/plan.txt", "plan v2 locally\n")

	report, err := h.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{DryRun: true})
	require.NoError(t, err)
	assert.Equal(t, 1, report.Moves)
	// A decision covers a file's place and content at once.
	assert.Equal(t, 1, report.Uploads, "one step for the edit, whatever the rename")
	assert.Empty(t, remote.moves)
	assert.Zero(t, remote.uploads)
	_, err = os.Stat(filepath.Join(h.syncRoot, "doc", "plan.txt"))
	require.NoError(t, err, "a dry run moves nothing")
}

func requireScenarioRemoteID(t *testing.T, remote *moveScenarioRemote, remotePath string) string {
	t.Helper()

	remote.mu.Lock()
	defer remote.mu.Unlock()
	item, ok := remote.itemAt(remotePath)
	require.True(t, ok, "OneDrive has %s", remotePath)

	return item.ID
}

// Validates: R-2.1.7, R-2.8.1
//
// Watch mode reaches the same follow-up state by itself. The bootstrap pass
// applies OneDrive's folder rename before the observers start, so no
// filesystem event reports it; the edit inside the folder must still reach
// OneDrive without waiting for an unrelated change or the hourly poll.
//
//stress:repeat
func TestRunWatch_FinishesWorkTheBootstrapMovesLeaveForTheNextPass(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-doc", "root", "doc")
	remote.addFile(t, "item-plan", "item-doc", "plan.txt", "plan v1\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	remote.moveAt(t, "doc", "docs-renamed")
	syncfixture.WriteLocalFile(t, h.syncRoot, "doc/plan.txt", "plan v2 locally\n")

	cancel, done := runWatchInBackground(t, h.eng, syncdomain.SyncBidirectional, quietWatchOptions())

	require.Eventually(t, func() bool {
		return remote.tree()["docs-renamed/plan.txt"] == "plan v2 locally\n"
	}, synctest.EventWait, 10*time.Millisecond, "the edit reaches OneDrive with no further event")

	synctest.StopWatch(t, cancel, done)
	requireScenarioLocalFile(t, h.syncRoot, "docs-renamed/plan.txt", "plan v2 locally\n")
}

// Validates: R-2.1.7, R-2.8.1, R-2.17.6
//
// The same rename on both sides re-keys the synced state and nothing else; the
// OneDrive edit that came with it is planned by the next pass. Nothing local
// changes, so no filesystem event follows: watch mode must run that pass by
// itself rather than leave the edit until an unrelated change.
//
//stress:repeat
func TestRunWatch_FinishesTheRemoteEditBehindARekey(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-file", "root", "a.txt", "alpha\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	require.NoError(t, os.Rename(filepath.Join(h.syncRoot, "a.txt"), filepath.Join(h.syncRoot, "b.txt")))
	remote.move("item-file", "root", "b.txt")
	remote.setContent(t, "item-file", "edited online\n")

	cancel, done := runWatchInBackground(t, h.eng, syncdomain.SyncBidirectional, quietWatchOptions())

	require.Eventually(t, func() bool {
		data, err := os.ReadFile(filepath.Join(h.syncRoot, "b.txt"))
		return err == nil && string(data) == "edited online\n"
	}, synctest.EventWait, 10*time.Millisecond, "the remote edit is downloaded with no further event")

	synctest.StopWatch(t, cancel, done)
	assert.Zero(t, remote.uploads)
}

// Validates: R-2.1.7
//
// Another pass runs only for work that a pass can finish: not without
// progress, not after a failure (it waits in retry backoff), not once the run
// is canceled, and not past the pass bound.
//
//stress:repeat
func TestOneShotFollowUp_StopsWithoutProgressOnFailureAndAtTheBound(t *testing.T) {
	t.Parallel()

	runner := &oneShotRunner{engineFlow: &engineFlow{observation: observation{deps: runtimeDeps{logger: syncfixture.TestLogger(t)}}}}
	progress := &Report{Succeeded: 1}
	for _, tt := range []struct {
		name     string
		canceled bool
		pass     int
		result   oneShotPass
		want     bool
	}{
		{name: "unfinished", pass: 1, result: oneShotPass{report: progress, unfinished: true}, want: true},
		{name: "superseded without progress", pass: 1, result: oneShotPass{report: &Report{Superseded: 1}}, want: true},
		{name: "a folder in the way", pass: 1, result: oneShotPass{report: &Report{}, covered: true}, want: true},
		{name: "nothing left", pass: 1, result: oneShotPass{report: progress}},
		{name: "no report", pass: 1, result: oneShotPass{unfinished: true}},
		{name: "no progress", pass: 1, result: oneShotPass{report: &Report{}, unfinished: true}},
		{name: "a failure", pass: 1, result: oneShotPass{report: &Report{Succeeded: 3, Failed: 1}, unfinished: true}},
		{name: "canceled", canceled: true, pass: 1, result: oneShotPass{report: progress, unfinished: true}},
		{name: "last allowed pass", pass: oneShotMaxPasses - 1, result: oneShotPass{report: progress, unfinished: true}, want: true},
		{name: "pass bound", pass: oneShotMaxPasses, result: oneShotPass{report: progress, unfinished: true}},
		{name: "superseded at the pass bound", pass: oneShotMaxPasses, result: oneShotPass{report: &Report{Superseded: 1}}},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		if tt.canceled {
			cancel()
		}
		reason, again := runner.oneShotFollowUp(ctx, tt.pass, tt.result)
		assert.Equal(t, tt.want, again, tt.name)
		assert.Equal(t, tt.want, reason != "", tt.name)
		cancel()
	}
}

// Validates: R-2.1.7
//
// A one-shot run's report adds up the work of every pass, and reports what
// is still held back as the last pass saw it.
func TestReport_WithPassAddsWorkAndKeepsTheLastHeldState(t *testing.T) {
	t.Parallel()

	errFirst := assert.AnError
	first := &Report{
		Mode: syncdomain.SyncUploadOnly, Moves: 1, Uploads: 2, ConflictCopies: 1, Succeeded: 4, Failed: 1,
		Errors: []error{errFirst}, DeferredByMode: syncdomain.DeferredCounts{Downloads: 3}, HeldRemoteDeletes: 2,
	}
	second := &Report{
		Mode: syncdomain.SyncUploadOnly, Uploads: 1, FolderCreates: 1, Succeeded: 2,
		DeferredByMode: syncdomain.DeferredCounts{Downloads: 3}, HeldLocalDeletes: 1,
	}

	var run *Report
	run = run.withPass(nil)
	assert.Nil(t, run, "a run with no pass report has none")
	run = run.withPass(first)
	require.NotNil(t, run)
	run = run.withPass(second)

	assert.Equal(t, syncdomain.SyncUploadOnly, run.Mode)
	assert.Equal(t, 1, run.Moves)
	assert.Equal(t, 3, run.Uploads)
	assert.Equal(t, 1, run.FolderCreates)
	assert.Equal(t, 1, run.ConflictCopies)
	assert.Equal(t, 6, run.Succeeded)
	assert.Equal(t, 1, run.Failed)
	assert.Equal(t, []error{errFirst}, run.Errors)
	assert.Equal(t, syncdomain.DeferredCounts{Downloads: 3}, run.DeferredByMode, "held back by the mode once, not once per pass")
	assert.Zero(t, run.HeldRemoteDeletes)
	assert.Equal(t, 1, run.HeldLocalDeletes)
	assert.Equal(t, 4, first.Succeeded, "the first pass's own report is not changed")
}
