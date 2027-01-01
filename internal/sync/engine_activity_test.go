package sync

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/errclass"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-6.6.18
func TestEmitActivity_ClassifiesOutcomesForDisplay(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	var got []Activity
	flow := testEngineFlow(t, eng)
	flow.deps.activityFeed = func(a Activity) { got = append(got, a) }

	failure := errors.New("boom")
	emit := func(r *syncexec.Completion, class errclass.Class) {
		flow.tellCompletion(r, &syncdomain.ResultDecision{Class: class}, true)
	}
	emit(&syncexec.Completion{StepWork: &syncexec.StepWork{Step: syncexec.DownloadForTest(0), Path: "a.txt"}, Size: 5, SizeKnown: true}, errclass.ClassSuccess)
	emit(syncexec.CompletionForTest(&syncexec.Completion{StepWork: &syncexec.StepWork{Step: syncexec.UploadForTest(0), Path: "b.txt"}, Err: failure}), errclass.ClassRetryableTransient)
	emit(syncexec.CompletionForTest(&syncexec.Completion{StepWork: &syncexec.StepWork{Step: syncexec.RemoteDeleteForTest(0), Path: "c.txt"}, Err: failure}), errclass.ClassActionable)
	emit(&syncexec.Completion{StepWork: &syncexec.StepWork{Step: syncexec.UploadForTest(0), Path: "d.txt"}}, errclass.ClassShutdown)
	emit(&syncexec.Completion{StepWork: &syncexec.StepWork{Step: syncexec.UploadForTest(0), Path: "e.txt"}}, errclass.ClassSuperseded)

	require.Len(t, got, 3, "shutdown and superseded completions are not user activity")

	assert.Equal(t, ActivityDownload, got[0].Kind)
	assert.True(t, got[0].Success)
	assert.True(t, got[0].SizeKnown)
	assert.Equal(t, int64(5), got[0].Size)

	assert.Equal(t, ActivityUpload, got[1].Kind)
	assert.False(t, got[1].Success)
	assert.True(t, got[1].WillRetry)
	require.ErrorIs(t, got[1].Err, failure)

	assert.Equal(t, ActivityRemoteDelete, got[2].Kind)
	assert.False(t, got[2].WillRetry)
	assert.ErrorIs(t, got[2].Err, failure)
}

// Validates: R-6.6.18
func TestRunOnce_ActivityHookNamesEachCompletedFile(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := newRunOnceBidirectionalMock(driveID)
	eng, syncRoot := newTestEngine(t, mock)
	syncfixture.WriteLocalFile(t, syncRoot, "local.txt", "local-content")

	var got []Activity
	eng.listeners.Activity = func(a Activity) { got = append(got, a) }

	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)

	byPath := map[string]Activity{}
	for _, a := range got {
		byPath[a.Path] = a
	}
	require.Contains(t, byPath, "remote.txt")
	require.Contains(t, byPath, "local.txt")
	assert.Equal(t, ActivityDownload, byPath["remote.txt"].Kind)
	assert.True(t, byPath["remote.txt"].Success)
	assert.Equal(t, ActivityUpload, byPath["local.txt"].Kind)
	assert.True(t, byPath["local.txt"].Success)
	assert.True(t, byPath["local.txt"].SizeKnown)
	assert.Equal(t, int64(len("local-content")), byPath["local.txt"].Size)
}

// Validates: R-6.6.18
func TestRunOnce_DryRunActivityListsPlannedSteps(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	mock := newRunOnceBidirectionalMock(driveID)
	eng, syncRoot := newTestEngine(t, mock)
	syncfixture.WriteLocalFile(t, syncRoot, "local.txt", "local-content")

	var got []Activity
	eng.listeners.Activity = func(a Activity) { got = append(got, a) }

	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{DryRun: true})
	require.NoError(t, err)

	require.NotEmpty(t, got)
	for _, a := range got {
		assert.True(t, a.Planned, "dry-run activity must be marked planned: %+v", a)
	}
}

// A delete of a folder says so on its activity, done and planned, from the
// planned step, and a report counts the folder deletes of a plan
// apart, so the console's summary never calls a folder a file.
//
// Validates: R-6.6.18, R-6.6.19
func TestActivity_AFolderDeleteIsMarkedAsAFolder(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	var got []Activity
	flow := testEngineFlow(t, eng)
	flow.deps.activityFeed = func(a Activity) { got = append(got, a) }

	steps := []*syncexec.StepWork{
		{Step: syncexec.LocalDeleteForTest(0), Path: "old"},
		{Step: syncexec.LocalDeleteForTest(0), Path: "old/a.txt"},
		{Step: syncexec.RemoteDeleteForTest(0), Path: "gone"},
		// A file here took the name of the folder deleted on OneDrive.
		{Step: syncexec.RemoteDeleteForTest(0), Path: "replaced"},
	}
	for _, i := range []int{0, 2, 3} {
		steps[i].Step.Type = syncdomain.ItemTypeFolder
	}

	for _, i := range []int{0, 3} {
		completion := syncexec.NewCompletion(steps[i], nil, nil)
		flow.tellCompletion(&completion, &syncdomain.ResultDecision{Class: errclass.ClassSuccess}, false)
	}
	flow.tellPlan(&stepPlan{Steps: steps})

	require.Len(t, got, 6)
	assert.True(t, got[0].Folder, "the done delete of a folder")
	assert.True(t, got[1].Folder, "the done delete of a folder a file here took the name of")
	assert.True(t, got[2].Folder, "the planned delete of a folder")
	assert.False(t, got[3].Folder, "the planned delete of a file")
	assert.True(t, got[4].Folder, "the planned delete of a folder on OneDrive")
	assert.True(t, got[5].Folder, "the planned delete of a folder a file here took the name of")
}

// A file that gets out of the way of OneDrive's is kept as a conflict copy:
// the feed names the file, not a move the user did not make, and the pass
// counts it apart from the moves.
//
// Validates: R-6.6.18, R-2.3.5
func TestActivity_AConflictCopyIsNoMove(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newTestEngine(t, newRunOnceBidirectionalMock(driveid.New(syncfixture.EngineTestDriveID)))
	syncfixture.WriteLocalFile(t, syncRoot, "remote.txt", "made here under the same name")
	var got []Activity
	eng.listeners.Activity = func(a Activity) {
		if a.Kind != ActivityDownload && a.Kind != ActivityUpload {
			got = append(got, a)
		}
	}
	for _, dryRun := range []bool{true, false} {
		got = nil

		report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{DryRun: dryRun})

		require.NoError(t, err)
		assert.Equal(t, []Activity{{Kind: ActivityConflictCopy, Path: "remote.txt", Planned: dryRun, Success: !dryRun}}, got)
		assert.Equal(t, 1, report.ConflictCopies)
		assert.Zero(t, report.Moves)
	}
}
