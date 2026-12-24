package syncshortcut

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Validates: R-2.4.8, R-2.4.10
func TestShortcutRootTransitionTableCoversStates(t *testing.T) {
	t.Parallel()

	states := []ShortcutRootState{
		ShortcutRootStateActive,
		ShortcutRootStateTargetUnavailable,
		ShortcutRootStateLocalRootUnavailable,
		ShortcutRootStateBlockedPath,
		ShortcutRootStateOwnFolderLeaving,
		ShortcutRootStateRenameAmbiguous,
		ShortcutRootStateAliasMutationBlocked,
		ShortcutRootStateRemovedFinalDrain,
		ShortcutRootStateRemovedReleasePending,
		ShortcutRootStateRemovedCleanupBlocked,
		ShortcutRootStateRemovedChildCleanupPending,
		ShortcutRootStateSamePathReplacementWaiting,
		ShortcutRootStateDuplicateTarget,
	}
	transitions := shortcutRootTransitionTable()
	for _, state := range states {
		_, ok := transitions[state]
		assert.Truef(t, ok, "missing transition table entry for %s", state)
	}
}

// Validates: R-2.4.8
func TestShortcutRootStatusMetadataCoversNonActiveStates(t *testing.T) {
	t.Parallel()

	cases := []struct {
		state        ShortcutRootState
		issue        shortcutRootIssueClass
		recovery     shortcutRootRecoveryClass
		protectsPath bool
	}{
		{ShortcutRootStateTargetUnavailable, shortcutRootIssueTargetUnavailable, shortcutRootRecoveryRestoreTargetOrRemoveAlias, true},
		{ShortcutRootStateLocalRootUnavailable, shortcutRootIssueLocalRootUnavailable, shortcutRootRecoveryRestoreLocalRootOrDiscard, true},
		{ShortcutRootStateBlockedPath, shortcutRootIssueBlockedPath, shortcutRootRecoveryClearBlockedPath, true},
		{ShortcutRootStateOwnFolderLeaving, shortcutRootIssueOwnFolderLeaving, shortcutRootRecoveryWaitForRetry, false},
		{ShortcutRootStateRenameAmbiguous, shortcutRootIssueRenameAmbiguous, shortcutRootRecoveryDisambiguateAliasRename, true},
		{ShortcutRootStateAliasMutationBlocked, shortcutRootIssueAliasMutationBlocked, shortcutRootRecoveryFixAliasMutation, true},
		{ShortcutRootStateRemovedFinalDrain, shortcutRootIssueRemovedFinalDrain, shortcutRootRecoveryRestoreTargetOrDiscard, true},
		{ShortcutRootStateRemovedReleasePending, shortcutRootIssueRemovedReleasePending, shortcutRootRecoveryWaitForRetry, true},
		{ShortcutRootStateRemovedCleanupBlocked, shortcutRootIssueRemovedCleanupBlocked, shortcutRootRecoveryClearBlockedPath, true},
		{ShortcutRootStateRemovedChildCleanupPending, shortcutRootIssueRemovedChildCleanupPending, shortcutRootRecoveryWaitForRetry, false},
		{ShortcutRootStateSamePathReplacementWaiting, shortcutRootIssueSamePathReplacementWaiting, shortcutRootRecoveryWaitForRetry, true},
		{ShortcutRootStateDuplicateTarget, shortcutRootIssueDuplicateTarget, shortcutRootRecoveryRemoveDuplicateAlias, true},
	}
	for _, tt := range cases {
		metadata := ShortcutRootStatus(tt.state)
		assert.Equal(t, string(tt.state), metadata.DisplayState)
		assert.Equal(t, string(tt.state), metadata.StateReason)
		assert.Equal(t, tt.issue, metadata.IssueClass)
		assert.NotEmpty(t, metadata.Issue)
		assert.NotEmpty(t, metadata.StatusLabel)
		assertShortcutStatusTextIsUserVocabulary(t, tt.state, metadata.StatusLabel, metadata.Issue, metadata.RecoveryAction)
		assert.Equal(t, tt.recovery, metadata.RecoveryClass)
		assert.True(t, metadata.AutoRetry)
		assert.Equal(t, tt.protectsPath, metadata.ProtectsPath)
		lifecycle, ok := shortcutRootLifecycleMetadataFor(tt.state)
		require.Truef(t, ok, "missing lifecycle metadata for %s", tt.state)
		assert.Equal(t, metadata, lifecycle.status)
		assert.Equal(t, metadata.ProtectsPath, lifecycle.protectsPath)
		assert.Equal(t, lifecycle.protectsPath, shortcutRootStateKeepsProtectedPaths(tt.state))
		if lifecycle.publishesCleanup {
			assert.Empty(t, lifecycle.runMode)
		}
	}
}

