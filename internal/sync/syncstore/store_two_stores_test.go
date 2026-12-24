package syncstore

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// pathStoreTests are tests of a part that only the store by path has: they
// are deleted together with it.
type pathStoreTests struct {
	why   string
	tests []string
	// now are the tests that prove those on a store by item, each as
	// package.Test.
	now []string
}

//nolint:funlen // one entry per test
func testsOfThePathStore() []pathStoreTests {
	return []pathStoreTests{
		{
			why: "the comparison of the three sides by path is a query; by item Recognize and Decide make it",
			tests: []string{
				"TestQueryComparisonRows_UnknownSideTypeFailsTheScanNamingThePath",
				"TestSQLSameLocalEntry_EveryAliasFollowsThePattern",
				"TestQueryComparisonState_SideTypesCarryPresenceAndItemType",
				"TestQueryReconciliationState_BaselineAbsentFromBothRemovesBaseline",
				"TestQueryReconciliationState_BirthTimeAtTheSamePath",
				"TestQueryReconciliationState_EditedFileMovePairsOnlyOnABirthTimeBothRowsKnow",
				"TestQueryReconciliationState_FileDecisionMatrix",
				"TestQueryReconciliationState_FolderDecisionMatrix",
				"TestQueryReconciliationState_FolderMetadataChurnIsNoop",
				"TestQueryReconciliationState_IdentityChangeAtSamePathIsNotAnEdit",
				"TestQueryReconciliationState_LocalEditEqualToUnchangedRemoteIsABaselineUpdate",
				"TestQueryReconciliationState_LocalFileMoveIdentityWithoutContentIsNotAMove",
				"TestQueryReconciliationState_LocalFileMoveRequiresContentCorroboration",
				"TestQueryReconciliationState_LocalFolderMoveUsesFilesystemIdentity",
				"TestQueryReconciliationState_LocalMovePairingComparesBirthTimes",
				"TestQueryReconciliationState_LocallyDeletedFolderReplacedOnlineIsRecreatedLocally",
				"TestQueryReconciliationState_MissingRemoteHashIsUnknownNotChanged",
				"TestQueryReconciliationState_MovePairingRequiresTheSourceToBeVacated",
			},
			now: []string{
				"syncdecide.TestDecide_WrittenCases",
				"syncdecide.TestDecide_Rules",
				"syncdecide.TestModel_RandomHistories",
				"syncdecide.TestRecognize_AFileElsewhereIsProven",
				"syncdecide.TestDecide_AHashOneSideLacksIsNoEdit",
				"syncdecide.TestDecide_EveryStateOfOnePath",
				"syncdecide.TestWork_OneWay",
				"sync.TestRunOnce_LocalEditEqualToUnchangedRemoteUploadsNothing",
				"sync.TestRunOnce_FolderRecreatedOnlineRebindsAndUploadsIntoTheNewItem",
				"sync.TestByItem_ADecisionThatCannotBeMadeEndsTheRun",
			},
		},
		{
			why: "the planner is given the sides with what a folder gone from one hides left out; by item the look reads the sides as they are",
			tests: []string{
				"TestReplacePlannerVisibleStateTx_PruneUsesAPathRangePerMissingFolder",
				"TestReadPlanningSnapshot_ReadsEveryFactInOneTransaction",
				"TestReadPlanningSnapshot_ReturnsThePlannerVisibleCurrentTruth",
				"TestReplacePlannerVisibleStateTx_HidesALocalMovesOldNameOnlyWithoutABaselineRow",
				"TestReplacePlannerVisibleStateTx_PruneMatchesCorrelatedScan",
				"TestReplacePlannerVisibleStateTx_PrunesLocalDescendantsWhenBaselineFolderMissingLocally",
				"TestReplacePlannerVisibleStateTx_PrunesRemoteDescendantsWhenBaselineFolderMissingRemotely",
			},
			now: []string{
				"syncdecide.TestDecide_Rules",
				"syncdecide.TestRecognize_LeftAlone",
				"syncdecide.TestRecognize_BegunSteps",
				"syncdecide.TestWork_OneWay",
				"sync.TestByItem_ADecisionReadsTheStoreNotTheRunsCache",
				"sync.TestFilterLifecycle_LocalSnapshotRefreshAndRemoteRawReprojection",
				"syncstore.TestStoreByItem_APartOfTheDriveDecidesAsTheWholeDoes",
				"sync.TestRunOnce_StoreTransactionsCountOnTheRunContextCollector",
			},
		},
		{
			why: "a create is a row of pending_creates by path; by item it is a note on the item (NoteStep)",
			tests: []string{
				"TestCommitObservation_AFileDeletedAtThePathKeepsTheIntent",
				"TestPendingCreateIntent_ClearedWhenNothingWasCreatedAndKeepsAKnownItem",
				"TestPendingCreate_AnIntentRecordedBefore1970KeepsItsTimeAndStaysFresh",
				"TestPruneAbandonedCreateIntents_DropsWhatNoCreateWillClaim",
				"TestReadUnfinishedCreates_LeavesOutAnItemOnlyFoundAtThePath",
				"TestCommitObservation_AFolderDeletedAtThePathKeepsTheIntent",
				"TestCommitObservation_AdoptedHashlessPlaceholderWithMovedETagIsNotAConflict",
				"TestCommitObservation_AdoptedPlaceholderOfUnknownSizeIsNotFollowed",
				"TestCommitObservation_IntentClaimsTheEmptyFileACrashLeftUnrecorded",
				"TestCommitObservation_IntentDoesNotClaimAFileTheBaselineHolds",
				"TestCommitObservation_IntentDoesNotClaimContentOrOutliveItsTTL",
				"TestCommitObservation_OwnPlaceholderIsAdoptedAsEmptySyncedContent",
				"TestCommitObservation_PendingCreateIsDroppedOnceTheItemChanges",
				"TestCommitObservation_PlaceholderDoesNotDisplaceALiveBaselineItem",
				"TestCommitObservation_PlaceholderReplacesTheBaselineOfAnItemMovedAway",
				"TestCommitObservation_PlaceholderReplacesTheBaselineOfAnItemOneDriveDeleted",
				"TestCommitObservation_PlaceholderStateSeenAfterTheCommitIsNotARemoteChange",
				"TestCommitObservation_PlaceholderWhoseETagMovedWithoutContentIsStillAdopted",
				"TestReadUnfinishedCreates",
			},
			now: []string{
				"syncdecide.TestRecognize_BegunSteps",
				"syncdecide.TestRecognize_ACreateThatIsNotThereMayStillCome",
				"syncdecide.TestRecognize_AnUnknownSizeIsNoEmptyFile",
				"sync.TestCrashRecovery_EveryCrashPointConverges",
				"sync.TestRunOnce_InterruptedCreateFinishesIntoItsOwnPlaceholder",
				"sync.TestRunOnce_EmptyItemACrashLeftUnrecordedIsFinishedNotConflicted",
				"syncstore.TestUnfinishedCreates_AreThoseWhoseItemOneDriveNamed",
			},
		},
		{
			why: "an outcome is written by path (CommitMutation); by item a step is recorded on its item (CommitStep), and a folder that moves is one row",
			tests: []string{
				"TestActionTypeRefusals_ATypeOutsideTheEnumIsAnError",
				"TestCommitMutation_UnknownAction_ReturnsErrorAndSkipsDBWrite",
				"TestCommit_SkipsFailedOutcomes",
				"TestSQLUpsertBaseline_WritesEveryBaselineColumn",
				"TestCommitMutation_AConflictCopyEndsTheRowOfTheFileItWas",
				"TestCommitMutation_DeleteOfAnUnsyncedEntryRecordsNothing",
				"TestCommitMutation_FolderMoveOntoAFolderRowAlreadyAtTheNewPath",
				"TestCommitMutation_FolderMoveOntoARowAlreadyAtTheNewPath",
				"TestCommitMutation_FolderMoveRepathsSubtree",
				"TestCommitMutation_LocalMoveCarriesRowsMadeBelowItsSource",
				"TestCommitMutation_PersistsSideAwareFileMetadata",
				"TestCommitMutation_PersistsZeroByteSizeAsKnownZero",
				"TestCommitMutation_UnknownActionChangesNeitherDatabaseNorCache",
				"TestCommitMutation_Upload_NewItemID_SamePath",
				"TestCommit_BaselineUpdate",
				"TestCommit_DeleteLikeActionsRemoveBaseline",
				"TestCommit_DeltaTokenRoundTrip",
				"TestCommit_Download",
				"TestCommit_FolderCreate",
				"TestCommit_Move",
				"TestCommit_RefreshesCache",
				"TestCommit_Upload",
				"TestFault_CommitMutationFailureLeavesCacheAndDatabaseAgreeing",
				"TestFault_FolderMoveCacheReloadFailureCommitsNothing",
				"TestLoad_NullableFields",
				"TestUpsertBaselineRowTx_RoundTripsEveryColumn",
			},
			now: []string{
				"sync.TestByItem_ADecisionThatCannotBeMadeEndsTheRun",
				"syncstore.TestStoreByItem_AnItemReadsBackAsItWasSaved",
				"syncstore.TestStoreByItem_AFailedCommitLeavesTheCacheAndTheDatabaseAgreeing",
				"syncstore.TestStoreByItem_APartOfTheDriveDecidesAsTheWholeDoes",
				"syncstore.TestStoreByItem_WhatGoesUpAgainAndWhatDoesNot",
				"syncdecide.TestDecide_Rules",
				"sync.TestCrashRecovery_EveryCrashPointConverges",
				"sync.TestCrashRecovery_ConflictCopyWhoseUploadWasCutAfterTheCreate",
				"sync.TestRunOnce_AConflictCopyIsNoRenameWhenTheDownloadAfterItFails",
				"sync.TestByItem_SyncHistoriesEndAsPromisedOrByAListedChoice",
			},
		},
		{
			why: "a baseline row of an older version learns its identity from a scan; by item the look does",
			tests: []string{
				"TestReplaceLocalState_BackfillsBaselineIdentityForUnchangedItems",
			},
			now: []string{
				"sync.TestRunOnce_LegacyFolderBaselineGainsIdentityAndMovesAsOne",
				"syncdecide.TestRecognize_AFileElsewhereIsProven",
			},
		},
		{
			why: "two rows that pass through one path in a window are parked; by item a path is made of names, so nothing is parked",
			tests: []string{
				"TestCommitObservation_UnplacedChildOfAParkedFolderFollowsTheFolder",
				"TestRequireNoParkedRemoteRows_FailsTheWindow",
			},
			now: []string{
				"syncstore.TestStoreByItem_AWindowAppliesInAnyOrder",
				"syncstore.TestCommitObservation_WindowResultIsOrderIndependent",
			},
		},
		{
			why: "no two rows of remote_state have one path; by item two items may have one place, and the second is named apart",
			tests: []string{
				"TestConsolidatedSchema_RemoteStateActivePathUnique",
			},
			now: []string{
				"syncstore.TestStoreByItem_AnItemReadsBackAsItWasSaved",
				"syncstore.TestCommitObservation_RemoteTwinAcrossBatchesKeepsTheBaselinedHolder",
				"syncstore.TestStoreByItem_WhatSyncLeavesAloneKeepsItsName",
			},
		},
	}
}

// storeByItemInTests reports whether the test called name has a store by item
// from newTestStore.
func storeByItemInTests(name string) bool {
	test, _, _ := strings.Cut(name, "/")

	return os.Getenv("ONEDRIVE_GO_TEST_BY_ITEM") != "" &&
		!slices.ContainsFunc(testsOfThePathStore(), func(group pathStoreTests) bool { return slices.Contains(group.tests, test) })
}

// Every promise of a test that goes has a test that stays.
func TestTestsOfThePathStore_NameWhatTakesTheirPlace(t *testing.T) {
	t.Parallel()

	gone := map[string][]string{}
	for _, group := range testsOfThePathStore() {
		assert.NotEmpty(t, group.why)
		for _, name := range group.tests {
			gone[name] = group.now
		}
	}
	synctest.AssertPromisesKept(t, "syncstore", gone)
}
