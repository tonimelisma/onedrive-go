package sync

import (
	"context"
	"fmt"
	"os"
	slashpath "path"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// Validates: R-2.15.4, R-2.1.7
//
// A watch whose last look lacks what OneDrive did not answer looks again by
// itself: with nothing more changing on either side, no event would ask for it.
// The wait grows only with the looks it asked for that lacked the same again.
// What changes elsewhere meanwhile, and is planned, neither postpones the look
// nor lengthens the wait, and an item missed for the first time is not kept
// waiting for one that OneDrive has not answered about for long.
func TestSteps_AWatchLooksAgainAtWhatOneDriveDidNotAnswer(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, _ := newTestEngine(t, remote.client(t))
	clock := syncfixture.NewManualClock(time.Now())
	installManualClockForTestEngine(eng, clock)
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)

	install := func(unanswered ...string) {
		gaps := lookGaps{missed: map[syncdecide.Read]bool{}}
		for _, id := range unanswered {
			gaps.missed[syncdecide.Read{Ref: id}] = true
		}
		rt.noteInstalledPlan(gaps)
		rt.lookAgain()
	}
	asked := func() bool {
		for { // as the loop does between two events
			if did, err := rt.doOrWait(t.Context(), time.Time{}); !did {
				require.NoError(t, err)
				return rt.resources.dirtyBuf.FlushImmediate() != nil
			}
		}
	}
	// A wait of a second is at most a quarter longer or shorter, by its jitter.
	install("a")
	for range 12 {
		clock.Advance(50 * time.Millisecond)
		require.False(t, asked(), "not at once")
		install("a") // another file was saved
	}
	clock.Advance(650 * time.Millisecond)
	require.True(t, asked(), "a second after the look that lacked it, whatever was planned since")

	install("a")
	clock.Advance(1400 * time.Millisecond)
	require.False(t, asked(), "the look it asked for lacked the same: twice the wait")
	clock.Advance(1100 * time.Millisecond)
	require.True(t, asked())

	for range 10 {
		install("a")
		clock.Advance(2 * time.Hour)
		require.True(t, asked())
	}
	install("a")
	clock.Advance(5 * time.Minute)
	require.False(t, asked())
	install("a", "b")
	clock.Advance(1250 * time.Millisecond)
	require.True(t, asked(), "another item is looked at again as soon as the first was")

	install("b")
	install()
	clock.Advance(2 * time.Hour)
	assert.False(t, asked(), "a look that has everything asks for none")
}

// Validates: R-2.1.7, R-6.6.28
//
// A one-shot run says that it left work when OneDrive did not answer about an
// item its listing left open: the file stays here, and the next sync, which
// gets the answer, deletes it.
func TestSteps_ARunThatGotNoAnswerLeavesTheItemForTheNextSync(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-gone", "root", "gone.txt", "gone\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	client := remote.client(t)
	answer, silent := client.GetItemFn, false
	client.GetItemFn = func(ctx context.Context, drive driveid.ID, id string) (*graph.Item, error) {
		if silent && id == "item-gone" {
			return nil, graph.ErrServerError
		}

		return answer(ctx, drive, id)
	}
	eng, syncRoot := newTestEngine(t, client)
	runScenarioPass(t, eng)

	remote.deleteAt(t, "gone.txt")
	silent = true
	report := runScenarioPass(t, eng)
	assert.Equal(t, 1, report.LeftForNextSync)
	assert.FileExists(t, filepath.Join(syncRoot, "gone.txt"))

	silent = false
	report = runScenarioPass(t, eng)
	assert.Zero(t, report.LeftForNextSync)
	assert.NoFileExists(t, filepath.Join(syncRoot, "gone.txt"))
}

// Validates: R-2.1, R-6.10.31
//
// Steps of every kind run at once: files made, edited, moved and deleted on
// both sides in the same folders. Under the race detector, with repeats, this
// is the test of the work and the store being shared by the workers.
func TestSteps_ManyStepsAtOnceConverge(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	folders := []string{"a", "b", "c", "d"}
	for _, folder := range folders {
		remote.addFolder("item-"+folder, "root", folder)
		for _, file := range []string{"edited-here", "edited-online", "gone-here", "gone-online", "moved"} {
			remote.addFile(t, "item-"+folder+"-"+file, "item-"+folder, file, folder+" "+file+"\n")
		}
	}
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	wanted := make([]string, 0, 5*len(folders))
	for i, folder := range folders {
		here := filepath.Join(syncRoot, folder)
		syncfixture.WriteLocalFile(t, syncRoot, folder+"/edited-here", folder+" by the user\n")
		syncfixture.WriteLocalFile(t, syncRoot, folder+"/deep/new-here", folder+" new here\n")
		require.NoError(t, os.Remove(filepath.Join(here, "gone-here")))
		require.NoError(t, os.Rename(filepath.Join(here, "moved"), filepath.Join(syncRoot, folders[(i+1)%len(folders)], folder+"-moved")))
		remote.setContent(t, "item-"+folder+"-edited-online", folder+" online\n")
		remote.addFile(t, "item-"+folder+"-new", "item-"+folder, "new-online", folder+" new online\n")
		remote.deleteAt(t, folder+"/gone-online")
		wanted = append(wanted, folder+" by the user\n", folder+" new here\n", folder+" moved\n",
			folder+" online\n", folder+" new online\n")
	}
	report := runScenarioPass(t, eng)

	assert.Zero(t, report.Failed+report.Superseded+report.LeftForNextSync)
	assert.Equal(t, remote.tree(), harnessLocalTree(t, syncRoot))
	files := slices.DeleteFunc(modelContents(remote.tree()), func(c string) bool { return c == syncfixture.ModelFolderSentinel })
	assert.ElementsMatch(t, wanted, files, "each content once, and nothing else")
}