// Validates: R-2.4.8, R-2.4.10
func TestShortcutRootLifecycleMetadataDrivesRunnerProtectionAndCleanup(t *testing.T) {
	t.Parallel()

	cases := []struct {
		state            ShortcutRootState
		protectsPath     bool
		runMode          ShortcutChildRunMode
		publishesCleanup bool
	}{
		{ShortcutRootStateActive, true, ShortcutChildRunModeNormal, false},
		{ShortcutRootStateRemovedFinalDrain, true, ShortcutChildRunModeFinalDrain, false},
		{ShortcutRootStateSamePathReplacementWaiting, true, ShortcutChildRunModeFinalDrain, false},
		{ShortcutRootStateRemovedChildCleanupPending, false, "", true},
		{ShortcutRootStateDuplicateTarget, true, "", false},
		{ShortcutRootStateOwnFolderLeaving, false, "", false},
	}
	for _, tt := range cases {
		t.Run(string(tt.state), func(t *testing.T) {
			t.Parallel()

			metadata, ok := shortcutRootLifecycleMetadataFor(tt.state)
			require.True(t, ok)
			assert.Equal(t, tt.protectsPath, shortcutRootStateKeepsProtectedPaths(tt.state))
			assert.Equal(t, tt.runMode, shortcutChildRunModeForRoot(tt.state))
			assert.Equal(t, tt.publishesCleanup, metadata.publishesCleanup)
		})
	}
}

// Validates: R-2.4.8, R-2.4.10
func TestValidateShortcutRootTransitionAllowsKnownLifecycleEdges(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		from  ShortcutRootState
		event shortcutRootLifecycleEvent
		to    ShortcutRootState
	}{
		{"remote delete drains active", ShortcutRootStateActive, shortcutRootEventRemoteDelete, ShortcutRootStateRemovedFinalDrain},
		{"complete omission drains unavailable", ShortcutRootStateTargetUnavailable, shortcutRootEventCompleteOmission, ShortcutRootStateRemovedFinalDrain},
		{"same path replacement waits behind retiring", ShortcutRootStateRemovedFinalDrain, shortcutRootEventSamePathReplacement, ShortcutRootStateSamePathReplacementWaiting},
		{"local ambiguity blocks active", ShortcutRootStateActive, shortcutRootEventAliasRenameAmbiguous, ShortcutRootStateRenameAmbiguous},
		{"cleanup failure stays protected", ShortcutRootStateRemovedFinalDrain, shortcutRootEventProjectionCleanupFailed, ShortcutRootStateRemovedCleanupBlocked},
		{"clean drain enters release pending", ShortcutRootStateRemovedFinalDrain, shortcutRootEventChildFinalDrainClean, ShortcutRootStateRemovedReleasePending},
		{"a root that is not empty drains again", ShortcutRootStateRemovedReleasePending, shortcutRootEventProjectionNotEmpty, ShortcutRootStateRemovedFinalDrain},
		{"a blocked root that is not empty drains again", ShortcutRootStateRemovedCleanupBlocked, shortcutRootEventProjectionNotEmpty, ShortcutRootStateRemovedFinalDrain},
		{"a root that is not empty waits again", ShortcutRootStateRemovedReleasePending, shortcutRootEventProjectionNotEmpty, ShortcutRootStateSamePathReplacementWaiting},
		{"the drive's own folder is in the way", ShortcutRootStateActive, shortcutRootEventOwnFolderFound, ShortcutRootStateOwnFolderLeaving},
		{"the drive's own folder went", ShortcutRootStateOwnFolderLeaving, shortcutRootEventLocalRootReady, ShortcutRootStateActive},
		{"duplicate target blocks active", ShortcutRootStateActive, shortcutRootEventDuplicateTargetDetected, ShortcutRootStateDuplicateTarget},
		{"duplicate target resolves to active", ShortcutRootStateDuplicateTarget, shortcutRootEventDuplicateTargetResolved, ShortcutRootStateActive},
		{"duplicate target local root ready stays duplicate", ShortcutRootStateDuplicateTarget, shortcutRootEventLocalRootReady, ShortcutRootStateDuplicateTarget},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			require.NoError(t, validateShortcutRootTransition(tt.from, tt.event, tt.to))
		})
	}
}

// Validates: R-2.4.8, R-2.4.10
func TestValidateShortcutRootTransitionRejectsIllegalLifecycleEdges(t *testing.T) {
	t.Parallel()

	err := validateShortcutRootTransition(
		ShortcutRootStateRemovedFinalDrain,
		shortcutRootEventLocalRootReady,
		ShortcutRootStateActive,
	)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not allowed")
}

