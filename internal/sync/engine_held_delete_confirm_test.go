package sync

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// heldDeletesOf is the held set the store records now, as the engine reads it.
func heldDeletesOf(t *testing.T, eng *testEngine) []syncdomain.HeldDelete {
	t.Helper()

	return syncstore.HeldDeletesFromRows(readHeldDeletes(t, eng))
}

// A confirmation names the held set the user was shown. The run's next plan
// releases exactly that set: deletes that appeared after the user looked are
// judged by the hold again, and a confirmation of a set that is no longer the
// one held is refused and releases nothing.
//
// Validates: R-6.2.17, R-6.4.2
func TestHeldDeleteConfirmation_ReleasesOnlyTheSetItNames(t *testing.T) {
	t.Parallel()

	remote := seedDeleteSafetyRemote(t, 200)
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	for i := range 70 {
		require.NoError(t, os.Remove(deleteSafetyFilePath(syncRoot, i)))
	}
	report := runScenarioPass(t, eng)
	require.Equal(t, 70, report.HeldRemoteDeletes)
	shown := syncdomain.ConfirmationOf(heldDeletesOf(t, eng))
	require.Equal(t, 70, shown.Count)

	// After the user saw the 70 and before the pass that applies them, 70
	// more go.
	for i := 70; i < 140; i++ {
		require.NoError(t, os.Remove(deleteSafetyFilePath(syncRoot, i)))
	}

	ctx, end := eng.beginRun(t.Context(), syncdomain.SyncBidirectional)
	runner := newEngineFlow(eng.flowInputs())
	require.NoError(t, runner.acceptHeldDeleteConfirmation(ctx, shown))
	p := runner.startWorkers(ctx, syncdomain.SyncBidirectional)
	pass := &passes{}
	err := runner.runPass(ctx, p, RunOptions{}, pass)
	p.cleanup()
	require.NoError(t, end(err))
	require.NotNil(t, pass.report)

	assert.Len(t, remote.deletes, 70, "only the confirmed set is deleted on OneDrive")
	assert.Equal(t, 70, pass.report.HeldRemoteDeletes, "the deletes made after the user looked are held again")
	heldNow := heldDeletesOf(t, eng)
	require.Len(t, heldNow, 70)
	assert.Equal(t, "Docs/f071.txt", heldNow[0].Path)

	// The first set is gone; confirming it again names a set that is not
	// the one held now.
	stale := newEngineFlow(eng.flowInputs())
	err = stale.acceptHeldDeleteConfirmation(t.Context(), shown)
	require.ErrorIs(t, err, ErrHeldDeletesChanged)
	assert.Contains(t, err.Error(), "70 were shown, 70 are held now")
	assert.Empty(t, stale.approved, "a refused confirmation approves nothing")
	assert.Len(t, remote.deletes, 70)
}

// The watch loop takes a confirmation only for the set held now: a matching
// one is kept for the next plan and asks for a replan; a stale one and one
// for a drive that holds nothing are refused and ask for nothing.
//
// Validates: R-6.2.17
//
//stress:repeat
func TestWatchHeldDeleteConfirm_AcceptsOnlyTheHeldSet(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	noteChangesForTest(rt)
	ctx := t.Context()

	confirm := func(confirmation syncdomain.HeldDeleteConfirmation) error {
		request := heldDeleteConfirmRequest{confirmation: confirmation, answer: make(chan error, 1)}
		rt.handleHeldDeleteConfirm(ctx, request)
		return <-request.answer
	}

	require.ErrorIs(t, confirm(syncdomain.HeldDeleteConfirmation{Count: 1, Token: "0123456789abcdef"}), ErrNoHeldDeletes)
	assert.False(t, planAskedForTest(rt), "a refused confirmation asks for no replan")

	held := []syncdomain.HeldDelete{
		{Path: "Docs/a.txt", Side: syncdomain.DeleteSafetySideRemote, Reason: syncdomain.DeleteSafetyReasonTooMany, ItemType: syncdomain.ItemTypeFile, ItemID: "item-a"},
		{Path: "Docs/b.txt", Side: syncdomain.DeleteSafetySideRemote, Reason: syncdomain.DeleteSafetyReasonTooMany, ItemType: syncdomain.ItemTypeFile, ItemID: "item-b"},
	}
	require.NoError(t, eng.store.ReplaceHeldDeletes(ctx, held[:1]))
	shownBefore := syncdomain.ConfirmationOf(held[:1])
	require.NoError(t, eng.store.ReplaceHeldDeletes(ctx, held))

	require.ErrorIs(t, confirm(shownBefore), ErrHeldDeletesChanged, "a delete was held after the user looked")
	assert.False(t, planAskedForTest(rt))
	assert.Empty(t, rt.approved)

	require.NoError(t, confirm(syncdomain.ConfirmationOf(held)))
	assert.True(t, planAskedForTest(rt), "a taken confirmation asks for the replan that applies it")

	assert.Equal(t, map[syncdecide.ItemDelete]bool{
		{ID: "item-a", From: syncdecide.OneDrive}: true, {ID: "item-b", From: syncdecide.OneDrive}: true,
	}, rt.approved, "exactly the confirmed set")
	planned, err := rt.runWatchReplan(ctx, &runPipeline{mode: syncdomain.SyncBidirectional})
	require.NoError(t, err)
	require.True(t, planned)
	assert.Empty(t, rt.approved, "these deletes are not wanted any more, as no such item is known")
}

