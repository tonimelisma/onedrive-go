package syncplan

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
)

// provenByItem says where a sync that knows items by identity proves what
// tests of this planner promise. The tests go with the planner; what they
// promise stays.
type provenByItem struct {
	tests []string
	// now are the tests that prove it, as package.Test, with /case when one
	// case of the test does.
	now []string
	// why says what the tests here assert of the planner alone, when that is
	// more than the end they come to.
	why string
}

const (
	histories = "syncdecide.TestHistories_EndAsPromisedOrByAListedChoice"
	random    = "syncdecide.TestModel_RandomHistories"
	shapes    = "syncdecide.TestDecide_StepsThatDependOnEachOther"
	onePath   = "syncdecide.TestDecide_EveryStateOfOnePath"
	oneFile   = "syncdecide.TestDecide_EveryMoveAndEditOfOneFile"
	unread    = "syncdecide.TestRecognize_WhatASideCannotReadIsNotTouched"
	issues    = "sync.TestObserveAndCommitRemoteTruth_RemoteReadDeniedPersistsObservationFindings"
)

// plannerPromises has every test of this package but those a sync history
// was made from: the histories are played by item too.
//
//nolint:funlen // one table of data
func plannerPromises() []provenByItem {
	return []provenByItem{
		{
			tests: []string{
				"TestReconcileMatrix_Golden",
				"TestPlannerPlanCurrentState_BuildsActionsFromSQLiteReconciliation",
				"TestPlannerPlanCurrentState_ExpandsEditEditConflictIntoConcreteActions",
				"TestPlannerPlanCurrentState_ExpandsCreateCreateConflictIntoConcreteActions",
				"TestPlannerPlanCurrentState_BothParentSidesDeletedCleansUpDescendantsThroughSQLite",
				"TestPlannerPlanCurrentState_LocalAbsenceDeletesRemoteOnlyWithBaseline",
				"TestDecide_EveryValidStateHasTheTableProperties",
			},
			now: []string{
				onePath, oneFile, issues,
				"syncdecide.TestCheck_RefusesABrokenDecision", "sync.TestByItem_ADecisionThatCannotBeMadeEndsTheRun",
			},
			why: "a golden plan and a table of states by path; the ends are what they promise",
		},
		{
			tests: []string{
				"TestPlanCurrentState_HashlessSameSizeIsNotTreatedAsEqual",
				"TestPlanCurrentState_HashOnOneSideOnlyIsNotTreatedAsEqual",
				"TestPlanCurrentState_MatchingHashesStillCompareEqual",
				"TestPlanCurrentState_HashlessZeroByteBothSidesIsEqual",
				"TestPlanCurrentState_HashlessNonEmptyCreateIsStillAConflict",
			},
			now: []string{"syncdecide.TestDecide_EqualContentIsProven"},
		},
		{
			tests: []string{
				"TestPlannerPlanCurrentState_LocalReadDeniedDoesNotDeleteRemoteData",
				"TestPlannerPlanCurrentState_RemoteReadBoundaryDoesNotDeleteLocalData",
				"TestPlannerPlanCurrentState_LocalReadBoundaryBlocksRemoteDeletesForDescendants",
				"TestPlannerPlanCurrentState_RemoteReadBoundaryBlocksLocalDeletesForDescendants",
				"TestPlannerPlanCurrentState_LocalReadBoundarySuppressesRemoteOnlySubtreeActions",
				"TestPlannerPlanCurrentState_RemoteReadBoundarySuppressesLocalOnlySubtreeActions",
				"TestPlannerPlanCurrentState_NewUnreadableLocalPathProducesNoActions",
				"TestPlannerPlanCurrentState_LocalMoveSourceWithUnavailableTruthProducesNoActions",
				"TestPlannerPlanCurrentState_RemoteMoveDestinationWithUnavailableTruthProducesNoActions",
				"TestPlannerPlanCurrentState_UnavailableTruthNeverDeletesData",
			},
			now: []string{unread, issues, "syncdecide.TestRecognize_LeftAlone", "syncdecide.TestRecognize_UnreadIsNotGone", "syncdecide.TestWork_AMoveWaitsForANameThatIsLeftAlone"},
		},
		{
			tests: []string{
				"TestPlannerPlanCurrentState_LocalFolderMoveByIdentityPlansSingleRemoteMove",
				"TestPlannerPlanCurrentState_IdentityMatchedEditedFileIsDeleteAndCreate",
				"TestPlannerPlanCurrentState_UnhashedMoveCarriesDestinationTruthAndReuploads",
				"TestPlannerPlanCurrentState_LocalMoveComposesWithTheRemoteEdit",
				"TestPlannerPlanCurrentState_RemoteMoveCarriesSourceBaseline",
				"TestPlannerPlanCurrentState_UnpairedLocalFolderMoveDeletesSourceAfterChildMoves",
			},
			now: []string{
				oneFile, shapes, "syncdecide.TestRecognize_AFileElsewhereIsProven",
				"syncdecide.TestDecide_AHashOneSideLacksIsNoEdit",
				"sync.TestRunOnce_LocalFolderMoveBecomesOneRemoteMoveWithoutResurrectingSource",
				"sync.TestRunOnce_LocalRenameAndRemoteEditComposeInOnePass",
				"sync.TestRunOnce_RemoteRenameAppliedLocallyDoesNotReupload",
				"sync.TestRunOnce_Bidirectional_FullRun", "syncdecide.TestWork_OneWay",
			},
		},
		{
			tests: []string{
				"TestPlannerPlanCurrentState_EditDeleteRecreateUploadClearsItemID",
				"TestPlannerPlanCurrentState_RemoteParentDeletePlansDescendantLocalDeleteThroughSQLite",
				"TestPlannerPlanCurrentState_RemoteParentDeleteRecreatesParentForEditedLocalChild",
				"TestPlannerPlanCurrentState_DownloadOnlyKeepsParentDeleteWhenEditedChildUploadDeferred",
				"TestPlannerPlanCurrentState_UploadOnlyPreservesRemoteParentForAdmittedEditedChildUpload",
				"TestPlannerPlanCurrentState_LocalParentDeleteCreatesParentForChangedRemoteChild",
				"TestPlannerPlanCurrentState_UploadOnlyDefersRemoteWinnerDownloadWithoutConflictCopy",
				"TestPlannerPlanCurrentState_LocalFolderDeletePropagatesAfterChildDeletes",
				"TestPlannerPlanCurrentState_LocalFolderDeleteKeepsFolderForNewRemoteChild",
			},
			now: []string{
				onePath, issues, "syncdecide.TestWork_OneWayInAFolderDeletedOnOneDrive", "syncdecide.TestWork_OneWay",
				shapes + "/a deleted folder that got a file on the other side",
				shapes + "/an edited file in a folder the other side deleted",
				"sync.TestRunOnce_LocalFolderDeleteDeletesRemoteFolder",
				"sync.TestRunOnce_DownloadOnly_DefersEditDeleteRecreateUpload",
			},
			why: "a folder that got something new comes back without its old files (choice 4 of the redesign)",
		},
		{
			tests: []string{"TestPlannerPlanCurrentState_UsesRemoteRowDriveOwnershipForDownloadActions"},
			now:   []string{"sync.TestRunOnce_Bidirectional_FullRun", "syncdecide.TestWork_OneWay", "sync.TestRunOnce_MountRootUsesScopedDeltaAndToken"},
			why:   "an engine syncs one drive, whose ID it gives every step",
		},
		{
			tests: []string{
				"TestPlannerPlanCurrentState_LocalFileReplacedByFolderReplacesRemoteItem",
				"TestPlannerPlanCurrentState_LocalFolderReplacedByFileReplacesRemoteItem",
				"TestPlannerPlanCurrentState_RemoteFileReplacedByFolderReplacesLocalItem",
				"TestPlannerPlanCurrentState_RemoteFolderReplacedByFileReplacesLocalItem",
			},
			now: []string{onePath, "sync.TestRunOnce_LocalFileReplacedByFolderConverges"},
		},
		{
			tests: []string{
				"TestPlannerPlanCurrentState_CaseOnlyRenameWithEditUploadsAfterOldNameIsDeleted",
				"TestPlannerPlanCurrentState_AnEntryMadeAgainUnderItsOneDriveNameIsTheItemRenamed",
				"TestBuildDependencies_CaseVariantMovesDoNotWaitOnEachOther",
				"TestBuildDependencies_OfTwoContentEdgesThatCloseACycleOnlyTogetherTheFirstIsKept",
			},
			now: []string{
				shapes + "/a file respelled and edited, nothing proving a move",
				shapes + "/two files trade names in capitals",
				shapes + "/two files trade names in capitals, nothing proving a move",
				"sync.TestRunOnce_FolderMadeAgainHereInAnotherCaseIsRenamedOnOneDrive",
			},
		},
		{
			tests: []string{"TestLeaveOutNewLocalItems_KeepsTheNewFoldersAnAdmittedMoveNeeds"},
			now: []string{
				"sync.TestRunOnce_FinalDrainMovesASyncedFileIntoANewFolderAndReleasesBoth",
				"sync.TestRunOnce_FinalDrainCreatesNothingNewLocally",
			},
		},
		{
			tests: []string{
				"TestPlannerActionTypeDecisions_PanicOnATypeOutsideTheEnum",
				"TestDecideComparisons_GoDecidesEveryRowOfOneRead",
				"TestDecide_ARootOnlyOneSideHoldsIsUnclassified",
				"TestPlannerKinds_EveryMemberHasItsOwnName",
				"TestPlanCurrentState_UnclassifiedRowFailsEvenWhereTruthIsUnavailable",
				"TestPlanCurrentState_UnclassifiedComparisonRowFailsThePlan",
				"TestPlanCurrentState_FolderTransferFailsThePlan",
				"TestPlanCurrentState_UnlistedActionTypeFailsThePlan",
				"TestBuildActionsForReconciliation_RefusesFolderTransfers",
			},
			now: []string{
				"syncdecide.TestCheck_RefusesABrokenDecision", "sync.TestByItem_ADecisionThatCannotBeMadeEndsTheRun",
				"sync.TestRunOnce_FolderDeletedAndRestoredLocallyTransfersNothing",
			},
			why: "no table and no kinds of rows are left to be incomplete; the decision is checked before it is saved",
		},
		{
			tests: []string{
				"TestBuildDependencies_ADownloadOverASyncedFileWaitsForTheDownloadOfItsItem",
				"TestPlanBuiltActions_ARemovalOfContentTheOtherSideMovedWaitsForItsCreate",
				"TestBuildDependencies_ADeleteWaitsForTheCreateThatWritesItsContent",
				"TestBuildDependencies_ADeleteDoesNotWaitForACreateThatWaitsForIt",
				"TestBuildDependencies_AReusedInodeWithOtherContentCarriesNothing",
				"TestBuildDependencies_WhatTakesARowWaitsForTheItemsMove",
				"TestCarriedPath_FollowsTheMovesThatCarryTheDeletedEntry",
			},
			now: []string{
				"syncdecide.TestWork_ADeleteWaitsForAContentThatIsRefused", "syncdecide.TestWork_ADeleteWaitsForEqualContent",
				"syncdecide.TestWork_AFileOverASyncedOneWaitsForItsContent",
				"syncdecide.TestDecide_Rules/recognize: a reused file number with other content is another file",
				"sync.TestRunOnce_DeletedFileAndNewFileWithReusedInodeAreNotAMove",
			},
		},
		{
			tests: []string{"TestAsidePath_ParksAboveTheDeletedFoldersUnderAFreeName", "TestComposeMoves_ParkingNameFitsTheNameLimit"},
			now:   []string{"syncdecide.TestWork_LongNamesFit", "syncdecide.TestWork_ATemporaryNameIsFree"},
		},
		{
			tests: []string{
				"TestDeleteSafetyHold_FolderDeletesCountTowardThreshold",
				"TestDeleteSafetyHold_RecentUnconfirmedDeletesCountTowardTheThreshold",
			},
			now: []string{"syncdecide.TestDecide_WhatCountsTowardTheHold"},
		},
		{
			tests: []string{"TestDeleteSafetyHold_DeletesOfAMissingMountPointAreHeldWhateverTheirNumber"},
			now:   []string{"syncdecide.TestDecide_AMountPointIsMissingWithItsFolderAlone", "syncdecide.TestDecide_AMissingMountPointHoldsWhatWasInIt"},
		},
		{
			tests: []string{"TestDeleteSafetyHold_LostAndFoundDoesNotMakeASideNonEmpty"},
			now:   []string{"syncdecide.TestDecide_AVanishedSide"},
		},
		{
			tests: []string{"TestDeleteSafetyHold_DependentOfHeldDeleteIsHeldToo"},
			now:   []string{"sync.TestRunOnce_WhatNeedsAHeldDeleteWaits"},
		},
		{
			tests: []string{
				"TestDeleteSafetyHold_ConfirmReleasesExactlyTheHeldSet",
				"TestDeleteSafetyHold_HeldRowWithoutItemIDDoesNotApproveAKnownItem",
				"TestDeleteSafetyHold_ConfirmedDeletesAreMarkedForTheLedger",
			},
			now: []string{
				"syncdecide.TestDecide_AConfirmationCoversWhatWasHeld", "sync.TestByItem_ConfirmedDeletesDoNotCountAgainstTheNext",
				"sync.TestRunOnce_ConfirmDeletesKeepsDeletesThatAppearedAfterTheUserLooked",
			},
		},
		{
			tests: []string{
				"TestPlannerLogsHowManyPathsGotEachDecision", "TestPlannerLogsWhyAPathGotNoAction",
				"TestPlannerBoundsTheActionsItLogs", "TestRemovedFromNamesWhatAStepTookOut",
				"TestPlanBuiltActions_AHeldDeleteLogsTheItemItWaitsFor", "TestPlanBuiltActions_AHeldRebasedCreateLogsTheFolderItWaitsFor",
			},
			now: []string{
				"sync.TestEngineLog_SaysWhyAnItemIsLeft", "sync.TestEngineLog_FollowsEachActionFromThePlanToItsResult",
				"sync.TestEngineLog_NamesEachHeldDeleteAtDebug", "syncdecide.TestWork_ARefusedStep", random,
			},
		},
		{
			tests: []string{
				"TestPlannerModel_RandomTriplesConverge", "TestPlannerExhaustive_ShortHistoriesOnBothSidesKeepContentAndConverge",
				"TestPMState_ACreateOnOneDriveGoesIntoTheParentsItem", "TestPMWrittenStillHeld_FollowsContentThroughMoves",
				"TestRegisterExCachingDriver_ParallelCallsRegisterItOnce", "TestPlannerModelRun_FailureContextCarriesNoSecondRerunHint",
				"TestLogSeedReplayOnFailure_ThePlannerFamilyReplaysInThisPackage",
			},
			now: []string{random, "syncdecide.TestLogSeedReplayOnFailure_TheDecisionsFamilyReplaysInThisPackage"},
			why: "five of them test the tools of the planner's own model",
		},
		{
			tests: []string{
				"TestBuildDependencies_MatchesScanningOracle", "TestBuildDependencies_OracleDetectsAMissingEdge",
				"TestPathAncestors_InvertsHasPrefix", "TestIsolateDependencyCycles_KeepsUnrelatedWork",
				"TestUnderMoveDestination_AMoveOnTheOtherSideIsNotBelowIt",
			},
			now: []string{random, shapes, "syncdecide.TestWork_ARefusedStep"},
			why: "the graph of dependencies goes: each step is weighed when what it waited for is done, and the model checks after every step",
		},
		{
			tests: []string{
				"TestComposeMoves_RotationParksOneItemAndMovesTheRest", "TestComposeMoves_DestinationFreeUnderNameFolding",
				"TestComposeMoves_AFileWhoseTargetIsInAMovingFolderLandsInsideItFirst",
				"TestComposeMoves_FolderAMoveLandsInIsNotParkedToBreakASwap",
			},
			now: []string{
				"syncdecide.TestDecide_Rules/steps: a ring of three", shapes + "/a respelling here of a name two files trade there",
				shapes + "/two files trade names in a folder that moves on", shapes + "/one of two that traded names leaves the folder that moves on",
				shapes + "/into a new folder of the name one of two that trade names has", "sync.TestRunOnce_LocalRenameWhileOneDriveSwapsItConverges",
			},
		},
		{
			tests: []string{
				"TestComposeMoves_OneSidedRenamesMoveTheOtherSide", "TestComposeMoves_SameRenameOnBothSidesOnlyRekeysTheBaseline",
				"TestComposeMoves_DivergentRenameKeepsTheOneDriveName", "TestComposeMoves_LocalMoveIntoRemotelyRenamedFolder",
				"TestComposeMoves_DescendantRenameInsideRenamedFolder", "TestComposeMoves_OccupiedDestinationDefers",
				"TestBuildDependencies_NestedMoveEdges", "TestBuildDependencies_ChildrenLeaveFirstUnlessTheyMoveIntoTheRecreatedSource",
			},
			now: []string{
				oneFile, shapes + "/a file moved here into a folder renamed there",
				shapes + "/a renamed folder, one file out of it, one renamed in it, one deleted, one new",
				"syncdecide.TestWork_AMoveWaitsForANameThatIsLeftAlone", "sync.TestRunOnce_LocalFolderRenameWithChildRenameConvergesInOnePass",
			},
		},
		{
			tests: []string{
				"TestComposeMoves_CrossMoveCycleKeepsTheRemoteMove", "TestComposeMoves_RemoteHierarchyInversionOrdersLocalMoves",
				"TestComposeMoves_AFolderInsideTheNewFolderAtItsPathMovesItAsideFirst",
				"TestBuildDependencies_AMoveLandingInNothingADestinationHoldsRunsFirst",
				"TestBuildDependencies_ARemoteMoveIntoTheFolderARotationCarriesRunsFirst",
				"TestBuildDependencies_ALocalMoveFromBelowAnotherLocalMovesDestinationRunsFirst",
				"TestComposeMoves_AFolderLandingOnANewFolderHereMergesWithItOnlyWhenItsCopyIsEmpty",
			},
			now: []string{
				histories + "/folders rotated through nesting with a file moved inside, here",
				histories + "/two folders moved into each other, one on each side, a new folder with a file here at the old path",
				shapes + "/two folders into each other, one through a new folder at the other's name",
				shapes + "/a file out of a folder that leaves, another onto the folder's name",
				"sync.TestRunOnce_CrossMoveCycleKeepsBothTreesWithoutNesting", "sync.TestRunOnce_RemoteHierarchyInversionConverges",
				"sync.TestRunOnce_AFolderWhoseMoveHereIsUndoneMergesWithANewFolderAtItsPlace",
			},
		},
		{
			tests: []string{
				"TestComposedDisplacement_EntryAtTheDestination", "TestComposeMoves_MoveOntoANewFileAtTheFreedNameKeepsItAsAConflictCopy",
				"TestBuildDependencies_ALocalMoveOntoAFolderDeletedHereWaitsForItsDelete",
				"TestMovedOntoAnotherItemsPath_NeedsTheIdentityAndTheSyncedContent",
			},
			now: []string{
				shapes + "/onto the name of a file that left it here for a new one",
				histories + "/a folder replaced by a file moved onto its path, on OneDrive",
				"sync.TestRunOnce_RemoteMoveOverExistingFileReplacesWithoutResurrecting",
				"sync.TestRunOnce_RemoteMoveOverLocallyEditedFileKeepsTheEdit",
				"sync.TestRunOnce_ReplacingMoveFindingANewFileAtTheFreedNameStillMoves",
				"sync.TestRunOnce_LocalFolderDeleteKeepsASyncedItemMovedIntoTheFolderOnOneDrive",
				"sync.TestRunOnce_AFileRenamedHereOntoAFileDeletedHereWhileOneDriveRespelledIt",
			},
		},
		{
			tests: []string{
				"TestComposeMoves_FrozenItemsAndTheirSubtreesDoNotMove", "TestDropReconciliationOfComposedMoves_HeldMoveKeepsItsBaselineRow",
				"TestPlanBuiltActions_ADeleteAboveAMoveHeldForTheNextPassWaitsWithIt",
				"TestWithholdDeletesInsideFolderMoveCycles_HoldsTheDeleteThatClosesTheCycle",
			},
			now: []string{
				unread, "syncdecide.TestWork_ARefusedStep", random,
				histories + "/a file moved out of a subfolder into the remade folder, the subfolder removed, on OneDrive",
				"sync.TestRunOnce_AFolderDeletedHereStaysOnOneDriveWhileAMoveOutOfItWaits",
				"sync.TestRunOnce_AFolderDeletedOnOneDriveStaysHereWhileAMoveOutOfItWaits",
			},
			why: "no work is held for a next pass: it waits for its step in the run",
		},
		{
			tests: []string{
				"TestComposeMoves_EntryMovedIntoTheFolderRecreatedAtAMovedFoldersPath",
				"TestComposeMoves_SubfolderMovedToThePathItsMovedParentLeftWaitsForTheParent",
				"TestComposeMoves_EntryBelowAFolderOnOneSideOnlyKeepsItsSource",
				"TestComposeMoves_FolderMovedIntoItsOwnFormerChildMovesAsideFirst",
				"TestComposeMoves_EntryBelowARelocatedSubfolderWaitsForTheNextPass",
				"TestBuildDependencies_MovesThroughAFolderRecreatedAtAVacatedPathHaveAnOrder",
				"TestBuildDependencies_DeleteUnderARecreatedFolderDoesNotWaitForTheCreate",
				"TestBuildDependencies_AnUpdateBelowARekeyedFolderWaitsForTheRekey",
			},
			now: []string{
				histories + "/a folder moved into its own former child, here", histories + "/a folder moved into its own former child, on OneDrive",
				histories + "/a file moved out of a renamed subfolder onto the moved folder's path, here",
				histories + "/a file moved out of a subfolder that left into the remade folder, here",
				histories + "/a file moved out of a subfolder into the remade folder, the subfolder removed, here",
				shapes + "/a folder made again at its name, a file of the old one deleted there",
				shapes + "/a folder moved alike on both sides, one in it made again there",
				"sync.TestRunOnce_MoveIntoAFolderRecreatedAtAMovedFoldersPathConverges",
				"sync.TestRunOnce_SubfolderMovedOnOneDriveToThePathItsMovedParentLeftConverges",
			},
		},
		{
			tests: []string{
				"TestPlannerPlanCurrentState_ACreateFollowsAFolderMoveCarriedOnByAnother",
				"TestComposeMoves_FileMovedOnOneDriveOutOfAFolderMadeHereWaitsForItsFolder",
				"TestComposeMoves_FileMovedBackOutOfAFolderMovedIntoAnotherFoldersPathWaits",
				"TestComposeMoves_FileMovedBackWaitsForAFolderDecidedAfterIt",
				"TestComposeMoves_FolderMovedIntoAFolderMadeWhereAnotherFolderLeftWaits",
				"TestComposeMoves_MoveIntoAFolderMadeHereWaitsWhileOneDriveKeepsAnItemAtItsPath",
				"TestComposeMoves_AnItemMovedIntoANewFolderAtItsOwnPathMovesAsideFirst",
				"TestComposeMoves_AFolderWhoseTargetLiesBelowAMoveIntoAFolderAtItsPathMovesAsideFirst",
				"TestComposeMoves_AnEntryMovedOnOneDriveIntoAFolderThatTakesItsPathMovesIntoItHereFirst",
				"TestComposeMoves_FolderMovedOntoAWaitingFilesPathWaitsOnePass",
				"TestComposeMoves_AFileLeavingAFolderMovedOnOneDriveMovesAfterIt",
				"TestBuildDependencies_MoveIntoThePathAnotherMoveVacatesWaitsForIt",
				"TestBuildDependencies_WorkUnderAFileMovesOldPathWaitsForTheMove",
				"TestBuildDependencies_MoveIntoAFolderMadeAtADeletedPathWaitsForTheDeleteAndTheCreate",
				"TestBuildDependencies_FileMovedOntoAVacatedPathFromAFolderMadeInsideIt",
				"TestBuildDependencies_FileRebasedBelowAnotherFoldersVacatedPath",
			},
			now: []string{
				shapes + "/a file onto its folder's name there and into a new folder here",
				shapes + "/a file out of a folder that moves into the folder made at another's old path",
				shapes + "/a file out of a folder that moves into a synced one at another's old path",
				shapes + "/a folder into the one made again at another's name in capitals",
				shapes + "/three folders into new ones, the last below the others at the first one's name",
				shapes + "/a file into a folder that then takes the file's old folder for its own",
				shapes + "/a folder onto the name of a file that goes into a folder made again",
				shapes + "/a file out of a renamed folder into a folder made where one left into that folder",
				shapes + "/a file into another folder and a folder at its name",
				shapes + "/a file into a folder made here in capitals at the name of one deleted there",
				histories + "/random history 6943: a create follows a folder move carried on by another",
				"sync.TestRunOnce_FileMovedBackOutOfAFolderMovedIntoAnotherFoldersPathConverges",
				"sync.TestRunOnce_MoveIntoAFolderMadeHereWaitsWhileOneDriveKeepsTheOldFolderThere",
				"sync.TestRunOnce_AnItemMovedIntoANewFolderAtItsOwnPathMovesAsideFirst",
			},
			why: "which pass a move waits for; by item every one of them ends in one sync",
		},
		{
			tests: []string{
				"TestDropCreatesOntoComposedItems_ACreateBelowAnotherItemsFolderWaits",
				"TestDropCreatesOntoComposedItems_RemoteCreateOntoAnItemAFolderMoveCarriesWaits",
			},
			now: []string{
				shapes + "/a new folder in one made again, a new file in the one that left",
				shapes + "/a file edited there that a folder replaced here in a renamed folder",
			},
		},
	}
}