// Validates: R-2.4.8, R-2.4.10
func TestShortcutRootTransitionMatrixEnumeratesEveryStateAndEvent(t *testing.T) {
	t.Parallel()

	transitions := shortcutRootTransitionTable()
	for _, state := range allShortcutRootStatesForTest() {
		metadata, ok := shortcutRootLifecycleMetadataFor(state)
		require.Truef(t, ok, "missing lifecycle metadata for %s", state)
		assert.Equal(t, metadata.protectsPath, shortcutRootStateKeepsProtectedPaths(state))
		assert.Equal(t, metadata.runMode, shortcutChildRunModeForRoot(state))

		for _, event := range allShortcutRootLifecycleEventsForTest() {
			targets := transitions[state][event]
			if len(targets) == 0 {
				err := validateShortcutRootTransition(state, event, state)
				require.Errorf(t, err, "event %s from %s should not allow implicit self-transition", event, state)
				continue
			}
			for _, target := range targets {
				require.NoErrorf(t, validateShortcutRootTransition(state, event, target),
					"event %s from %s to %s", event, state, target)
			}
		}
	}
}

// Validates: R-2.4.8, R-2.4.10
func TestPlanMissingMaterializedShortcutRootChoosesAliasEffect(t *testing.T) {
	t.Parallel()

	record := ShortcutRootRecord{
		NamespaceID:       "personal:owner@example.com",
		BindingItemID:     "binding-1",
		RelativeLocalPath: "Shared/Docs",
		LocalAlias:        "Docs",
		RemoteDriveID:     driveid.New("remote-drive"),
		RemoteItemID:      "remote-root",
		RemoteIsFolder:    true,
		State:             ShortcutRootStateActive,
		ProtectedPaths:    []string{"Shared/Docs"},
	}

	deletePlan := planMissingMaterializedShortcutRoot(&record, "Shared/Docs", nil)
	assert.Equal(t, ShortcutRootLocalDeleteAlias, deletePlan.Action)
	assert.Equal(t, ShortcutAliasMutationDelete, deletePlan.Mutation.Kind)
	assert.Equal(t, "binding-1", deletePlan.Mutation.BindingItemID)

	renamePlan := planMissingMaterializedShortcutRoot(&record, "Shared/Docs", []string{"Shared/Renamed"})
	assert.Equal(t, ShortcutRootLocalRenameAlias, renamePlan.Action)
	assert.Equal(t, ShortcutAliasMutationRename, renamePlan.Mutation.Kind)
	assert.Equal(t, "Shared/Renamed", renamePlan.Mutation.RelativeLocalPath)
	assert.Equal(t, "Renamed", renamePlan.Mutation.LocalAlias)

	ambiguousPlan := planMissingMaterializedShortcutRoot(&record, "Shared/Docs", []string{"Shared/A", "Shared/B"})
	assert.Equal(t, ShortcutRootLocalKeepRecord, ambiguousPlan.Action)
	assert.Equal(t, ShortcutRootStateRenameAmbiguous, ambiguousPlan.Next.State)
	assert.ElementsMatch(t, []string{"Shared/Docs", "Shared/A", "Shared/B"}, ambiguousPlan.Next.ProtectedPaths)
}

func allShortcutRootStatesForTest() []ShortcutRootState {
	return []ShortcutRootState{
		ShortcutRootStateActive,
		ShortcutRootStateTargetUnavailable,
		ShortcutRootStateLocalRootUnavailable,
		ShortcutRootStateBlockedPath,
		ShortcutRootStateOwnFolderLeaving,
		ShortcutRootStateRenameAmbiguous,
		ShortcutRootStateAliasMutationBlocked,
		ShortcutRootStateRemovedFinalDrain,
		ShortcutRootStateRemovedReleasePending,
		ShortcutRootStateRemovedCleanupBlocked,
		ShortcutRootStateRemovedChildCleanupPending,
		ShortcutRootStateSamePathReplacementWaiting,
		ShortcutRootStateDuplicateTarget,
	}
}

func allShortcutRootLifecycleEventsForTest() []shortcutRootLifecycleEvent {
	return []shortcutRootLifecycleEvent{
		shortcutRootEventRemoteUpsert,
		shortcutRootEventRemoteDelete,
		shortcutRootEventRemoteUnavailable,
		shortcutRootEventCompleteOmission,
		shortcutRootEventSamePathReplacement,
		shortcutRootEventProtectedPathConflict,
		shortcutRootEventLocalRootReady,
		shortcutRootEventLocalPathBlocked,
		shortcutRootEventAliasMutationFailed,
		shortcutRootEventAliasRenameAmbiguous,
		shortcutRootEventChildFinalDrainClean,
		shortcutRootEventProjectionCleanupFailed,
		shortcutRootEventProjectionCleanupSucceeded,
		shortcutRootEventProjectionNotEmpty,
		shortcutRootEventDuplicateTargetDetected,
		shortcutRootEventDuplicateTargetResolved,
		shortcutRootEventLocalCopyDeleted,
	}
}

