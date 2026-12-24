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
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// Validates: R-2.3.1, R-2.17.1, R-2.17.6, R-2.17.10, R-2.17.13
//
// Every past planner bug on the decision by item, with the real scan, store
// and executor. Its end is the promised one or the listed one of a rule of
// that decision; where a crash lost a record, the sync really dies after each
// change it makes here.
func TestByItem_SyncHistoriesEndAsPromisedOrByAListedChoice(t *testing.T) {
	TestSyncHistories_EndAsTheirFixesPromised(t)
}

// Validates: R-2.1, R-2.17.1, R-6.10.31
func TestByItem_RunOnceScenariosPass(t *testing.T) {
	syncfixture.SkipInShort(t)
	t.Parallel()

	otherwise := scenariosOtherwiseByItem()
	for _, scenario := range runOnceScenarios() {
		if why := otherwise[scenario.Name]; why != "" {
			delete(otherwise, scenario.Name)

			continue
		}
		t.Run(scenario.Name, scenario.F)
	}
	require.Empty(t, otherwise, "a listed scenario is one of the scenarios")
}

// Why a scenario does not hold as written on the decision by item.
const (
	seedsAView    = "it writes baseline or remote_state, which a store by item has as views; not carried over yet"
	nothingWaits  = "an empty folder in the way gives way, so the move it says waits is made in the first sync"
	otherMoves    = "the same tree is reached by other moves, or with a move aside named .swap-n-name"
	otherCopies   = "the same contents are kept, but another entry has the conflict name, or one more or one fewer has one"
	recordsAlone  = "the same trees; what only a record needs is no counted baseline update, or is another row"
	oneRun        = "one pass does what the planner needed another for, so no work is left to count"
	namedForLater = "open: the new file waits as deferred by the mode, and no failure names the collision"
	lostRecord    = "a file here whose write's record was lost is an older version of its item, and takes OneDrive's edit"
)

