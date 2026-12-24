package sync

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
)

// plannerOnlyTest says why a test runs on the planner alone: what it asserts
// is a part of the planner, which goes with it.
type plannerOnlyTest struct {
	// proved are the requirements its tag names.
	proved string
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

	names := map[string]bool{}
	for _, test := range packageTests {
		names[test.Name] = true
	}
	for name, test := range plannerOnlyTests() {
		assert.True(t, names[name], "%s is a test", name)
		assert.NotEmpty(t, test.why, name)
		assert.NotEmpty(t, test.proved, name)
		assert.NotEmpty(t, test.now, "%s: a promise needs a test that keeps it", name)
		for _, now := range test.now {
			assert.True(t, names[now] || strings.Contains(now, "."), "%s, in the place of %s, is a test", now, name)
			assert.NotContains(t, plannerOnlyTests(), now)
		}
	}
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
		"TestRunOnce_ASwapAlreadyWrittenHereIsRecorded": {
			proved: "R-2.17.1, R-2.17.6", now: []string{"TestByItem_SyncHistoriesEndAsPromisedOrByAListedChoice"},
			why: "it makes by hand what a sync left without writing down what it was doing; " +
				"a sync by item writes it down, and the histories have it die after each change",
		},
		"TestRunOnce_TheUsersNameForAFileALostRecordReplacedIsKept": {
			proved: "R-2.17.1, R-2.17.6", now: []string{"TestByItem_SyncHistoriesEndAsPromisedOrByAListedChoice"},
			why: "as TestRunOnce_ASwapAlreadyWrittenHereIsRecorded",
		},
		"TestPlanning_UsesBaselineFromTheComparisonSnapshot": {
			proved: "R-2.17.2", now: []string{"TestByItem_ADecisionReadsTheStoreNotTheRunsCache"},
			why: "it hands the planner the snapshot of its comparison query",
		},
		"TestPlanFollowUp_CountsWorkLeftForTheNextPass": {
			proved: "R-2.1.7",
			now:    []string{"TestRunOnce_OneShotUploadsLocalEditInsideFolderRenamedOnline", "TestRunOnce_FollowUpWorkTheRunEndsOnIsLeftForTheNextSync"},
			why:    "it counts what a plan leaves for the next pass; one decision by item covers a move, an edit and a swap whole",
		},
		"TestRunOnce_UnclassifiedRowFailsThePassNamingThePath": {
			proved: "R-6.2.16", now: []string{"TestByItem_ADecisionThatCannotBeMadeEndsTheRun"},
			why: "it takes a rule out of the decision table",
		},
		"TestRunSteadyStateReplan_UnclassifiedRowEndsTheReplanNamingThePath": {
			proved: "R-6.2.16, R-2.8.11", now: []string{"TestByItem_ADecisionThatCannotBeMadeEndsTheRun"},
			why: "it takes a rule out of the decision table",
		},
		"TestRunOnce_AFailedCleanupCountsOnlyWhenTheLastPassFailedIt": {
			proved: "R-2.1.7, R-6.6.28",
			now:    []string{"TestRunOnce_AFailureTheNextPassNoLongerNeedsIsNotLeft", "TestRunOnce_AFailureALaterPassFinishesIsNotLeft"},
			why:    "forgetting an item both sides lost is part of saving a decision, not an action that can fail",
		},
	}
	// An action that only records what both sides already agree on runs without
	// a worker. By item that is part of saving the decision (SaveDecision).
	const onlyRecords = "it runs an action that only records"
	tests["TestRecordFrontier_PublicationOnlyPassLeavesItsRecord"] = plannerOnlyTest{
		proved: "R-6.10.31", why: onlyRecords,
		now: []string{"TestRecordFrontier_OneActionPassLeavesItsRecord", "TestRecordFrontier_RecordsTheOrderTheFrontierLeavesIn"},
	}
	tests["TestRunPublicationDrainStage_DoesNotReleaseUnrelatedHeldWork"] = plannerOnlyTest{
		proved: "no requirement", why: onlyRecords,
		now: []string{"TestReleaseDueHeldTrialsNow_SkipsScopesWithoutHeldDependencyReadyCandidates"},
	}
	tests["TestRunPublicationDrainStage_PersistsRetryWorkOnPublicationCommitFailure"] = plannerOnlyTest{
		proved: "R-2.10.5, R-2.10.33", why: onlyRecords,
		now: []string{"TestByItem_AStoreThatCannotWriteOnceLosesNothing"},
	}
	tests["TestRunPublicationDrainStage_PublicationSuccessClearsRetryWorkAndAdmitsDependents"] = plannerOnlyTest{
		proved: "R-2.10.5, R-2.10.33", why: onlyRecords,
		now: []string{"TestEngineFlow_ApplyCompletionSuccess_ClearsRetryWorkAndAdmitsDependents"},
	}
	tests["TestRunPublicationDrainStage_PublicationSuccessDoesNotResetScopeFailureWindows"] = plannerOnlyTest{
		proved: "no requirement", why: onlyRecords,
		now: []string{"TestEngineFlow_ProcessNormalDecision_RetryableTransientScopeEvidenceStaysUnblockedUntilScopeActivates"},
	}
	tests["TestRunPublicationDrainStage_TerminatesWhenPublicationRetryPersistenceFails"] = plannerOnlyTest{
		proved: "R-6.8", why: onlyRecords,
		now: []string{"TestByItem_AStoreThatCannotWriteOnceLosesNothing"},
	}
	tests["TestRuntimeArchitecture_PublicationOnlyActionsNeverReachWorkerOutbox"] = plannerOnlyTest{
		proved: "R-2.10.33", why: onlyRecords,
		now: []string{"TestReconcileRuntimeStateStage_PrunesAndLoadsDurableRuntimeState"},
	}
	tests["TestRuntimeArchitecture_ShutdownDrainDoesNotRoutePublicationWorkToWorkers"] = plannerOnlyTest{
		proved: "R-2.10.33, R-6.10.10", why: onlyRecords,
		now: []string{"TestRuntimeArchitecture_ShutdownDrainSealsAdmissionOnCompletionError"},
	}
	tests["TestRuntimeArchitecture_WatchPathsShareAppendReadyFrontierBoundary"] = plannerOnlyTest{
		proved: "R-2.10.33", why: onlyRecords,
		now: []string{"TestReconcileRuntimeStateStage_PrunesAndLoadsDurableRuntimeState"},
	}
	tests["TestWatchRuntime_HandleWatchActionCompletion_DrainsPublicationOnlyDependents"] = plannerOnlyTest{
		proved: "no requirement", why: onlyRecords,
		now: []string{"TestReconcileRuntimeStateStage_PrunesAndLoadsDurableRuntimeState"},
	}
	tests["TestWatchRuntime_HandleWatchActionCompletion_DrainsPublicationOnlyDependentsDuringBootstrap"] = plannerOnlyTest{
		proved: "R-2.10.33", why: onlyRecords,
		now: []string{"TestReconcileRuntimeStateStage_PrunesAndLoadsDurableRuntimeState"},
	}
	tests["TestWatchRuntime_HandleWatchHeldRelease_RetryTickReducesReleasedPublicationRetryOnEngineSide"] = plannerOnlyTest{
		proved: "R-2.10.33", why: onlyRecords,
		now: []string{"TestReconcileRuntimeStateStage_PrunesAndLoadsDurableRuntimeState"},
	}
	tests["TestWatchRuntime_RunNonDrainingWatchStep_BootstrapRetryTickReducesReleasedPublicationRetryOnEngineSide"] = plannerOnlyTest{
		proved: "R-2.10.33", why: onlyRecords,
		now: []string{"TestReconcileRuntimeStateStage_PrunesAndLoadsDurableRuntimeState"},
	}

	return tests
}