// Validates: R-2.4.8, R-2.4.10
func TestPlanMissingMaterializedShortcutRootPrefersHistoricalProjectionMove(t *testing.T) {
	t.Parallel()

	record := ShortcutRootRecord{
		NamespaceID:       "personal:owner@example.com",
		BindingItemID:     "binding-1",
		RelativeLocalPath: "Shared/Docs",
		State:             ShortcutRootStateActive,
		ProtectedPaths:    []string{"Shared/Docs", "Shared/Old"},
	}

	plan := planMissingMaterializedShortcutRoot(&record, "Shared/Docs", []string{"Shared/Old"})

	assert.Equal(t, ShortcutRootLocalMoveProjection, plan.Action)
	assert.Equal(t, "Shared/Old", plan.FromRelativePath)
	assert.Equal(t, "Shared/Docs", plan.ToRelativePath)
}

// Validates: R-2.4.8, R-2.4.10
func TestPlanMissingMaterializedShortcutRootCandidatesOwnsCandidateFailure(t *testing.T) {
	t.Parallel()

	record := ShortcutRootRecord{
		BindingItemID:     "binding-1",
		RelativeLocalPath: "Shared/Docs",
		State:             ShortcutRootStateActive,
		ProtectedPaths:    []string{"Shared/Docs"},
	}

	observation := ShortcutRootLocalObservation{
		RelativePath: "Shared/Docs",
		CandidateErr: errors.New("read alias parent denied"),
	}
	plan := PlanMissingMaterializedShortcutRootObservation(&record, &observation)

	assert.Equal(t, ShortcutRootLocalKeepRecord, plan.Action)
	assert.True(t, plan.Changed)
	assert.Equal(t, ShortcutRootStateLocalRootUnavailable, plan.Next.State)
	assert.Contains(t, plan.Next.BlockedDetail, "read alias parent denied")
}

// Validates: R-2.4.8, R-2.4.10
func TestPlanMissingAliasMutationResultsKeepSideEffectsOutOfDecision(t *testing.T) {
	t.Parallel()

	record := ShortcutRootRecord{
		BindingItemID:     "binding-1",
		RelativeLocalPath: "Shared/Docs",
		LocalAlias:        "Docs",
		State:             ShortcutRootStateActive,
		ProtectedPaths:    []string{"Shared/Docs"},
	}

	deleteFailed := PlanMissingAliasDeleteResult(&record, errors.New("delete denied"))
	assert.Equal(t, ShortcutRootLocalKeepRecord, deleteFailed.Action)
	assert.Equal(t, ShortcutRootStateAliasMutationBlocked, deleteFailed.Next.State)
	assert.Contains(t, deleteFailed.Next.BlockedDetail, "delete denied")

	deleteSucceeded := PlanMissingAliasDeleteResult(&record, nil)
	assert.Equal(t, ShortcutRootStateRemovedChildCleanupPending, deleteSucceeded.Next.State)
	assert.True(t, deleteSucceeded.Changed)

	renameFailed := PlanMissingAliasRenameResult(&record, "Shared/Renamed", ShortcutRootLocalResult{
		Err: errors.New("rename denied"),
	})
	assert.Equal(t, ShortcutRootStateAliasMutationBlocked, renameFailed.Next.State)
	assert.Contains(t, renameFailed.Next.ProtectedPaths, "Shared/Renamed")

	renameIdentityFailed := PlanMissingAliasRenameResult(&record, "Shared/Renamed", ShortcutRootLocalResult{
		IdentityErr: errors.New("identity denied"),
	})
	assert.Equal(t, ShortcutRootStateLocalRootUnavailable, renameIdentityFailed.Next.State)

	renameSucceeded := PlanMissingAliasRenameResult(&record, "Shared/Renamed", ShortcutRootLocalResult{
		Identity: &synctree.FileIdentity{Device: 11, Inode: 12},
	})
	assert.Equal(t, ShortcutRootStateActive, renameSucceeded.Next.State)
	assert.Equal(t, "Shared/Renamed", renameSucceeded.Next.RelativeLocalPath)
	require.NotNil(t, renameSucceeded.Next.LocalRootIdentity)
	assert.Equal(t, uint64(11), renameSucceeded.Next.LocalRootIdentity.Device)
}