// Validates: R-2.5.8, R-2.17.1, R-6.10.31
//
// The store cannot write one time, at each place a sync writes to it: a commit
// or an item. The sync may fail; the ones after it end with both sides equal
// and every content kept once.
func TestSteps_AStoreThatCannotWriteOnceLosesNothing(t *testing.T) {
	t.Parallel()

	for _, statement := range []string{syncfixture.FaultCommit, "INTO items"} {
		reached := false
		for skip := 0; skip == 0 || reached; skip++ {
			ok := t.Run(fmt.Sprintf("%s %d", statement, skip+1), func(t *testing.T) {
				reached = aStoreFaultLosesNothing(t, statement, skip)
			})
			require.True(t, ok)
		}
	}
}

// aStoreFaultLosesNothing reports whether the statement was reached.
func aStoreFaultLosesNothing(t *testing.T, statement string, skip int) bool {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	for _, folder := range []string{"a", "b"} {
		remote.addFolder("item-"+folder, "root", folder)
	}
	for _, file := range []string{"edited-here", "edited-online", "gone-here", "gone-online", "moved-here", "moved-online"} {
		remote.addFile(t, "item-"+file, "item-a", file, file+"\n")
	}
	eng, fault := newTestEngineOnFaultStore(t, remote.client(t))
	syncRoot := eng.syncRoot
	runScenarioPass(t, eng)

	syncfixture.WriteLocalFile(t, syncRoot, "a/edited-here", "by the user\n")
	syncfixture.WriteLocalFile(t, syncRoot, "b/deep/new-here", "new here\n")
	require.NoError(t, os.Remove(filepath.Join(syncRoot, "a", "gone-here")))
	require.NoError(t, os.Rename(filepath.Join(syncRoot, "a", "moved-here"), filepath.Join(syncRoot, "b", "moved-here")))
	remote.setContent(t, "item-edited-online", "online\n")
	remote.addFile(t, "item-new", "item-b", "new-online", "new online\n")
	remote.moveAt(t, "a/moved-online", "b/moved-online")
	remote.deleteAt(t, "a/gone-online")

	before := fault.Fired()
	fault.ArmAfter(statement, skip, syncfixture.ErrInjectedFault)
	if _, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{}); err != nil {
		t.Logf("the sync ended with: %v", err)
	}
	reached := fault.Fired() > before
	fault.Arm("", nil)
	for range 3 {
		expireRetryWork(t, eng)
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
	}

	assert.Equal(t, remote.tree(), harnessLocalTree(t, syncRoot))
	files := slices.DeleteFunc(modelContents(remote.tree()), func(c string) bool { return c == syncfixture.ModelFolderSentinel })
	assert.ElementsMatch(t, []string{
		"by the user\n", "new here\n", "moved-here\n", "online\n", "new online\n", "moved-online\n",
	}, files, "each content once, and nothing else")

	return reached
}

// Validates: R-2.17.10
//
// The folder q was replaced with a file here while OneDrive edited a file in
// it, so q lives and the other file in it goes. That one was named by its
// place in a folder this side no longer has, which came out as the path of an
// other file beside q: the delete was refused on every pass (chaos seed 5069).
func TestSteps_ADeleteInAFolderThisSideLostNamesItsOwnPath(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-q", "root", "q")
	remote.addFile(t, "item-gone", "item-q", "a.txt", "gone\n")
	remote.addFile(t, "item-c", "item-q", "c.txt", "c\n")
	remote.addFile(t, "item-a", "root", "a.txt", "beside\n")
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, "q")))
	syncfixture.WriteLocalFile(t, syncRoot, "q", "a file now\n")
	remote.setContent(t, "item-c", "edited online\n")

	report := runScenarioPass(t, eng)

	assert.Zero(t, report.Superseded)
	assert.Equal(t, []string{"item-gone"}, remote.deletes)
	assert.Subset(t, modelContents(remote.tree()), []string{"a file now\n", "edited online\n", "beside\n"})
	assert.Equal(t, remote.tree(), harnessLocalTree(t, syncRoot))
}

