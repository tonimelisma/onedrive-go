package syncstore

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// pathStoreTests are tests of a part that only the store by path has: they
// are deleted together with it.
type pathStoreTests struct {
	why string
	// tests are the tests, with the requirements each one's tag names.
	tests map[string]string
	// now are the tests that prove those on a store by item, each as
	// package.Test.
	now []string
}

//nolint:funlen // one entry per test
func testsOfThePathStore() []pathStoreTests {
	return []pathStoreTests{
		{
			why: "the comparison of the three sides by path is a query; by item Recognize and Decide make it",
			tests: map[string]string{
				"TestQueryComparisonState_SideTypesCarryPresenceAndItemType":                        "R-6.2.16",
				"TestQueryReconciliationState_BaselineAbsentFromBothRemovesBaseline":                "R-2.1.3, R-2.1.4",
				"TestQueryReconciliationState_BirthTimeAtTheSamePath":                               "R-2.17.1, R-2.2.6",
				"TestQueryReconciliationState_EditedFileMovePairsOnlyOnABirthTimeBothRowsKnow":      "R-2.17.1",
				"TestQueryReconciliationState_FileDecisionMatrix":                                   "R-2.1.3, R-2.1.4",
				"TestQueryReconciliationState_FolderDecisionMatrix":                                 "R-2.1.3, R-2.1.4, R-2.17.2",
				"TestQueryReconciliationState_FolderMetadataChurnIsNoop":                            "R-2.1.3, R-2.1.4",
				"TestQueryReconciliationState_IdentityChangeAtSamePathIsNotAnEdit":                  "R-2.2.6",
				"TestQueryReconciliationState_LocalEditEqualToUnchangedRemoteIsABaselineUpdate":     "R-2.2.1, R-2.2.3",
				"TestQueryReconciliationState_LocalFileMoveIdentityWithoutContentIsNotAMove":        "R-2.17.1",
				"TestQueryReconciliationState_LocalFileMoveRequiresContentCorroboration":            "R-2.17.1",
				"TestQueryReconciliationState_LocalFolderMoveUsesFilesystemIdentity":                "R-2.1.3, R-2.1.4",
				"TestQueryReconciliationState_LocalMovePairingComparesBirthTimes":                   "R-2.17.1",
				"TestQueryReconciliationState_LocallyDeletedFolderReplacedOnlineIsRecreatedLocally": "R-2.10.49, R-6.2.1",
				"TestQueryReconciliationState_MissingRemoteHashIsUnknownNotChanged":                 "R-2.2.7",
				"TestQueryReconciliationState_MovePairingRequiresTheSourceToBeVacated":              "R-2.17.8",
			},
			now: []string{
				"syncdecide.TestDecide_WrittenCases",
				"syncdecide.TestDecide_Rules",
				"syncdecide.TestModel_RandomHistories",
				"syncdecide.TestRecognize_AFileElsewhereIsProven",
				"syncdecide.TestDecide_AHashOneSideLacksIsNoEdit",
				"sync.TestRunOnce_FolderRecreatedOnlineRebindsAndUploadsIntoTheNewItem",
				"sync.TestByItem_ADecisionThatCannotBeMadeEndsTheRun",
			},
		},
		{
			why: "the planner is given the sides with what a folder gone from one hides left out; by item the look reads the sides as they are",
			tests: map[string]string{
				"TestReadPlanningSnapshot_ReadsEveryFactInOneTransaction":                                   "R-2.1.3, R-2.17.2, R-6.6.15",
				"TestReadPlanningSnapshot_ReturnsThePlannerVisibleCurrentTruth":                             "R-2.1.3, R-2.4.1",
				"TestReplacePlannerVisibleStateTx_HidesALocalMovesOldNameOnlyWithoutABaselineRow":           "R-2.12.9",
				"TestReplacePlannerVisibleStateTx_PruneMatchesCorrelatedScan":                               "R-2.1.3, R-2.4.1",
				"TestReplacePlannerVisibleStateTx_PrunesLocalDescendantsWhenBaselineFolderMissingLocally":   "R-2.1.3, R-2.4.1",
				"TestReplacePlannerVisibleStateTx_PrunesRemoteDescendantsWhenBaselineFolderMissingRemotely": "R-2.1.3, R-2.4.1",
			},
			now: []string{
				"syncdecide.TestDecide_Rules",
				"syncdecide.TestRecognize_LeftAlone",
				"syncdecide.TestRecognize_BegunSteps",
				"sync.TestFilterLifecycle_LocalSnapshotRefreshAndRemoteRawReprojection",
				"syncstore.TestStoreByItem_APartOfTheDriveDecidesAsTheWholeDoes",
				"sync.TestRunOnce_StoreTransactionsCountOnTheRunContextCollector",
			},
		},
		{
			why: "a create is a row of pending_creates by path; by item it is a note on the item (NoteStep)",
			tests: map[string]string{
				"TestCommitObservation_AFolderDeletedAtThePathKeepsTheIntent":                 "R-5.6.15",
				"TestCommitObservation_AdoptedHashlessPlaceholderWithMovedETagIsNotAConflict": "R-5.6.15",
				"TestCommitObservation_AdoptedPlaceholderOfUnknownSizeIsNotFollowed":          "R-5.6.15, R-2.4.16",
				"TestCommitObservation_IntentClaimsTheEmptyFileACrashLeftUnrecorded":          "R-5.6.15",
				"TestCommitObservation_IntentDoesNotClaimAFileTheBaselineHolds":               "R-5.6.15",
				"TestCommitObservation_IntentDoesNotClaimContentOrOutliveItsTTL":              "R-5.6.15",
				"TestCommitObservation_OwnPlaceholderIsAdoptedAsEmptySyncedContent":           "R-5.6.15",
				"TestCommitObservation_PendingCreateIsDroppedOnceTheItemChanges":              "R-5.6.15",
				"TestCommitObservation_PlaceholderDoesNotDisplaceALiveBaselineItem":           "R-5.6.15",
				"TestCommitObservation_PlaceholderReplacesTheBaselineOfAnItemMovedAway":       "R-5.6.15",
				"TestCommitObservation_PlaceholderReplacesTheBaselineOfAnItemOneDriveDeleted": "R-5.6.15",
				"TestCommitObservation_PlaceholderStateSeenAfterTheCommitIsNotARemoteChange":  "R-5.6.15",
				"TestCommitObservation_PlaceholderWhoseETagMovedWithoutContentIsStillAdopted": "R-5.6.15",
				"TestReadUnfinishedCreates": "R-2.4.24",
			},
			now: []string{
				"syncdecide.TestRecognize_BegunSteps",
				"syncdecide.TestRecognize_ACreateThatIsNotThereMayStillCome",
				"sync.TestCrashRecovery_EveryCrashPointConverges",
				"sync.TestRunOnce_InterruptedCreateFinishesIntoItsOwnPlaceholder",
				"sync.TestRunOnce_EmptyItemACrashLeftUnrecordedIsFinishedNotConflicted",
				"syncstore.TestUnfinishedCreates_AreThoseWhoseItemOneDriveNamed",
			},
		},
		{
			why: "an outcome is written by path (CommitMutation); by item a step is recorded on its item (CommitStep), and a folder that moves is one row",
			tests: map[string]string{
				"TestCommitMutation_AConflictCopyEndsTheRowOfTheFileItWas":       "R-2.3.5, R-2.17.1",
				"TestCommitMutation_DeleteOfAnUnsyncedEntryRecordsNothing":       "R-2.17.13",
				"TestCommitMutation_FolderMoveOntoAFolderRowAlreadyAtTheNewPath": "R-2.17.6",
				"TestCommitMutation_FolderMoveOntoARowAlreadyAtTheNewPath":       "R-2.17.6",
				"TestCommitMutation_FolderMoveRepathsSubtree":                    "R-2.17.2",
				"TestCommitMutation_LocalMoveCarriesRowsMadeBelowItsSource":      "R-2.17.6",
				"TestCommitMutation_PersistsSideAwareFileMetadata":               "R-6.7.17",
				"TestCommitMutation_PersistsZeroByteSizeAsKnownZero":             "R-6.7.17",
				"TestCommitMutation_UnknownActionChangesNeitherDatabaseNorCache": "R-2.2, R-6.5.2",
				"TestCommitMutation_Upload_NewItemID_SamePath":                   "R-2.2",
				"TestCommit_BaselineUpdate":                                      "R-2.2",
				"TestCommit_DeleteLikeActionsRemoveBaseline":                     "R-6.5.2, R-2.2",
				"TestCommit_DeltaTokenRoundTrip":                                 "R-2.2",
				"TestCommit_Download":                                            "R-2.2, R-6.5.2",
				"TestCommit_FolderCreate":                                        "R-2.2",
				"TestCommit_Move":                                                "R-2.2",
				"TestCommit_RefreshesCache":                                      "R-2.2",
				"TestCommit_Upload":                                              "R-2.2, R-6.5.2",
				"TestFault_CommitMutationFailureLeavesCacheAndDatabaseAgreeing":  "R-6.5.1, R-6.5.2",
				"TestFault_FolderMoveCacheReloadFailureCommitsNothing":           "R-6.5.1, R-6.5.2",
				"TestLoad_NullableFields":                                        "R-2.2",
				"TestUpsertBaselineRowTx_RoundTripsEveryColumn":                  "R-2.5.2",
			},
			now: []string{
				"syncstore.TestStoreByItem_AnItemReadsBackAsItWasSaved",
				"syncstore.TestStoreByItem_AFailedCommitLeavesTheCacheAndTheDatabaseAgreeing",
				"syncstore.TestStoreByItem_APartOfTheDriveDecidesAsTheWholeDoes",
				"syncstore.TestStoreByItem_WhatGoesUpAgainAndWhatDoesNot",
				"syncdecide.TestDecide_Rules",
				"sync.TestCrashRecovery_EveryCrashPointConverges",
				"sync.TestByItem_SyncHistoriesEndAsPromisedOrByAListedChoice",
			},
		},
		{
			why: "a baseline row of an older version learns its identity from a scan; by item the look does",
			tests: map[string]string{
				"TestReplaceLocalState_BackfillsBaselineIdentityForUnchangedItems": "R-2.17.1",
			},
			now: []string{
				"sync.TestRunOnce_LegacyFolderBaselineGainsIdentityAndMovesAsOne",
				"syncdecide.TestRecognize_AFileElsewhereIsProven",
			},
		},
		{
			why: "two rows that pass through one path in a window are parked; by item a path is made of names, so nothing is parked",
			tests: map[string]string{
				"TestCommitObservation_UnplacedChildOfAParkedFolderFollowsTheFolder": "R-2.12.7",
				"TestRequireNoParkedRemoteRows_FailsTheWindow":                       "R-2.12.7",
			},
			now: []string{
				"syncstore.TestStoreByItem_AWindowAppliesInAnyOrder",
				"syncstore.TestCommitObservation_WindowResultIsOrderIndependent",
			},
		},
		{
			why: "no two rows of remote_state have one path; by item two items may have one place, and the second is named apart",
			tests: map[string]string{
				"TestConsolidatedSchema_RemoteStateActivePathUnique": "R-2.2",
			},
			now: []string{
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
		!slices.ContainsFunc(testsOfThePathStore(), func(group pathStoreTests) bool { return group.tests[test] != "" })
}

// Every promise of a test that goes has a test that stays.
func TestTestsOfThePathStore_NameWhatTakesTheirPlace(t *testing.T) {
	t.Parallel()

	for _, group := range testsOfThePathStore() {
		assert.NotEmpty(t, group.tests, group.why)
		assert.NotEmpty(t, group.now, group.why)
		for name, proved := range group.tests {
			assert.NotEmpty(t, proved, name)
			assert.NotContains(t, group.now, "syncstore."+name)
		}
	}
}