// Validates: R-2.4.8, R-2.4.10
func TestPlanShortcutRootMaterializeResultKeepsSideEffectsOutOfDecision(t *testing.T) {
	t.Parallel()

	activeRecord := ShortcutRootRecord{
		BindingItemID:     "binding-1",
		RelativeLocalPath: "Shared/Docs",
		State:             ShortcutRootStateActive,
	}
	unavailableRecord := activeRecord
	unavailableRecord.State = ShortcutRootStateLocalRootUnavailable

	createFailed := PlanShortcutRootMaterializeResult(&activeRecord, ShortcutRootLocalResult{
		Err: synctree.ErrUnsafePath,
	})
	assert.Equal(t, ShortcutRootStateBlockedPath, createFailed.Next.State)

	identityFailed := PlanShortcutRootMaterializeResult(&unavailableRecord, ShortcutRootLocalResult{
		IdentityErr: errors.New("permission denied"),
	})
	assert.Equal(t, ShortcutRootStateLocalRootUnavailable, identityFailed.Next.State)
	assert.Contains(t, identityFailed.Next.BlockedDetail, "permission denied")

	created := PlanShortcutRootMaterializeResult(&unavailableRecord, ShortcutRootLocalResult{
		Identity: &synctree.FileIdentity{Device: 7, Inode: 8},
	})
	assert.Equal(t, ShortcutRootStateActive, created.Next.State)
	require.NotNil(t, created.Next.LocalRootIdentity)
	assert.Equal(t, uint64(7), created.Next.LocalRootIdentity.Device)
}

// Validates: R-2.4.8, R-2.4.10
func TestPlanShortcutProjectionMoveResultKeepsSideEffectsOutOfDecision(t *testing.T) {
	t.Parallel()

	activeRecord := ShortcutRootRecord{
		BindingItemID:     "binding-1",
		RelativeLocalPath: "Shared/Docs",
		State:             ShortcutRootStateActive,
	}
	unavailableRecord := activeRecord
	unavailableRecord.State = ShortcutRootStateLocalRootUnavailable

	moveFailed := PlanShortcutProjectionMoveResult(&activeRecord, ShortcutRootLocalResult{
		Err: errors.New("target exists"),
	})
	assert.Equal(t, ShortcutRootStateBlockedPath, moveFailed.Next.State)
	assert.Contains(t, moveFailed.Next.BlockedDetail, "target exists")

	identityFailed := PlanShortcutProjectionMoveResult(&unavailableRecord, ShortcutRootLocalResult{
		IdentityErr: errors.New("identity unavailable"),
	})
	assert.Equal(t, ShortcutRootStateLocalRootUnavailable, identityFailed.Next.State)

	moved := PlanShortcutProjectionMoveResult(&unavailableRecord, ShortcutRootLocalResult{
		Identity: &synctree.FileIdentity{Device: 9, Inode: 10},
	})
	assert.Equal(t, ShortcutRootStateActive, moved.Next.State)
	require.NotNil(t, moved.Next.LocalRootIdentity)
	assert.Equal(t, uint64(9), moved.Next.LocalRootIdentity.Device)
}

// A removed shared folder restored on OneDrive while its local copy is being
// taken away is active again, whether or not its local folder is already gone.
// The missing folder is made again and never read as the user's delete, which
// would delete the restored shortcut on OneDrive.
//
// Validates: R-2.4.8
func TestPlanShortcutRootTopology_ARestoredFolderIsActiveWhileItsReleaseIsPending(t *testing.T) {
	t.Parallel()

	for _, state := range []ShortcutRootState{ShortcutRootStateRemovedReleasePending, ShortcutRootStateRemovedCleanupBlocked} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()

			plan := PlanShortcutRootTopology([]ShortcutRootRecord{{
				NamespaceID:       "parent",
				BindingItemID:     "binding-1",
				RelativeLocalPath: "Shared/Docs",
				LocalAlias:        "Docs",
				RemoteDriveID:     driveid.New("drive-1"),
				RemoteItemID:      "target-1",
				RemoteIsFolder:    true,
				LocalRootIdentity: &synctree.FileIdentity{Device: 1, Inode: 2},
				State:             state,
			}}, ShortcutTopologyBatch{
				NamespaceID: "parent",
				Kind:        ShortcutTopologyObservationIncremental,
				Upserts: []ShortcutBindingUpsert{{
					BindingItemID: "binding-1", RelativeLocalPath: "Shared/Docs", LocalAlias: "Docs",
					RemoteDriveID: "drive-1", RemoteItemID: "target-1", RemoteIsFolder: true,
				}},
			})

			require.Len(t, plan.Records, 1)
			assert.Equal(t, ShortcutRootStateActive, plan.Records[0].State)
			assert.Empty(t, plan.Records[0].BlockedDetail)
			local := PlanShortcutRootLocalObservation(&plan.Records[0], &ShortcutRootLocalObservation{
				RelativePath: "Shared/Docs", RelativePathOK: true,
			})
			assert.Equal(t, ShortcutRootLocalMaterializeRoot, local.Action)
		})
	}
}