// Validates: R-2.3.5
//
// Most programs save a file as a new one put in the place of the old. The user
// did that while OneDrive moved the file: it is one file, edited and moved.
func TestSteps_AFileSavedAnewWhileOneDriveMovedItIsOneFile(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", "docs")
	remote.addFile(t, "item-a", "root", "a.txt", "before\n")
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	saved := filepath.Join(syncRoot, ".a.txt.saving")
	require.NoError(t, os.WriteFile(saved, []byte("saved anew\n"), 0o600))
	require.NoError(t, os.Rename(saved, filepath.Join(syncRoot, "a.txt")))
	remote.move("item-a", "item-docs", "b.txt")

	runScenarioPass(t, eng)

	assert.Equal(t, map[string]string{"docs": "/", "docs/b.txt": "saved anew\n"}, remote.tree())
	assert.Equal(t, remote.tree(), harnessLocalTree(t, syncRoot))
	assert.Equal(t, "docs/b.txt", remote.pathOf("item-a"), "it is the same file on OneDrive")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-2.17.2
//
// A decision is made from the store as it is when it looks, not from the
// copy of the synced items a run loaded before.
func TestSteps_ADecisionReadsTheStoreNotTheRunsCache(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{GetItemFn: itemsAreGone})
	flow := testEngineFlow(t, eng)
	_, err := eng.store.Load(t.Context())
	require.NoError(t, err)
	syncstoretest.SeedSynced(t, eng.store, syncstoretest.SyncedFolder("fm2", "item-fm2"))

	look, err := flow.readItemLook(t.Context(), eng.store, &localLook{})
	require.NoError(t, err)

	require.Len(t, look.known.Items, 1)
	assert.Equal(t, "fm2", look.known.Items[0].Agreed.Place.Name)
}

// Validates: R-6.2.16, R-2.8.11
//
// What sync remembers of a file names a folder it knows nothing of, so no
// decision can be made. The run, and the replan of a watch, end with the error
// that says so before any step: nothing is uploaded, downloaded or deleted.
func TestSteps_ADecisionThatCannotBeMadeEndsTheRun(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-a", "root", "a.txt", "a\n")
	remote.addFile(t, "item-b", "root", "b.txt", "b\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)
	_, err := syncstoretest.RawDB(t, h.eng.store).ExecContext(t.Context(),
		`UPDATE items SET agreed_parent = 999, l_parent = 999, r_parent = 999 WHERE agreed_name = 'a.txt'`)
	require.NoError(t, err)
	syncfixture.WriteLocalFile(t, h.syncRoot, "new.txt", "new here\n")
	remote.deleteAt(t, "b.txt")
	online, here := remote.tree(), harnessLocalTree(t, h.syncRoot)

	_, err = h.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.ErrorIs(t, err, syncdecide.ErrPart)

	setupWatchEngine(t, h.eng)
	bl, err := h.eng.store.Load(t.Context())
	require.NoError(t, err)
	rt := testEngineFlow(t, h.eng)
	applied, err := rt.runSteadyStateReplan(t.Context(), &runPipeline{bl: bl, mode: syncdomain.SyncBidirectional})
	require.ErrorIs(t, err, syncdecide.ErrPart)
	assert.False(t, applied)
	assert.Empty(t, rt.currentOutbox())
	assert.Equal(t, online, remote.tree())
	assert.Equal(t, here, harnessLocalTree(t, h.syncRoot))
}

// pendingCreateAt is what sync remembers of a create on OneDrive at path that
// it did not see end.
func pendingCreateAt(
	ctx context.Context, store *syncstore.SyncStore, path string,
) (pending syncdomain.PendingCreate, found bool, err error) {
	pending.ItemID, _, found, err = store.CreateNotedForTest(ctx, slashpath.Base(path))

	return pending, found, err
}

// movesNotedHere is how many moves here sync remembers as begun.
func movesNotedHere(t *testing.T, store *syncstore.SyncStore) (noted int) {
	t.Helper()

	require.NoError(t, syncstoretest.RawDB(t, store).QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM items WHERE l_begun IS NOT NULL`).Scan(&noted))

	return noted
}

// itemsAreGone answers a direct read as OneDrive does for an item its list no
// longer has.
func itemsAreGone(context.Context, driveid.ID, string) (*graph.Item, error) {
	return nil, graph.ErrNotFound
}

// recordCreate leaves the record of a create on OneDrive that a run did not
// see end, with the item's ID when its answer came. The file was here then.
func recordCreate(ctx context.Context, store *syncstore.SyncStore, pending *syncdomain.PendingCreate) error {
	return store.SeedCreateForTest(ctx, pending)
}

// plannedActions are the actions of a plan, which counts them and has them in
// its steps. It uses the steps up.
func plannedActions(t *testing.T, runtime *runtimePlan) []*syncexec.StepWork {
	t.Helper()

	var actions []*syncexec.StepWork
	require.NoError(t, runtime.Steps.forecast(func(work *syncexec.StepWork) {
		actions = append(actions, work)
	}))
	require.Len(t, actions, runtime.Plan.Count())

	return actions
}