// A confirmation belongs to each delete it named. A plan that never ran its steps
// leaves the deletes confirmed for the next one; one whose file was put back is not
// confirmed any more, so it is held again when the file goes once more; and what went
// after the user looked is held in every plan. The store records the same.
//
// Validates: R-6.2.17, R-6.4.2
func TestHeldDeleteConfirmation_StaysWithEachDeleteUntilItIsDoneOrNoLongerWanted(t *testing.T) {
	t.Parallel()

	remote := seedDeleteSafetyRemote(t, 200)
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	remove := func(from, to int) {
		for i := from; i < to; i++ {
			require.NoError(t, os.Remove(deleteSafetyFilePath(syncRoot, i)))
		}
	}
	remove(0, 70)
	require.Equal(t, 70, runScenarioPass(t, eng).HeldRemoteDeletes)

	ctx, end := eng.beginRun(t.Context(), syncdomain.SyncBidirectional)
	defer func() { require.NoError(t, end(nil)) }()
	flow := newEngineFlow(eng.flowInputs())
	require.NoError(t, flow.acceptHeldDeleteConfirmation(ctx, syncdomain.ConfirmationOf(heldDeletesOf(t, eng))))
	plan := func() (steps, held int) {
		t.Helper()
		runtime, err := flow.runCurrentPlan(ctx, syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)

		return runtime.Plan.Count(), runtime.Report.HeldRemoteDeletes
	}
	for _, step := range []struct {
		name                 string
		change               func()
		deletes, steps, held int
	}{
		{"the first plan, whose steps never run", func() {}, 70, 70, 0},
		{"the plan that replaces it", func() {}, 70, 70, 0},
		{"many more go", func() { remove(70, 140) }, 70, 70, 70},
		{"one that was confirmed is back", func() {
			require.NoError(t, os.WriteFile(deleteSafetyFilePath(syncRoot, 0), []byte("back"), 0o600))
		}, 69, 70, 70}, // with its upload
		{"and goes again", func() { remove(0, 1) }, 69, 69, 71},
	} {
		step.change()
		steps, held := plan()
		assert.Len(t, flow.approved, step.deletes, step.name)
		assert.Equal(t, step.steps, steps, step.name)
		assert.Equal(t, step.held, held, step.name)
		assert.Len(t, heldDeletesOf(t, eng), step.held, step.name)
	}
	assert.Empty(t, remote.deletes)
}

// A confirmation that no running watch takes is refused, never kept for a
// later run.
//
// Validates: R-6.2.17
func TestEngine_ConfirmHeldDeletes_WithoutARunningWatchIsNotTaken(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	err := eng.ConfirmHeldDeletes(ctx, syncdomain.HeldDeleteConfirmation{Count: 1, Token: "0123456789abcdef"})
	require.ErrorIs(t, err, ErrConfirmationNotTaken)
}

// Each file has a copy of the same content. One side deletes the files, and the deletes on the
// other side are held; then the other side deletes the copies. Confirming the first deletes does
// them, and does not touch the copies, whose deletes nobody confirmed. Confirming those does them.
//
// Validates: R-2.17.11, R-6.2.5
func TestRunOnce_AConfirmedDeleteDoesNotWaitForACopyWhoseDeleteIsHeld(t *testing.T) {
	t.Parallel()

	const files = 60
	for name, hereFirst := range map[string]bool{"deleted here first": true, "deleted on OneDrive first": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			eng, root := newTestEngine(t, remote.client(t))
			for i := range files {
				for _, folder := range []string{"file", "copy"} {
					syncfixture.WriteTestFile(t, root, folder+"/"+strconv.Itoa(i), "content "+strconv.Itoa(i))
				}
			}
			runScenarioPass(t, eng)
			// has is whether the side has the folder, with everything in it.
			has := func(here bool, folder string) bool {
				t.Helper()
				tree := remote.tree()
				if here {
					tree = readTreeContents(t, root, true)
				}
				n := 0
				for i := range files {
					if tree[folder+"/"+strconv.Itoa(i)] == "content "+strconv.Itoa(i) {
						n++
					}
				}
				require.Contains(t, []int{0, files}, n)

				return n == files
			}
			remove := func(here bool, folder string) {
				if here {
					require.NoError(t, os.RemoveAll(filepath.Join(root, folder)))
				} else {
					remote.deleteAt(t, folder)
				}
			}
			confirm := func() *Report {
				report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{ConfirmDeletes: true})
				require.NoError(t, err)

				return report
			}

			remove(hereFirst, "file")
			runScenarioPass(t, eng)
			require.True(t, has(!hereFirst, "file"), "held")
			remove(!hereFirst, "copy")
			report := confirm()
			assert.False(t, has(!hereFirst, "file"), "confirmed")
			assert.True(t, has(hereFirst, "copy"), "the last copy, whose delete is not confirmed")
			assert.Equal(t, files+1, report.HeldLocalDeletes+report.HeldRemoteDeletes)

			report = confirm()
			assert.False(t, has(hereFirst, "copy"))
			assert.Zero(t, report.HeldLocalDeletes+report.HeldRemoteDeletes)
		})
	}
}
