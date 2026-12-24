package sync

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// plannerOnlyTest says why a test runs on the planner alone: what it asserts
// is a part of the planner, which goes with it.
type plannerOnlyTest struct {
	// now are the tests that prove them on a sync by item, each as
	// package.Test when it is in another package.
	now []string
	why string
}

// plannerOnly reports whether the test called name, or one it is part of, is
// deleted together with the planner.
func plannerOnly(name string) bool {
	tests := plannerOnlyTests()

	return slices.ContainsFunc(strings.Split(name, "/"), func(part string) bool {
		_, found := tests[part]

		return found
	})
}

// The list names tests that exist, and tests that take their place.
func TestPlannerOnlyTests_NameTestsOfThisPackage(t *testing.T) {
	t.Parallel()

	gone := map[string][]string{}
	for name, test := range plannerOnlyTests() {
		assert.NotEmpty(t, test.why, name)
		for _, now := range test.now {
			if !strings.Contains(now, ".") {
				now = "sync." + now
			}
			gone[name] = append(gone[name], now)
		}
	}
	synctest.AssertPromisesKept(t, "sync", gone)
}

// byPlanner is what a test expects where the planner and the decision by item
// differ by a choice, or by how they count: the comment at its use names it.
func byPlanner[T any](t *testing.T, planner, item T) T {
	t.Helper()

	if byItemInTests(t) {
		return item
	}

	return planner
}

// seenPaths are what an observation gives the decision, sorted.
type seenPaths struct {
	here, oneDrive []string
	// leftAlone are the paths, on either side, that sync does not touch.
	leftAlone []string
}

func seenByObservation(o *currentObservation) (seen seenPaths) {
	if o.items == nil {
		for i := range o.snapshot.Local {
			seen.here = append(seen.here, o.snapshot.Local[i].Path)
		}
		for i := range o.snapshot.Remote {
			seen.oneDrive = append(seen.oneDrive, o.snapshot.Remote[i].Path)
		}
		for i := range o.snapshot.ObservationIssues {
			seen.leftAlone = append(seen.leftAlone, o.snapshot.ObservationIssues[i].Path)
		}
	} else {
		for side := range o.items.look {
			paths, alone := entryPaths(o.items.look[side].Entries)
			seen.leftAlone = append(seen.leftAlone, alone...)
			if syncdecide.Side(side) == syncdecide.Here {
				seen.here = paths
			} else {
				seen.oneDrive = paths
			}
		}
	}
	for _, paths := range []*[]string{&seen.here, &seen.oneDrive, &seen.leftAlone} {
		slices.Sort(*paths)
		*paths = slices.Compact(*paths)
	}

	return seen
}

// entryPaths are the paths of a side's entries, and of those left alone.
func entryPaths(entries []syncdecide.Entry) (paths, alone []string) {
	byRef := map[string]*syncdecide.Entry{}
	for i := range entries {
		byRef[entries[i].Ref] = &entries[i]
	}
	for i := range entries {
		path := entries[i].Name
		for up := byRef[entries[i].Parent]; up != nil; up = byRef[up.Parent] {
			path = up.Name + "/" + path
		}
		if entries[i].LeftAlone {
			alone = append(alone, path)
		} else {
			paths = append(paths, path)
		}
	}

	return paths, alone
}