// Validates: R-2.4.8, R-2.4.10
func TestPlannedShortcutRootTransitionPreservesStateOnIllegalEdge(t *testing.T) {
	t.Parallel()

	record := ShortcutRootRecord{
		BindingItemID:     "binding-1",
		RelativeLocalPath: "Shared/Docs",
		State:             ShortcutRootStateRemovedFinalDrain,
	}

	next := plannedShortcutRootTransition(
		&record,
		shortcutRootEventLocalRootReady,
		ShortcutRootStateActive,
		"",
	)

	assert.Equal(t, ShortcutRootStateRemovedFinalDrain, next.State)
	assert.Contains(t, next.BlockedDetail, "not allowed")
	assert.Equal(t, []string{"Shared/Docs"}, next.ProtectedPaths)
}

// Validates: R-2.4.8, R-2.4.10
func TestPlanShortcutRootReleaseCleanupBlocksOnCleanupError(t *testing.T) {
	t.Parallel()

	record := ShortcutRootRecord{
		BindingItemID:     "binding-1",
		RelativeLocalPath: "Shared/Docs",
		State:             ShortcutRootStateRemovedReleasePending,
		ProtectedPaths:    []string{"Shared/Docs"},
	}

	plan := PlanShortcutRootReleaseCleanup(&record, ShortcutRootReleaseResult{Err: errors.New("permission denied")})

	require.Error(t, plan.Err)
	assert.True(t, plan.Changed)
	require.Len(t, plan.Records, 1)
	assert.Equal(t, ShortcutRootStateRemovedCleanupBlocked, plan.Records[0].State)
	assert.Equal(t, []string{"Shared/Docs"}, plan.Records[0].ProtectedPaths)
	assert.Contains(t, plan.Records[0].BlockedDetail, "permission denied")
}

// Validates: R-2.4.8, R-2.4.10
func TestPlanShortcutRootReleaseCleanupPromotesWaitingReplacement(t *testing.T) {
	t.Parallel()

	record := ShortcutRootRecord{
		NamespaceID:       "personal:owner@example.com",
		BindingItemID:     "old-binding",
		RelativeLocalPath: "Shared/Docs",
		State:             ShortcutRootStateRemovedReleasePending,
		ProtectedPaths:    []string{"Shared/Docs"},
		Waiting: &ShortcutRootReplacement{
			BindingItemID:     "new-binding",
			RelativeLocalPath: "Shared/Docs",
			LocalAlias:        "Docs",
			RemoteDriveID:     driveid.New("new-drive"),
			RemoteItemID:      "new-item",
			RemoteIsFolder:    true,
		},
	}

	plan := PlanShortcutRootReleaseCleanup(&record, ShortcutRootReleaseResult{})

	require.NoError(t, plan.Err)
	assert.True(t, plan.Changed)
	require.Len(t, plan.Records, 2)
	assert.Equal(t, ShortcutRootStateRemovedChildCleanupPending, plan.Records[0].State)
	assert.Equal(t, ShortcutRootStateActive, plan.Records[1].State)
	assert.Equal(t, "new-binding", plan.Records[1].BindingItemID)
	assert.Empty(t, plan.Records[0].ProtectedPaths)
}

