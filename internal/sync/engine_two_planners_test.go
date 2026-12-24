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

	return tests
}