// plannerOnlyTests are the tests of parts that only the planner has.
func plannerOnlyTests() map[string]plannerOnlyTest {
	tests := map[string]plannerOnlyTest{
		"TestPlanning_UsesBaselineFromTheComparisonSnapshot": {
			now: []string{"TestByItem_ADecisionReadsTheStoreNotTheRunsCache"},
			why: "it hands the planner the snapshot of its comparison query",
		},
		"TestPlanFollowUp_CountsWorkLeftForTheNextPass": {
			now: []string{"TestRunOnce_OneShotUploadsLocalEditInsideFolderRenamedOnline", "TestRunOnce_FollowUpWorkTheRunEndsOnIsLeftForTheNextSync"},
			why: "it counts what a plan leaves for the next pass; one decision by item covers a move, an edit and a swap whole",
		},
		"TestRunOnce_UnclassifiedRowFailsThePassNamingThePath": {
			now: []string{"TestByItem_ADecisionThatCannotBeMadeEndsTheRun"},
			why: "it takes a rule out of the decision table",
		},
		"TestRunSteadyStateReplan_UnclassifiedRowEndsTheReplanNamingThePath": {
			now: []string{"TestByItem_ADecisionThatCannotBeMadeEndsTheRun"},
			why: "it takes a rule out of the decision table",
		},
		"TestRunOnce_AFailedCleanupCountsOnlyWhenTheLastPassFailedIt": {
			now: []string{"TestRunOnce_AFailureTheNextPassNoLongerNeedsIsNotLeft", "TestRunOnce_AFailureALaterPassFinishesIsNotLeft"},
			why: "forgetting an item both sides lost is part of saving a decision, not an action that can fail",
		},
	}
	// An action that only records what both sides already agree on runs without
	// a worker. By item that is part of saving the decision (SaveDecision).
	const onlyRecords = "it runs an action that only records"
	tests["TestRecordFrontier_PublicationOnlyPassLeavesItsRecord"] = plannerOnlyTest{
		why: onlyRecords,
		now: []string{"TestRecordFrontier_OneActionPassLeavesItsRecord", "TestRecordFrontier_RecordsTheOrderTheFrontierLeavesIn"},
	}
	tests["TestRunPublicationDrainStage_DoesNotReleaseUnrelatedHeldWork"] = plannerOnlyTest{
		why: onlyRecords,
		now: []string{"TestReleaseDueHeldTrialsNow_SkipsScopesWithoutHeldDependencyReadyCandidates"},
	}
	tests["TestRunPublicationDrainStage_PersistsRetryWorkOnPublicationCommitFailure"] = plannerOnlyTest{
		why: onlyRecords,
		now: []string{"TestEngineFlow_RetryCacheMatchesStoreAfterEveryCompletion", "TestEngineFlow_ProcessNormalDecision_InvalidTerminatesAndRecordsRetryWork", "TestByItem_AStoreThatCannotWriteOnceLosesNothing"},
	}
	tests["TestRunPublicationDrainStage_PublicationSuccessClearsRetryWorkAndAdmitsDependents"] = plannerOnlyTest{
		why: onlyRecords,
		now: []string{"TestEngineFlow_ApplyCompletionSuccess_ClearsRetryWorkAndAdmitsDependents"},
	}
	tests["TestRunPublicationDrainStage_PublicationSuccessDoesNotResetScopeFailureWindows"] = plannerOnlyTest{
		why: onlyRecords,
		now: []string{"TestEngineFlow_ProcessNormalDecision_RetryableTransientScopeEvidenceStaysUnblockedUntilScopeActivates"},
	}
	tests["TestRunPublicationDrainStage_TerminatesWhenPublicationRetryPersistenceFails"] = plannerOnlyTest{
		why: onlyRecords,
		now: []string{"TestClearRetryWorkOnSuccess_StoreFailureIsReturned", "TestOneShotRunner_HandleOneShotCompletion_AfterFatalCompletesReleasedReadyAsShutdown", "TestByItem_AStoreThatCannotWriteOnceLosesNothing"},
	}
	tests["TestRuntimeArchitecture_PublicationOnlyActionsNeverReachWorkerOutbox"] = plannerOnlyTest{
		why: onlyRecords,
		now: []string{"TestEngineFlow_ApplyCompletionSuccess_ClearsRetryWorkAndAdmitsDependents", "TestReconcileRuntimeStateStage_PrunesAndLoadsDurableRuntimeState"},
	}
	tests["TestRuntimeArchitecture_ShutdownDrainDoesNotRoutePublicationWorkToWorkers"] = plannerOnlyTest{
		why: onlyRecords,
		now: []string{"TestEngineFlow_ApplyCompletionSuccess_ClearsRetryWorkAndAdmitsDependents", "TestRuntimeArchitecture_ShutdownDrainSealsAdmissionOnCompletionError"},
	}
	tests["TestRuntimeArchitecture_WatchPathsShareAppendReadyFrontierBoundary"] = plannerOnlyTest{
		why: onlyRecords,
		now: []string{"TestEngineFlow_ApplyCompletionSuccess_ClearsRetryWorkAndAdmitsDependents", "TestReconcileRuntimeStateStage_PrunesAndLoadsDurableRuntimeState"},
	}
	tests["TestWatchRuntime_HandleWatchActionCompletion_DrainsPublicationOnlyDependents"] = plannerOnlyTest{
		why: onlyRecords,
		now: []string{"TestReconcileRuntimeStateStage_PrunesAndLoadsDurableRuntimeState"},
	}
	tests["TestWatchRuntime_HandleWatchActionCompletion_DrainsPublicationOnlyDependentsDuringBootstrap"] = plannerOnlyTest{
		why: onlyRecords,
		now: []string{"TestEngineFlow_ApplyCompletionSuccess_ClearsRetryWorkAndAdmitsDependents", "TestReconcileRuntimeStateStage_PrunesAndLoadsDurableRuntimeState"},
	}
	tests["TestWatchRuntime_HandleWatchHeldRelease_RetryTickReducesReleasedPublicationRetryOnEngineSide"] = plannerOnlyTest{
		why: onlyRecords,
		now: []string{"TestReleaseDueHeldRetriesNow_ReleasesHeldRetryEntriesOnly", "TestWatchRuntime_ArmRetryTimer_KicksImmediatelyWhenRetryIsDue", "TestReconcileRuntimeStateStage_PrunesAndLoadsDurableRuntimeState"},
	}
	tests["TestWatchRuntime_RunNonDrainingWatchStep_BootstrapRetryTickReducesReleasedPublicationRetryOnEngineSide"] = plannerOnlyTest{
		why: onlyRecords,
		now: []string{"TestReleaseDueHeldRetriesNow_ReleasesHeldRetryEntriesOnly", "TestWatchRuntime_ArmRetryTimer_KicksImmediatelyWhenRetryIsDue", "TestReconcileRuntimeStateStage_PrunesAndLoadsDurableRuntimeState"},
	}
	addTestsOfTheComparison(tests)
	addTestsOfTheRowsByPath(tests)

	return tests
}