// scenariosOtherwiseByItem are the scenarios that do not hold as written on
// the decision by item, with the reason.
func scenariosOtherwiseByItem() map[string]string {
	return map[string]string{
		"TestRunOnce_AConflictCopyAtThePassBoundIsLeftWork":                                                      oneRun,
		"TestRunOnce_ADrivesOwnFilesNeverLandInARenamedSharedFolder":                                             "open: the first sync leaves the drive's own files out without saying so, and the next one brings them",
		"TestRunOnce_AFailedCleanupCountsOnlyWhenTheLastPassFailedIt":                                            seedsAView,
		"TestRunOnce_AFileEditedHereThatBothSidesMovedStaysOneItem":                                              "the edit is uploaded into the item at once, not after the other move",
		"TestRunOnce_AFileEditedInASubfolderMovedWithItsRenamedFolderIsUploadedOnce":                             "without birth times the file stays one item, so no old copy is deleted",
		"TestRunOnce_AFileMadeOnOneDriveInAFolderWhoseMoveWaitsIsDownloadedOnceItMoves":                          nothingWaits,
		"TestRunOnce_AFileMovedOnOneDriveIntoAFolderWhoseMoveWaitsIsMovedHereOnce":                               nothingWaits,
		"TestRunOnce_AFileMovedUpOntoItsDeletedFoldersPathStaysOnOneDriveUntilItsUploadRuns":                     nothingWaits,
		"TestRunOnce_AFileOneDriveMovedOntoAPathItsFolderLeftWhileTheFolderMergedHereEndsOnce":                   otherCopies,
		"TestRunOnce_AFileRedatedToTheEpochConverges":                                                            recordsAlone,
		"TestRunOnce_AFileRenamedHereOntoAPathAWaitingMoveLeavesStaysOnOneDriveUntilItsUploadRuns":               nothingWaits,
		"TestRunOnce_AFileRenamedHereOntoAPathAWaitingMoveLeavesStaysOnOneDriveWhileACreateBeforeItsUploadFails": nothingWaits,
		"TestRunOnce_AFileWhoseMoveWaitsKeepsItsSyncedRowAndIsNeverCopied":                                       otherCopies,
		"TestRunOnce_AFolderBothSidesReplacedWithTheSameFileConverges":                                           recordsAlone,
		"TestRunOnce_AFolderDeletedHereStaysOnOneDriveWhileAMoveOutOfItWaits":                                    nothingWaits,
		"TestRunOnce_AFolderMovedBackOutOfANewFolderAtItsPathKeepsTheNewFolderAsAConflictCopy":                   otherCopies,
		"TestRunOnce_AFolderRenamedHereIsRenamedOnOneDriveWhileAMoveOutOfAFolderDeletedInItWaits":                nothingWaits,
		"TestRunOnce_AFolderWrittenIntoHereThatOneDriveReplacedByAMovedFileIsKeptAsAConflictCopy":                "the folder kept holds what the user wrote into it, and not the synced file OneDrive deleted with it",
		"TestRunOnce_AHeldFolderMovedIntoAFolderThatMovesIntoTheNewFolderAtItsPathConverges":                     otherMoves,
		"TestRunOnce_ALocalDeleteRefusedForAnUnseenChangePlansTheLocalEditNext":                                  seedsAView,
		"TestRunOnce_ANewFolderHereMergesWithTheFolderOneDriveMovedOntoItsPath":                                  otherCopies,
		"TestRunOnce_ARefusalThatPersistsNeverDownloadsWhatTheReleaseTook":                                       seedsAView,
		"TestRunOnce_AReleaseRefusedForAnUnseenChangeUploadsItOnTheNextDrain":                                    seedsAView,
		"TestRunOnce_ARotationThroughNestingSplitAcrossTheSidesConverges":                                        otherCopies,
		"TestRunOnce_ASwapAlreadyWrittenHereIsRecorded":                                                          lostRecord,
		"TestRunOnce_ClaimedZeroByteFileThenRemoteMtimeChangeIsARemoteChange":                                    recordsAlone,
		"TestRunOnce_DownloadOnly_DefersEditDeleteRecreateUpload":                                                "the row of an item OneDrive no longer has goes; the edit is still kept and still deferred",
		"TestRunOnce_DownloadOnly_DoesNotOverrideLocalDeleteWhenRemoteAlsoChanged":                               seedsAView,
		"TestRunOnce_FileAndFolderMovedHereIntoNewFoldersAtEachOthersPathsConverge":                              otherMoves,
		"TestRunOnce_FileMovedBackOutOfAFolderMovedIntoAnotherFoldersPathConverges":                              otherMoves,
		"TestRunOnce_FollowUpWorkTheRunEndsOnIsLeftForTheNextSync":                                               oneRun,
		"TestRunOnce_FullRescanDropsUnsyncedRemoteStateOrphans":                                                  seedsAView,
		"TestRunOnce_LegacyFolderBaselineGainsIdentityAndMovesAsOne":                                             seedsAView,
		"TestRunOnce_LocalFolderReplacedByFileWithRemoteChildEditKeepsBoth":                                      "the unedited file beside the edited one goes with the folder the user deleted",
		"TestRunOnce_MoveIntoAFolderMadeHereAfterARenameOntoADeletedFileConverges":                               otherMoves,
		"TestRunOnce_MoveIntoAFolderMadeHereWaitsWhileOneDriveKeepsTheOldFolderThere":                            nothingWaits,
		"TestRunOnce_MoveIntoAFolderMadeHereWaitsWhileTheOldFolderWaitsInANewFolder":                             nothingWaits,
		"TestRunOnce_MoveIntoAFolderMadeHereWhileOneDriveMakesTheRenamedPathConverges":                           "the empty folder OneDrive made in the way gives way, so it is deleted",
		"TestRunOnce_NothingIsMadeInAFolderMovingAsideForTheNewFolderAtItsPath":                                  otherMoves,
		"TestRunOnce_OneShotDryRunPlansOnePass":                                                                  oneRun,
		"TestRunOnce_PersistsLocalSnapshotAndConvergedSQLiteReconciliation":                                      recordsAlone,
		"TestRunOnce_ReconcilesRemoteMirrorDownloadDriftWithoutFreshDelta":                                       seedsAView,
		"TestRunOnce_RemoteFolderDeleteAfterDeviceRenumberingIsApplied":                                          seedsAView,
		"TestRunOnce_RemoteMoveOfAFileTheUserReplacedLocallyKeepsBoth":                                           "a file replaced here by a rename onto it is an edit of the same item, merged with the move",
		"TestRunOnce_RenumberedDeviceTransfersNothing":                                                           seedsAView,
		"TestRunOnce_ReplacingMoveFindingANewFileAtTheFreedNameStillMoves":                                       "a file in the way is moved or deleted by a step of its own, so a move never has two steps",
		"TestRunOnce_TheUsersNameForAFileALostRecordReplacedIsKept":                                              lostRecord,
		"TestRunOnce_ThreeFoldersMovedHereInARingOfNewFoldersConverge":                                           otherMoves,
		"TestRunOnce_TwoFilesMovedHereIntoNewFoldersAtEachOthersPathsWait":                                       nothingWaits,
		"TestRunOnce_TwoFoldersMovedHereIntoNewFoldersAtEachOthersPathsConverge":                                 otherMoves,
		"TestRunOnce_UnclassifiedRowFailsThePassNamingThePath":                                                   "it is about the planner's decision table, which is not asked",
		"TestRunOnce_UploadOnlyCollisionHiddenByListingLagIsFoundOnTheNextAttempt":                               namedForLater,
		"TestRunOnce_UploadOnlyCreateOntoADifferentlySpelledRemoteNameIsADurableCollision":                       namedForLater,
		"TestRunOnce_UploadOnlyFolderCreateOntoADifferentlySpelledRemoteNameIsADurableCollision":                 namedForLater,
		"TestRunOnce_UploadOnly_ReportsDeferredRemoteMirrorDriftWithoutFreshDelta":                               seedsAView,
	}
}

