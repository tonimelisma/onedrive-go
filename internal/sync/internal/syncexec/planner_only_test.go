package syncexec

import (
	"testing"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// plannerPromises are the tests of what a worker does with an action of the
// planner and not with a step of a decision, each with the tests that keep its
// promise. They go with the planner.
func plannerPromises() map[string][]string {
	promises := map[string][]string{}
	add := func(now []string, names ...string) {
		for _, name := range names {
			promises[name] = now
		}
	}
	// A worker commits a step to its item, not an outcome to a path.
	add([]string{"syncexec.TestWorkerPool_RecordsTheStepsItRan"},
		"TestEngineOwnsCounters",
		"TestWorkerPool_DependencyChain",
		"TestWorkerPool_FolderCreate",
		"TestWorkerPool_FolderCreateThenUpload_ParentResolvedFromBaseline",
		"TestWorkerPool_ResultChannel",
		"TestWorker_NeverCallsComplete")
	add([]string{"syncexec.TestWorkerPool_RecordsAStepThatEndedAsTheRunWasCanceled"},
		"TestWorkerPool_CommitsCompletedOutcomeAfterPoolCancellation")
	// Only the planner has an action that records and does nothing.
	add([]string{
		"syncstore.TestStoreByItem_AnItemReadsBackAsItWasSaved",
		"syncdecide.TestDecide_EveryStateOfOnePath",
		"sync.TestRunOnce_BothSidesRenamedIdenticallyKeepsTheRemoteEditPending",
	},
		"TestPublicationMutation_ARekeyRecordsNoUnseenEdit",
		"TestPublicationMutation_Cleanup",
		"TestPublicationMutation_Cleanup_FolderType",
		"TestPublicationMutation_SyncedUpdate",
		"TestPublicationMutation_SyncedUpdate_TypeFromObservedSide")
	// An action is compared with the store when a worker gets it. A step is
	// compared with the side itself, by the executor, as every action is too.
	add([]string{
		"syncexec.TestWorkerPool_SendResultCountsLivePreconditionSupersededByCapability",
		"syncexec.TestExecutor_Upload_SourceHashChangedBeforeTransferReturnsStalePrecondition",
		"syncexec.TestExecutor_Upload_OverwriteRaceWithARemoteEditIsAStalePrecondition",
		"syncexec.TestExecutor_Download_LocalContentDiffersFromBaselineIsSuperseded",
		"syncexec.TestExecutor_Download_TargetAppearsBeforeRenameReturnsStalePrecondition",
		"syncexec.TestExecutor_LocalDelete_HashMismatch_ReturnsStalePrecondition",
		"syncexec.TestExecutor_LocalDelete_FolderIdentityChangedReturnsStalePrecondition",
		"syncexec.TestExecutor_LocalMove_FolderIdentityChangedReturnsStalePrecondition",
		"syncexec.TestExecutor_RemoteMove_StaleSourcePreflightReturnsStalePrecondition",
		"sync.TestRunOnce_RemoteMoveAndEditComposeInOnePass",
		"sync.TestCrashRecovery_EveryCrashPointConverges",
	},
		"TestActionFreshness_CanceledContextFailsClosedWithoutStoreRead",
		"TestActionFreshness_LocalMoveOfAFolderMadeAgainHereRejectsAnotherFolder",
		"TestActionFreshness_LocalMoveOfAnItemThatKeepsItsPathOnOneDriveIsFresh",
		"TestActionFreshness_LocalOriginMoveRejectsADestinationBornAgain",
		"TestActionFreshness_LocalOriginMoveRejectsChangedDestination",
		"TestActionFreshness_MissingPlannerViewFailsClosedForExecutableAction",
		"TestActionFreshness_MovedIntoPlaceDownloadReadsTheMoveSource",
		"TestActionFreshness_PostRemoteMoveDownloadAllowsOnlyTheMoveProducedETagChange",
		"TestActionFreshness_PostRemoteMoveUploadAllowsMoveProducedETagChange",
		"TestActionFreshness_PostRemoteMoveUploadRejectsRemoteContentChange",
		"TestWorkerStartFreshness_DownloadDestinationAppearedIsSupersededBeforeExecution",
		"TestWorkerStartFreshness_LocalDeleteMissingIsSupersededBeforeExecution",
		"TestWorkerStartFreshness_LocalMoveSourceReplacedIsSupersededBeforeExecution",
		"TestWorkerStartFreshness_LocalUploadMismatchIsSupersededBeforeExecution",
		"TestWorkerStartFreshness_RemoteDownloadMismatchRecordsRemoteTruthCounter",
		"TestWorkerStartFreshness_SuspectLocalTruthDoesNotSupersedeFromLocalState")

	return promises
}

// Every promise of a test that goes has a test that stays.
func TestPlannerPromises_AreKeptByTests(t *testing.T) {
	t.Parallel()

	synctest.AssertPromisesKept(t, "syncexec", plannerPromises())
}