// addTestsOfTheComparison adds the tests of the plan made from the comparison
// of the sides by path: what a plan leaves for a next pass, the order its
// actions carry, and the check of an action against the store.
func addTestsOfTheComparison(tests map[string]plannerOnlyTest) {
	add := func(why string, now []string, names ...string) {
		for _, name := range names {
			tests[name] = plannerOnlyTest{why: why, now: now}
		}
	}
	add("it reads the comparison query", []string{
		"syncdecide.TestDecide_EveryStateOfOnePath", "syncdecide.TestWork_OneWay",
		"TestFilterLifecycle_LocalSnapshotRefreshAndRemoteRawReprojection",
	}, "TestReadPlanningSnapshot_FiltersCurrentStateBeforeComparison")
	add("a folder made anew on OneDrive at its path is a row that gets another ID; by item the folder keeps its key and what is in it",
		[]string{
			"TestRunOnce_FolderRecreatedOnlineRebindsAndUploadsIntoTheNewItem",
			"syncdecide.TestDecide_EveryStateOfOnePath",
		},
		"TestQueryReconciliationState_FolderWithNewItemIDAtSamePathIsBaselineUpdate",
		"TestCommitMutation_FolderRebindUpdatesCachedChildren",
		"TestCommitMutation_FolderReboundAtSamePathRebindsItsChildren")
	add("a plan can leave work for a next pass; one decision by item covers it whole", []string{
		"TestRunOnce_OneShotUploadsLocalEditInsideFolderRenamedOnline",
		"TestRunOnce_FollowUpWorkTheRunEndsOnIsLeftForTheNextSync",
		"TestRunOnce_SwapOfTwoNamesConverges",
	},
		"TestOneShotFollowUp_StopsWithoutProgressOnFailureAndAtTheBound",
		"TestPassWithoutActions_ActionsDroppedAsACycleAreLeftForTheNextSync",
		"TestPassWithoutActions_KeepsThePlansFollowUp",
		"TestPlanFollowUp_LeftWhenTheRunEnds")
	add("it checks the planner's list of dependencies; the steps of a decision say themselves what they wait for", []string{
		"TestByItem_ADecisionThatCannotBeMadeEndsTheRun", "TestRunOnce_ExecutorPartialFailure",
	}, "TestExecutePlan_ActionsDepsLengthMismatch", "TestExecutePreparedPlan_AMismatchedPlanFailsEveryActionLoudly")
	add("a re-key is an action of its own; by item the path of a file follows from its folders", []string{
		"syncdecide.TestModel_RandomHistories", "TestRunOnce_BothSidesRenamedIdenticallyKeepsTheRemoteEditPending",
		"TestRunOnce_LocalEditEqualToUnchangedRemoteUploadsNothing", "syncdecide.TestDecide_EveryStateOfOnePath",
	}, "TestRunOnce_ARekeyOntoItsOwnPathRecordsNoUnseenEdit")
	add("an action is compared with the store before a worker gets it", []string{
		"syncexec.TestExecutor_Download_LocalContentDiffersFromBaselineIsSuperseded",
		"syncexec.TestWorkerPool_SendResultCountsLivePreconditionSupersededByCapability",
	}, "TestEngineAdmissionFreshness_RemoteMismatchRetiresWithoutDispatchOrDependents")
	add("the release of held work fails when it reads the store for the freshness of an action that only records", []string{
		"TestReleaseDueHeldRetriesNow_ReleasesHeldRetryEntriesOnly",
		"TestEngineFlow_CompleteOutboxAsShutdown_CompletesTrackedActions",
		"TestClearRetryWorkOnSuccess_StoreFailureIsReturned",
	},
		"TestOneShotRunner_ReleaseIdleDueHeldWork_ClearsShutdownCompletedOutboxOnReductionFailure",
		"TestWatchRuntime_HandleWatchHeldRelease_CompletesReleasedConcreteActionsOnReductionFailure")
}