var validates = regexp.MustCompile(`(?m)^Validates: (.+)$`)

// requirementsOf are the requirements each test function of the package in
// dir names, and everything its test files say.
func requirementsOf(t *testing.T, dir string) (byTest map[string][]string, text string) {
	t.Helper()

	files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	require.NoError(t, err)
	byTest = map[string][]string{}
	var all strings.Builder
	for _, name := range files {
		source, err := os.ReadFile(name) //nolint:gosec // this repository's own tests
		require.NoError(t, err)
		all.Write(source)
		file, err := parser.ParseFile(token.NewFileSet(), name, source, parser.ParseComments)
		require.NoError(t, err)
		for _, decl := range file.Decls {
			fn, isFunc := decl.(*ast.FuncDecl)
			if !isFunc || fn.Recv != nil || !strings.HasPrefix(fn.Name.Name, "Test") || fn.Name.Name == "TestMain" {
				continue
			}
			byTest[fn.Name.Name] = []string{}
			for _, tag := range validates.FindAllStringSubmatch(fn.Doc.Text(), -1) {
				byTest[fn.Name.Name] = append(byTest[fn.Name.Name], strings.Split(tag[1], ", ")...)
			}
		}
	}

	return byTest, all.String()
}

// Every test of this package is a past bug the histories hold or has its
// promise proven by item, by tests and cases that exist and that name every
// requirement it names.
func TestPlannerPromises_AreProvenByItem(t *testing.T) {
	t.Parallel()

	here, _ := requirementsOf(t, ".")
	delete(here, t.Name())
	past := map[string]bool{}
	var played strings.Builder
	for _, history := range syncfixture.SyncHistories() {
		played.WriteString(history.Name + "\n")
		for _, source := range history.Sources {
			_, test, _ := strings.Cut(source, " ")
			past[test] = true
		}
	}
	byPackage, texts := map[string]map[string][]string{}, map[string]string{}
	for name, dir := range map[string]string{"syncdecide": "../syncdecide", "sync": "../.."} {
		byPackage[name], texts[name] = requirementsOf(t, dir)
	}

	mapped := map[string]bool{}
	for _, promise := range plannerPromises() {
		proven := map[string]bool{}
		for _, now := range promise.now {
			test, scenario, _ := strings.Cut(now, "/")
			pkg, name, _ := strings.Cut(test, ".")
			requirements, found := byPackage[pkg][name]
			assert.True(t, found, "%s is a test", test)
			for _, requirement := range requirements {
				proven[requirement] = true
			}
			assert.True(t, strings.Contains(texts[pkg], scenario) || strings.Contains(played.String(), scenario+"\n"), "%s is a case", now)
		}
		for _, name := range promise.tests {
			assert.False(t, mapped[name], "%s is there once", name)
			mapped[name] = true
			requirements, found := here[name]
			assert.True(t, found, "%s is a test of this package", name)
			for _, requirement := range requirements {
				assert.True(t, proven[requirement], "%s, which %s proves, is proven by %v", requirement, name, promise.now)
			}
		}
	}
	for name := range here {
		assert.True(t, mapped[name] || past[name], "%s has its promise proven by item", name)
	}
}