// A removed shortcut the filters exclude skips the final drain no child run
// would acknowledge: it goes to the child cleanup, and a same-path
// replacement it held back takes its place. A record that does not wait for a
// final drain is not changed.
//
// Validates: R-2.4.18
func TestPlanExcludedRetiringShortcutRootSkipsTheDrainNoChildRuns(t *testing.T) {
	t.Parallel()

	waiting := &ShortcutRootReplacement{
		BindingItemID: "new-binding", RelativeLocalPath: "Shared/Docs", LocalAlias: "Docs",
		RemoteDriveID: driveid.New("new-drive"), RemoteItemID: "new-item", RemoteIsFolder: true,
	}
	for _, tc := range []struct {
		name        string
		state       ShortcutRootState
		waiting     *ShortcutRootReplacement
		wantChanged bool
		wantStates  []ShortcutRootState
	}{
		{
			name: "a final drain", state: ShortcutRootStateRemovedFinalDrain, wantChanged: true,
			wantStates: []ShortcutRootState{ShortcutRootStateRemovedChildCleanupPending},
		},
		{
			name: "a replacement waiting", state: ShortcutRootStateSamePathReplacementWaiting, waiting: waiting, wantChanged: true,
			wantStates: []ShortcutRootState{ShortcutRootStateRemovedChildCleanupPending, ShortcutRootStateActive},
		},
		{
			name: "an active root", state: ShortcutRootStateActive,
			wantStates: []ShortcutRootState{ShortcutRootStateActive},
		},
		{
			name: "a blocked cleanup", state: ShortcutRootStateRemovedCleanupBlocked,
			wantStates: []ShortcutRootState{ShortcutRootStateRemovedCleanupBlocked},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			records, changed := PlanExcludedRetiringShortcutRoot(&ShortcutRootRecord{
				BindingItemID: "old-binding", RelativeLocalPath: "Shared/Docs", State: tc.state,
				ProtectedPaths: []string{"Shared/Docs"}, Waiting: tc.waiting,
			})

			assert.Equal(t, tc.wantChanged, changed)
			states := make([]ShortcutRootState, 0, len(records))
			for i := range records {
				states = append(states, records[i].State)
			}
			assert.Equal(t, tc.wantStates, states)
			if tc.wantChanged {
				assert.Empty(t, records[0].ProtectedPaths, "the cleaned-up record protects no path")
				assert.Nil(t, records[0].Waiting)
			}
		})
	}
}

// Validates: R-2.4.8
//
// The parent removes a released alias root only as an empty directory. A root
// that still holds something when the clean drain is acknowledged goes back
// to the final drain, or to the final drain a same-path replacement waits
// behind, so the child that owns the content runs again; it is not a blocked
// cleanup.
func TestPlanShortcutRootReleaseCleanupSendsANonEmptyRootBackToTheFinalDrain(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		waiting *ShortcutRootReplacement
		want    ShortcutRootState
	}{
		{name: "alone", want: ShortcutRootStateRemovedFinalDrain},
		{
			name: "with a same-path replacement waiting",
			waiting: &ShortcutRootReplacement{
				BindingItemID: "new-binding", RelativeLocalPath: "Shared/Docs", LocalAlias: "Docs",
				RemoteDriveID: driveid.New("new-drive"), RemoteItemID: "new-item", RemoteIsFolder: true,
			},
			want: ShortcutRootStateSamePathReplacementWaiting,
		},
	} {
		for _, from := range []ShortcutRootState{ShortcutRootStateRemovedReleasePending, ShortcutRootStateRemovedCleanupBlocked} {
			t.Run(tc.name+"/"+string(from), func(t *testing.T) {
				t.Parallel()

				record := ShortcutRootRecord{
					BindingItemID:     "binding-1",
					RelativeLocalPath: "Shared/Docs",
					State:             from,
					ProtectedPaths:    []string{"Shared/Docs"},
					BlockedDetail:     "an earlier cleanup failure",
					Waiting:           tc.waiting,
				}

				plan := PlanShortcutRootReleaseCleanup(&record, ShortcutRootReleaseResult{NotEmpty: true})

				require.NoError(t, plan.Err, "a root that is not empty is the child's, not a blocked cleanup")
				assert.True(t, plan.Changed)
				require.Len(t, plan.Records, 1)
				assert.Equal(t, tc.want, plan.Records[0].State)
				assert.Equal(t, []string{"Shared/Docs"}, plan.Records[0].ProtectedPaths, "the path stays protected")
				assert.Empty(t, plan.Records[0].BlockedDetail)
				assert.Equal(t, tc.waiting, plan.Records[0].Waiting)
				assert.Equal(t, ShortcutChildRunModeFinalDrain, shortcutChildRunModeForRoot(plan.Records[0].State),
					"the final drain runs again")
			})
		}
	}
}

func assertShortcutStatusTextIsUserVocabulary(t *testing.T, state ShortcutRootState, texts ...string) {
	t.Helper()
	// Words from the implementation that must not reach the default `status`
	// text (docs/reference/cli-output-guidelines.md section 5).
	internalTerms := []string{
		"alias", "parent engine", "parent-engine", "child", "mount", "projection", "protected", "release", "_",
	}
	for _, text := range texts {
		lower := strings.ToLower(text)
		for _, term := range internalTerms {
			assert.NotContainsf(t, lower, term, "%s status text %q uses internal term %q", state, text, term)
		}
	}
}