// addTestsOfTheRowsByPath adds the tests of what is remembered by path: the
// baseline, creates that did not end, and moves here whose old name was left.
func addTestsOfTheRowsByPath(tests map[string]plannerOnlyTest) {
	add := func(why string, now []string, names ...string) {
		for _, name := range names {
			tests[name] = plannerOnlyTest{why: why, now: now}
		}
	}
	add("an outcome is written by path (CommitMutation); by item a step is recorded on its item", []string{
		"syncstore.TestStoreByItem_AnItemReadsBackAsItWasSaved",
		"syncstore.TestStoreByItem_AFailedCommitLeavesTheCacheAndTheDatabaseAgreeing",
		"syncstore.TestStoreByItem_AHeldViewFollowsAFolderThatMoves",
		"TestEngineFlow_AdmitReady_FailsClosedWhenBlockedRetryWorkPersistenceFails",
		"TestByItem_ADecisionReadsTheStoreNotTheRunsCache",
		"TestCrashRecovery_AFolderReplacedOnOneDriveWhoseDownloadWasCutConverges",
	}, "TestCommitMutation_FolderMoveKeepsHeldBaselineViewCurrent", "TestFault_BaselineCommitError",
		"TestPublicationMutation_RecordsTheObservedItem")
	add("a window reads each row before it writes it; by item it writes what OneDrive says over it, and the look reads all", []string{
		"syncstore.TestStoreByItem_ARowThatCannotBeReadEndsTheLook",
	}, "TestCommitObservation_ARemoteRowThatCannotBeReadFailsTheWindow")
	add("a create that did not end is a row by path; by item it is a note on the file, which moves and ends with it", []string{
		"syncdecide.TestRecognize_BegunSteps",
		"syncdecide.TestRecognize_ACreateThatIsNotThereMayStillCome",
		"syncdecide.TestRecognize_AnUnknownSizeIsNoEmptyFile",
		"syncstore.TestStoreByItem_DirectReadsAreRecordedForWhatTheyNamed",
		"TestRunOnce_AdoptedHashlessPlaceholderRenamedOnlineIsFinishedWithoutAConflict",
		"TestRunOnce_AdoptedPlaceholderWithAnEmptyLocalFileLosesItsRecord",
		"TestRunOnce_ClaimedZeroByteFileThenRemoteMtimeChangeIsARemoteChange",
		"TestRunOnce_PlaceholderAtAPathTheFilterHidesLosesItsRecord",
	},
		"TestCommitMutation_DeleteOutcomeDropsTheRecordOfItsItem",
		"TestCommitMutation_MoveOutcomeTakesTheRecordOfItsItemAlong",
		"TestCommitMutation_UploadWithContentKeepsTheRecordForItsEcho",
		"TestCommitObservation_APlaceholderTakingAFreedPathEndsTheRecordOfTheItemThatLeftIt",
		"TestCommitObservation_AdoptedPlaceholderRenamedOntoARecordedPathLeavesNoRecordBehind",
		"TestCommitObservation_AdoptedPlaceholderRenamedWhileEmptyTakesItsRecordAlong",
		"TestCommitObservation_PlaceholderMovedBeforeItWasAdoptedLosesItsRecord",
		"TestCommitObservation_UnknownSizeOfAPendingItemIsNotAStaleEcho",
		"TestCommitObservation_UnknownSizeOfAPendingItemIsNotAdopted",
		"TestPrunePendingCreates_DropsTheRecordOfASettledEmptyPlaceholder",
		"TestPrunePendingCreates_DropsTheRecordOfAnItemAtAPathTheScanDoesNotVisit",
		"TestUploadNewFile_ZeroByteCreateClaimedByTheObserverLeavesNoPendingRow",
		"TestWatch_ReplanWaitsWhileAnUploadRunsBeforeItPrunesPendingCreates")
	add("the old name of a move here is a row by path; by item the note on the file has both names", []string{
		"syncdecide.TestRecognize_BegunSteps", "syncdecide.TestWork_AHalfDoneMoveIsFinished",
		"TestByItem_AMoveCutOffWithoutBirthTimesIsFinished", "TestByItem_AHalfDoneMoveOfAFileBothSidesEditedKeepsBoth",
	}, "TestSettleLocalMoveLeftovers_RemovesOnlyANameThatHoldsTheMovedFile")
}