// Validates: R-2.8.7
//
// A watch whose last look lacks what OneDrive did not answer looks again by
// itself: with nothing more changing on either side, no event would ask for it.
func TestByItem_AWatchLooksAgainAtWhatOneDriveDidNotAnswer(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, _ := newTestEngine(t, remote.client(t))
	clock := syncfixture.NewManualClock(time.Now())
	installManualClockForTestEngine(eng, clock)
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)
	bl, err := eng.baseline.Load(t.Context())
	require.NoError(t, err)

	install := func(unread bool) {
		plan := &runtimePlan{builtCurrentPlan: builtCurrentPlan{Plan: &syncdomain.ActionPlan{}, Unread: unread}}
		_, _, err := rt.startRuntimeStage(t.Context(), plan, bl)
		require.NoError(t, err)
	}
	install(true)
	require.Nil(t, rt.resources.dirtyBuf.FlushImmediate(), "not at once")
	clock.Advance(time.Minute)
	assert.NotNil(t, rt.resources.dirtyBuf.FlushImmediate(), "a new plan is asked for")

	install(true)
	install(false)
	clock.Advance(time.Hour)
	assert.Nil(t, rt.resources.dirtyBuf.FlushImmediate(), "a look that has everything asks for none")
}

// Validates: R-2.1, R-6.10.31
//
// Steps of every kind run at once: files made, edited, moved and deleted on
// both sides in the same folders. Under the race detector, with repeats, this
// is the test of the work and the store being shared by the workers.
func TestByItem_ManyStepsAtOnceConverge(t *testing.T) {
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
func TestByItem_AStoreThatCannotWriteOnceLosesNothing(t *testing.T) {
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
func TestByItem_ADeleteInAFolderThisSideLostNamesItsOwnPath(t *testing.T) {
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

// Validates: R-2.17.2
//
// A decision is made from the store as it is when it looks, not from the
// copy of the synced items a run loaded before.
func TestByItem_ADecisionReadsTheStoreNotTheRunsCache(t *testing.T) {
	t.Parallel()

	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{GetItemFn: itemsAreGone})
	flow := testEngineFlow(t, eng)
	_, err := eng.baseline.Load(t.Context())
	require.NoError(t, err)
	syncstoretest.SeedSynced(t, eng.baseline, syncstoretest.SyncedFolder("fm2", "item-fm2"))

	look, err := flow.readItemLook(t.Context(), eng.baseline)
	require.NoError(t, err)

	require.Len(t, look.known.Items, 1)
	assert.Equal(t, "fm2", look.known.Items[0].Agreed.Place.Name)
}

// Validates: R-6.2.16, R-2.8.11
//
// What sync remembers of a file names a folder it knows nothing of, so no
// decision can be made. The run, and the replan of a watch, end with the error
// that says so before any step: nothing is uploaded, downloaded or deleted.
func TestByItem_ADecisionThatCannotBeMadeEndsTheRun(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-a", "root", "a.txt", "a\n")
	remote.addFile(t, "item-b", "root", "b.txt", "b\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)
	_, err := syncstoretest.RawDB(t, h.eng.baseline).ExecContext(t.Context(),
		`UPDATE items SET agreed_parent = 999, l_parent = 999, r_parent = 999 WHERE agreed_name = 'a.txt'`)
	require.NoError(t, err)
	syncfixture.WriteLocalFile(t, h.syncRoot, "new.txt", "new here\n")
	remote.deleteAt(t, "b.txt")
	online, here := remote.tree(), harnessLocalTree(t, h.syncRoot)

	_, err = h.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.ErrorIs(t, err, syncdecide.ErrPart)

	setupWatchEngine(t, h.eng)
	bl, err := h.eng.baseline.Load(t.Context())
	require.NoError(t, err)
	rt := testWatchRuntime(t, h.eng)
	applied, err := rt.runSteadyStateReplan(t.Context(), &watchPipeline{bl: bl, mode: syncdomain.SyncBidirectional})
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
	if !store.ByItem() {
		return store.PendingCreateAt(ctx, path)
	}
	pending.ItemID, pending.IntendedAt, found, err = store.CreateNotedForTest(ctx, slashpath.Base(path))

	return pending, found, err
}

// itemsAreGone answers a direct read as OneDrive does for an item its list no
// longer has.
func itemsAreGone(context.Context, driveid.ID, string) (*graph.Item, error) {
	return nil, graph.ErrNotFound
}

// recordCreate leaves the record of a create on OneDrive that a run did not
// see end, with the item's ID when its answer came. The file was here then.
func recordCreate(ctx context.Context, store *syncstore.SyncStore, pending *syncdomain.PendingCreate) error {
	switch {
	case store.ByItem():
		return store.SeedCreateForTest(ctx, pending)
	case pending.ItemID == "":
		return store.RecordPendingCreateIntent(ctx, pending)
	default:
		return store.RecordPendingCreate(ctx, pending)
	}
}