// Validates: R-2.4.8, R-2.10.1
// The status view keeps the plain reason for the state apart from the raw
// diagnostic recorded with it, so the CLI can show the reason by default and
// the raw chain only on request.
func TestShortcutRootStatusView_SeparatesReasonFromRawDetail(t *testing.T) {
	t.Parallel()

	rawChain := "sync: rename shortcut alias: graph: PATCH /drives/x/items/y: 403 accessDenied"
	view := shortcutRootStatusViewFromRecord(&ShortcutRootRecord{
		NamespaceID:       "personal:user@example.com",
		BindingItemID:     "binding-1",
		RelativeLocalPath: "Shared/Docs",
		LocalAlias:        "Docs",
		State:             ShortcutRootStateAliasMutationBlocked,
		BlockedDetail:     rawChain,
	}, "", "/sync")

	assert.Equal(t, ShortcutRootStatus(ShortcutRootStateAliasMutationBlocked).Issue, view.Reason)
	assert.NotContains(t, view.Reason, "graph:")
	assert.Equal(t, rawChain, view.Detail)

	fallback := ShortcutRootStatus(ShortcutRootState("future_state"))
	assert.NotEmpty(t, fallback.StatusLabel)
	assertShortcutStatusTextIsUserVocabulary(t, "future_state", fallback.StatusLabel, fallback.Issue)
}

func shortcutChildRunModeForRoot(state ShortcutRootState) ShortcutChildRunMode {
	metadata, ok := shortcutRootLifecycleMetadataFor(state)
	if !ok {
		return ""
	}
	return metadata.runMode
}

// The user deletes the local copy of a removed shared folder instead of
// letting its last changes sync, while another of the same name waits. The
// old one is still cleaned up, and the new one takes the path.
//
// Validates: R-2.4.8
func TestPlanRetiringShortcutRoot_ADeletedLocalCopyIsCleanedUpAndItsReplacementStarts(t *testing.T) {
	t.Parallel()

	record := ShortcutRootRecord{
		NamespaceID: "personal:owner@example.com", BindingItemID: "old", RelativeLocalPath: "Docs", LocalAlias: "Docs",
		State: ShortcutRootStateSamePathReplacementWaiting, ProtectedPaths: []string{"Docs"},
		Waiting: &ShortcutRootReplacement{BindingItemID: "new", RelativeLocalPath: "Docs", LocalAlias: "Docs"},
	}

	records, changed := PlanRetiringShortcutRoot(&record, &ShortcutRootLocalObservation{RelativePath: "Docs", RelativePathOK: true})

	assert.True(t, changed)
	require.Len(t, records, 2)
	assert.Equal(t, "old", records[0].BindingItemID)
	assert.Equal(t, ShortcutRootStateRemovedChildCleanupPending, records[0].State)
	assert.Nil(t, records[0].Waiting)
	assert.Equal(t, "new", records[1].BindingItemID)
	assert.Equal(t, ShortcutRootStateActive, records[1].State)
}

// OneDrive's change list reports the shortcut this client deleted. The shared
// folder already waits for its cleanup, and stays as it is.
//
// Validates: R-2.4.8
func TestPlanShortcutRootTopology_TheEchoOfADeleteChangesNoRemovedSharedFolder(t *testing.T) {
	t.Parallel()

	for _, state := range allShortcutRootStatesForTest() {
		if !ShortcutRootCompleteOmissionKeepsState(state) {
			continue
		}
		record := NormalizeShortcutRootRecord(&ShortcutRootRecord{
			NamespaceID: "personal:owner@example.com", BindingItemID: "gone", RelativeLocalPath: "Docs", State: state,
		})
		byBinding := map[string]ShortcutRootRecord{"gone": record}

		assert.False(t, applyShortcutRootRemoteDeletes(byBinding, []ShortcutBindingDelete{{BindingItemID: "gone"}}), "%s", state)
		assert.Equal(t, record, byBinding["gone"], "%s", state)
	}
}

// Validates: R-2.4.19
func TestShortcutRootWaitsInACycle_OnlyWhenNoneOfThemCanMoveFirst(t *testing.T) {
	t.Parallel()

	rotation := map[string]string{"a": "b", "b": "c", "c": "a", "behind": "a"}
	for _, binding := range []string{"a", "b", "c"} {
		assert.True(t, ShortcutRootWaitsInACycle(binding, rotation), binding)
	}
	assert.False(t, ShortcutRootWaitsInACycle("behind", rotation), "setting it aside would free no name in the circle")
	assert.False(t, ShortcutRootWaitsInACycle("a", map[string]string{"a": "b", "b": "removed"}),
		"a removed shared folder still finishing its sync will leave by itself")
	assert.False(t, ShortcutRootWaitsInACycle("a", nil))
}
