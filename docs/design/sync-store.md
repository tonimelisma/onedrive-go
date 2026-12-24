# Sync Store

GOVERNS: internal/cli/status.go, internal/cli/status_snapshot.go, internal/sync/syncstore/store_remote_twins.go, internal/sync/syncstore/store_step_share.go, internal/sync/syncstore/store_local_move_intents.go, internal/sync/syncstore/store_pending_creates.go, internal/sync/syncstore/store_held_deletes.go, internal/sync/syncstore/store_items.go, internal/sync/syncstore/store_look.go, internal/sync/syncstore/store_remote_tree.go, internal/sync/syncstore/store_step.go, internal/sync/syncstore/store_delete_ledger.go, internal/sync/syncstore/store_local_hash_cache.go, internal/sync/syncstore/block_scope_rows.go, internal/sync/syncstore/blocked_retry_projection.go, internal/sync/syncstore/condition_projection.go, internal/sync/syncstore/observation_reconcile_policy.go, internal/sync/syncstore/schema.go, internal/sync/syncstore/sqlite_compare.go, internal/sync/syncstore/store.go, internal/sync/syncstore/store_compatibility.go, internal/sync/syncstore/store_inspect.go, internal/sync/syncstore/store_local_state.go, internal/sync/syncstore/store_observation_issues.go, internal/sync/syncstore/store_observation_state.go, internal/sync/syncstore/store_planner_visible.go, internal/sync/syncstore/store_read_remote_state.go, internal/sync/syncstore/store_reset.go, internal/sync/syncstore/store_retry_work.go, internal/sync/syncstore/store_scope_admin.go, internal/sync/syncstore/store_scratch.go, internal/sync/syncstore/store_sql_encoding.go, internal/sync/syncstore/store_write_baseline.go, internal/sync/syncstore/store_read_baseline.go, internal/sync/syncstore/store_publication_mutation.go, internal/sync/syncstore/store_write_remote_state.go, internal/sync/syncstore/baseline_cache.go, internal/sync/syncstore/store_write_block_scopes.go, internal/sync/syncstore/store_write_observation.go, internal/sync/syncstore/tx.go, internal/sync/syncstore/store_sync_root.go, internal/sync/syncstore/store_test_seams.go, internal/sync/syncstore/doc.go

Implements: R-6.2.18, R-2.5, R-2.5.7, R-2.5.8, R-2.5.9, R-2.8.8, R-2.8.17, R-2.12.7, R-2.10.33, R-2.10.48, R-2.10.50, R-2.10.49, R-2.15.1, R-6.5.1, R-6.5.2

## Verification Counts Only What It Compared

## Overview

`SyncStore` is the sole durable owner of per-mount sync state. In the target
architecture it owns:

- canonical schema application and validation
- baseline persistence
- local snapshot persistence
- remote mirror persistence
- observation issue persistence
- retry-work persistence
- block-scope persistence
- observation resume/cadence and local-truth-confidence persistence
- state-DB diagnosis and explicit reset support
- read-only raw row access used by `status`

It does not own planning policy, execution policy, or a competing history/status
model.

The store owns the planning read. `SyncStore.ReadPlanningSnapshot(ctx,
defaultDriveID, filter)` (`store_planner_visible.go`) is the one read a plan
is built from, in a one-shot pass, a dry run's scratch store and every watch
replan alike: in one measured transaction (`beginPerfTx`, one perf
transaction per read) it lists `local_state`, reads `observation_state` for
the content drive (`defaultDriveID` while none is recorded), lists
`remote_state`, applies the drive's `ContentFilterConfig`, materializes the
planner-visible TEMP tables, runs the comparison query over them, lists the
observation issues the filter keeps and loads the baseline snapshot, then
rolls back, since it wrote only the TEMP tables. It returns the raw facts as a
`syncdomain.PlanningSnapshot` (sync-domain.md): the comparison rows carry the
decision table's inputs and no decided kind, because deciding is the
planner's (sync-planning.md, `syncplan.DecideComparisons`). The engine holds
no SQL text, table name or transaction of the read: the helpers the read
chains (`listLocalStateRows`, `readObservationStateFromTx`,
`queryRemoteStateRowsWithRunner`, `replacePlannerVisibleStateTx`,
`queryComparisonRowsForTables`, `queryObservationIssueRowsWithRunner`,
`loadBaselineWithRunner`) and the `sqlTxRunner` they run on are unexported
(`TestReadPlanningSnapshot_ReturnsThePlannerVisibleCurrentTruth`,
`TestReadPlanningSnapshot_ReadsEveryFactInOneTransaction`). The read takes
no write lock: the TEMP tables are the connection's own, and the one
`observation_state` row is made when the store opens and replaced inside the
writer's transaction, so reading it never ensures it, and a writer on another
connection holding the write lock never stalls a plan
(`TestPlanningRead_ReadsWhileAnotherConnectionHoldsTheWriteLock`).

`store_planner_visible.go` is store-owned
for the same reason every other table writer is: it issues the `INSERT` and
`DELETE` statements that materialize the transaction-local
`planner_visible_local_state` and `planner_visible_remote_state` tables, and it
is the only file outside this family that consumes the store's SQL encoding
helpers (`boolInt`, `nullString`, `nullKnownInt64`, `nullOptionalInt64`,
`sqlTxRunner`). Which paths are visible is the drive's compiled
`ContentFilterConfig`, which the read is handed; applying it and writing the
rows is store work. The two tables
refuse an `item_type` outside `file`, `folder` and `root`, as `local_state`
and `remote_state` do, so the comparison query can read a side's presence
from its type (sync-planning.md, Comparison Facts). The rows go in as
200-row `INSERT ... VALUES` statements (`plannerVisibleInsertChunkRows`): one
statement per row cost a compile per row, three times a prepared statement and
ten times a chunk. The prune that removes the rows below folders the baseline
knows but a side no longer has computes the missing folders once, in a
`MATERIALIZED` CTE over `baseline` with a primary-key probe each, and deletes
each one's subtree by the primary-key range `path >= p || '/' AND path < p ||
'0'`; the correlated `EXISTS` with a `substr()` prefix test it replaced scanned
`baseline` once per visible row, 10 minutes per watch replan at 11k rows
(`TestReplacePlannerVisibleStateTx_PruneMatchesCorrelatedScan`,
`TestReplacePlannerVisibleStateTx_PruneUsesAPathRangePerMissingFolder`,
`BenchmarkReplacePlannerVisibleState`).

Shortcut status display metadata is sync-owned but derived from
`ShortcutRootState`; the store persists the state rows, not presentation copy.
Read-only shortcut status helpers return `ShortcutRootStatusView`, a sync-owned
projection that gives the CLI display-ready fields without exposing raw
`shortcut_roots` policy columns such as protected-path bookkeeping or blocker
detail.

For parent namespace engines, it also owns parent-local shortcut-root state in
`shortcut_roots`. Those rows are not child content state: they describe the
shortcut placeholder observed in the parent drive, the protected parent-local
alias path(s), the known target identity, and parent-owned lifecycle blockers
such as final drain or waiting for another shared folder's local folder. Child content retry,
observation issues, and target sync state remain in the child engine's own
state DB.

`shortcut_roots.local_root_identity` is the parent-owned lease on the concrete
local alias directory. It lets the parent detect same-folder renames and lets
managed child engines reject a deleted/recreated projection before observation
turns it into false local truth. Removed/final-drain roots keep their protected
paths until either clean child drain is acknowledged or the user deletes the
local projection directory as manual discard. Manual discard removes the parent
root row but does not mutate the child target; multisync owns purging the child
DB and other child artifacts after it sees the release.
If child artifacts are purged but the live-parent acknowledgement fails, the
parent cleanup-pending row remains durable retry work. The multisync runtime may
surface a transient cleanup diagnostic for the current owner, but the next
source of truth is still the parent `shortcut_roots` row and any remaining child
artifacts, not a multisync cache.

### Receiver Naming

`SyncStore` methods use `s`. They used `m` -- residue from a previous name --
across all eighty methods, which is the "ghost architecture" the repo's own
guardrails ban: a reader looking for the store's methods does not grep for `m`,
and every other significant type in the tree already matched its own name
(`c *Client`, `s *Session`, `o *Orchestrator`, `tm *TransferManager`).

## Ownership Contract

- Owns: SQLite truth, transactions, restart-safe rows, and narrow read helpers.
- Does Not Own: Graph calls, local filesystem observation, planner decisions,
  worker scheduling, or status rendering policy.
- Source of Truth: the canonical SQLite schema plus the rows it defines.
- Allowed Side Effects: SQLite reads, writes, schema bootstrap/validation,
  checkpoints, and explicit reset/recreate.
- Mutable Runtime Owner: `SyncStore` owns its DB handle and rebuildable
  in-memory baseline cache. It has no background goroutines.
- Error Boundary: store methods add SQLite/store context, but they do not
  invent new sync policy.

## Verified By

| Behavior | Evidence |
| --- | --- |
| The store's clock, which dates delete-ledger rows, retry and trial timing and pending-create intents, is given when the store opens (`OpenEngineSyncStore`'s `now`; nil is the wall clock) and never replaced: the engine declares itself before it opens its store and passes its run clock as a method value, so the store reads the engine's clock from its first read (sync-tree binding, protected roots) and follows a test that replaces the run clock after construction. | `TestEngine_StoreAndExecutorTellTheEngineClocksTime` |
| The store's test seams are one `Hooks` value (`store_test_seams.go`), passed to `OpenEngineSyncStore` and carried by every inspector the store opens over its connection; its zero value opens through the SQLite driver with `synchronous(FULL)`, makes every crash point a no-op and reads a status snapshot without pausing between its halves (`BetweenSnapshotReads`), and only `SkipFsync`, which tests set, turns synchronous off (R-6.10.29). | `TestHooks_ZeroValueIsProduction`, `TestHooks_SkipFsyncTurnsSynchronousOff` |
| The store remains the sole durable owner of schema validation/open semantics and explicit reset flows. | `TestNewSyncStore_CreatesDB`, `TestNewSyncStore_CreatesCanonicalSchema`, `TestNewSyncStore_RejectsNonCanonicalSchema`, `TestRunDriveResetSyncStateWithInput_ResetsAndRecreatesStateDB` |
| A store write that fails part-way (a statement inside the transaction, or the commit itself) leaves the database and the in-memory baseline cache agreeing, with the failed outcome in neither, and the same write succeeds once the fault is gone; a failed read is returned, never answered as an empty result. Proven through `Hooks.Driver`, the seam the tests use to open the store through a fault-injecting wrapper of the SQLite driver that fails the next statement matching a SQL fragment or the next commit. | `TestFault_CommitMutationFailureLeavesCacheAndDatabaseAgreeing`, `TestFault_ReadFailureIsReturnedNotEmpty` |
| Baseline, local observation truth, remote mirror truth, observation cursor/confidence, observation issues, retry work, and block scopes survive close/reopen as one restart authority. | `TestSyncStore_ReopenPreservesDurableRecoveryTruth` |
| Dry-run current-plan scratch stores are temporary SQLite stores seeded from committed truth, read from the database in one transaction and never from the baseline cache, and removed after preview planning. They carry every fact the plan is read from, unknown sizes and the old names of interrupted local moves included. | `TestCreateScratchPlanningStore_SeedsCommittedStateAndCleansUp`, `TestCreateScratchPlanningStore_CopiesTheDatabaseNotAStaleCache`, `TestCreateScratchPlanningStore_PlansFromWhatTheLiveRunPlansFrom` |
| Read-only status and derived-truth queries continue to depend on store-owned raw-authority helpers rather than ad hoc writable opens; shortcut status leaves the store through sync-owned status views instead of raw shortcut-root rows. | `TestReadDriveStatusSnapshot`, `TestReadPathTruthStatus_DerivesUnavailableTruthFromDurableAuthorities`, `TestQuerySyncState_UsesReadOnlyStatusSnapshotHelper`, `TestStatusCommand_UnreadableStateStoreIsReportedAsUnavailable`, `TestBuildChildStatusDrive_RendersLifecycleState` |
| The baseline cache stays the one object callers hold across full rebuilds, and planning uses the baseline of its own comparison snapshot. | `TestCommitMutation_FolderMoveKeepsHeldBaselineViewCurrent`, `TestPlanning_UsesBaselineFromTheComparisonSnapshot` |
| The store owns the planning read: `ReadPlanningSnapshot` returns the planner-visible rows (filter applied, descendants of a folder a side lost pruned), their undecided comparison rows, the filtered observation issues and the baseline, read in one measured transaction that rolls its TEMP tables back; the engine holds no SQL or table name of it. | `TestReadPlanningSnapshot_ReturnsThePlannerVisibleCurrentTruth`, `TestReadPlanningSnapshot_ReadsEveryFactInOneTransaction`, `TestPlanning_UsesBaselineFromTheComparisonSnapshot` |
| A folder re-created online (new item ID, same path) rebinds the baseline and its children's parent, and uploads land in the live folder; a full rescan where every item has a new ID plans no transfers (R-2.10.49). | `TestQueryReconciliationState_FolderWithNewItemIDAtSamePathIsBaselineUpdate`, `TestCommitMutation_FolderReboundAtSamePathRebindsItsChildren`, `TestCommitMutation_FolderRebindUpdatesCachedChildren`, `TestRunOnce_FolderRecreatedOnlineRebindsAndUploadsIntoTheNewItem`, `TestRunOnce_FullRescanWithEveryFolderReboundPlansNoTransfers` |
| One observation window converges to the same remote_state whatever its order: swaps, renames onto a freed name, create-before-move-away, delete and re-create across pages, a folder moved out of a deleted folder, and a full rescan's late orphan delete raise no remote name twin (R-2.12.7). | `TestCommitObservation_PathSwapInOneWindow`, `TestCommitObservation_CreateAtPathBeforeOccupantRenamedAway`, `TestCommitObservation_DeleteAndRecreateSamePathAcrossPages`, `TestCommitObservation_FolderMovedOutOfADeletedFolderKeepsItsSubtree`, `TestCommitObservation_RepeatedItemInOneWindowUsesItsLastObservation`, `TestCommitObservation_SubtreeRepathOntoAHeldPathKeepsBothApart`, `TestCommitObservation_WindowResultIsOrderIndependent`, `TestCommitObservation_UnplacedChildOfAParkedFolderFollowsTheFolder`, `TestRequireNoParkedRemoteRows_FailsTheWindow`, `TestRunOnce_FullRescanWithItemReplacedAtSamePath` |
| Engine startup refuses a state DB that fails `PRAGMA quick_check` with the `corrupt` reason and reset guidance, instead of planning from a damaged `remote_state`; a check that fails for any other reason is an ordinary failure (R-2.5.8). | `TestNewEngine_RequiresResetForCorruptStateDB`, `TestIntegrityCheckFailure_OnlyDamageIsCorrupt`, `TestCheckStoreIntegrity_CanceledCheckIsNotDamage` |
| Engine startup rebuilds a store an older version wrote (its generation marker is below the current one) under the store lock, deleting nothing on either side afterwards; refuses one a newer version wrote, unmodified, with the `newer_version` reason; keeps refusing one with no readable marker or another shape at the current generation; and reports a rebuild whose delete fails as an ordinary failure that keeps the older store (R-2.5.9). | `TestRunOnce_StoreFromAnOlderGenerationIsRebuiltAndDeletesNothing`, `TestNewEngine_StoreFromANewerGenerationIsRefusedUntouched`, `TestNewEngine_RequiresResetForUnsupportedStoreGeneration`, `TestApplySchema_NewerGenerationIsNamedNewer`, `TestApplySchema_CurrentGenerationWithAnotherShapeIsNotAGenerationMismatch`, `TestApplySchema_RefusesAGeneration28Store`, `TestOpenEngineSyncStore_RebuildThatCannotDeleteKeepsTheOlderStore`, `TestFormatStartupResultMessage_StandaloneNewerStoreSaysToRunTheNewerVersion`, `TestReadDriveStatusSnapshot_NamesAStoreAnotherVersionWrote`, `TestReadDriveStatusSnapshot_CurrentGenerationReads`, `TestCanonicalSchema_EverySchemaChangeRaisesTheGeneration` |
| A successful upload, download, folder create or move without a remote item ID is refused, because `item_id` is the baseline's primary key (R-2.5.7). | `TestSyncStore_RefusesAnOutcomeWithoutAnItemID` |
| A content change a verified local delete proved clears that baseline row's stored change time and nothing else, in the database and in the cache, so the next scan reads the file instead of trusting the row (`ForgetBaselineLocalCtime`, R-2.2.4, R-6.2.4). | `TestSyncStore_ForgetBaselineLocalCtime_ClearsOnlyTheChangeTime` |
| A conflict copy of a synced file ends its baseline row, in the database and in the cache, only when the row recorded that file by its identity (R-2.3.5). | `TestCommitMutation_AConflictCopyEndsTheRowOfTheFileItWas` |
| A folder move re-paths its subtree's baseline rows in the move transaction and in the cache, a local move also the rows made below its source here. | `TestCommitMutation_FolderMoveRepathsSubtree`, `TestCommitMutation_LocalMoveCarriesRowsMadeBelowItsSource`, `TestRunOnce_LocalFolderMoveSurvivesFolderETagChurn` |
| A folder move whose rows meet another item's rows at their new paths keeps, at each such path, the row of the item OneDrive holds there, else the one recorded there, and drops the other. | `TestCommitMutation_FolderMoveOntoARowAlreadyAtTheNewPath`, `TestCommitMutation_FolderMoveOntoAFolderRowAlreadyAtTheNewPath`, `TestModel_KeptSeedsConverge` |
| Local filesystem identity is persisted as generic truth for files and directories in `local_state` and `baseline`, allowing local move detection without shortcut-specific sibling scans; a full scan backfills identity onto baseline rows that predate it when the item is provably unchanged. | `TestReplaceLocalState_PersistsFilesystemIdentity`, `TestReplaceLocalState_BackfillsBaselineIdentityForUnchangedItems`, `TestRunOnce_LegacyFolderBaselineGainsIdentityAndMovesAsOne`, `TestLoad_CarriesTheFilesystemIdentity`, `TestQueryReconciliationState_LocalFolderMoveUsesFilesystemIdentity` |
| A full local snapshot is applied as a diff: only changed, added and removed `local_state` rows are written, the call reports whether anything changed, the rows and the table are compared in one pass in path order, holding only what differs, and an already-complete local-truth marker is not rewritten, so an idle watch safety scan writes no rows; restoring complete truth after a suspect marker counts as a change. | `TestReplaceLocalState_UnchangedSnapshotWritesNoRows`, `TestReplaceLocalState_WritesOnlyTheDifference`, `TestReplaceLocalState_RestoringCompleteTruthReportsChange`, `TestReplaceLocalState_RandomSnapshotsLeaveTheSnapshot` |
| Local watch observation can update durable local truth with scoped upsert/delete/subtree-delete patches; a full snapshot commits a scan's findings, rows and crossed mounts in one transaction and clears suspect local truth; a subtree delete is a primary-key range that treats SQL wildcards as literal path bytes while preserving path case. | `TestScopedLocalStateMutation_UpsertReadAndDeleteExactPath`, `TestApplyLocalStatePatch_DeletesDirectoryAndDescendantsOnly`, `TestApplyLocalStatePatch_EscapesSQLWildcards`, `TestApplyLocalStatePatch_SeeksThePrimaryKey`, `TestReplaceLocalState_MarksLocalTruthComplete`, `TestWatchRuntime_ASnapshotCommitsRowsFindingsAndMountsTogether` |
| Parent shortcut-root lifecycle state is stored in the parent sync store, rebuilt into parent-owned observation protection, and applied before the parent publishes child work and cleanup work to multisync. Empty complete remote shortcut observation batches are persisted and retire old roots; child final-drain acknowledgement first persists `removed_release_pending`; release cleanup later moves old roots to `removed_child_cleanup_pending`; cleanup-blocked release failures are durable state, never pass errors: the transition into `removed_cleanup_blocked` (or a change of its reason) is persisted and reported once as a plain warning, an unchanged blocked cleanup is retried every pass at Debug, and neither returns an error (that would fail every one-shot run and end the watch remote observer); child artifact cleanup acknowledgement deletes cleanup-pending rows; duplicate automatic shortcut targets are parent-owned blocked roots. Cleanup requests are derived from these rows with explicit child mount ID and local-root scope, not reconstructed by multisync. | `TestSyncStore_applyShortcutTopologyPersistsParentShortcutRoots`, `TestSyncStore_EmptyCompleteShortcutTopologyMarksRemovedFinalDrain`, `TestSyncStore_markShortcutChildFinalDrainReleasePendingIsDurable`, `TestSyncStore_acknowledgeShortcutChildArtifactsPurgedRemovesCleanupPendingRoot`, `TestSyncStore_AShortcutWaitsBehindTheRetiringRootOfItsPath`, `TestSyncStore_DuplicateAutomaticShortcutTargetIsParentBlocked`, `TestEngine_ReconcileShortcutRootLocalStateRetriesRemovedReleasePending`, `TestEngine_ReconcileShortcutRootLocalStatePersistsCleanupBlockedWithoutError`, `TestEngine_ReconcileShortcutRootLocalStateRepeatedCleanupBlockedIsQuiet`, `TestEngine_ReconcileShortcutRootLocalStateStartsTheWaitingFolderAfterReleasePending`, `TestNewMountEngine_LoadsPersistedShortcutProtectedRoots`, `TestApplyShortcutObservationBatch_PersistsParentStateBeforeHandler` |
| Shortcut alias mutation is a parent-engine-internal operation by binding item ID; the reconciliation that asked for it records the outcome. | `TestEngine_ShortcutAliasRenameMutatesThroughParentOnly`, `TestEngine_ShortcutAliasDeleteMutatesThroughParentOnly`, `TestEngine_AnAliasDeleteThatWasNotRecordedIsFinishedNextTime` |
| An issue type or condition type that no `IssueType` member names is refused at the store boundary on read and on write (R-2.5.6); every member has a stated verdict on local and remote truth and on the remote subtree, and a value outside the enum leaves both sides of its path unavailable; a remote twin's subtree is unavailable on OneDrive's side by its type alone. | `TestSyncStore_ListObservationIssues_RefusesUnknownStoredIssueType`, `TestSyncStore_ReconcileObservationFindings_RefusesToWriteAnUnknownIssueType`, `TestScanRetryWorkRow_ConditionTypeMustBeEmptyOrAMember`, `TestUpsertRetryWork_RefusesAConditionTypeNoMemberHas`, `TestObservationIssueBlocksTruth_VerdictForEveryIssueType`, `TestObservationIssueBlocksLocalTruth_ValueOutsideTheEnumIsUnavailable`, `TestObservationIssueBlocksRemoteTruth_ValueOutsideTheEnumIsUnavailable`, `TestTruthAvailabilityIndex_OnlyASubtreeBoundingTypeBlocksDescendants` |
| An observation findings batch replaces the stored issues of exactly the types it manages, and a batch that reports an issue of a type it does not manage is refused before anything is written, naming the type and the path: such a row would outlive every later batch that stops reporting it, as an interrupted removal's report outlived the file (R-2.10.10, R-6.4.9). | `TestBuildObservationReconcilePlan_RefusesAnIssueOfATypeTheBatchDoesNotManage`, `TestSyncStore_ReconcileObservationFindings_RefusesAnIssueOfATypeTheBatchDoesNotManage`, `TestSyncStore_ReconcileObservationFindings_OnlyClearsManagedFamilies`, `TestSyncStore_ReconcileObservationFindings_InterruptedRemovalLastsAsLongAsTheLeftover` |
| The schema refuses malformed retry/block durable state (an empty path, no attempt, retry timing on a blocked row or none on a ready one, a blocked row without its scope row, a scope row deleted under its blocked work); the debug invariant checks reject what it cannot, a scope row with no blocked work. | `TestRetryWorkSchema_ChecksRefuseTheStatesTheEngineUsedToAssert`, `TestRetryWorkSchema_BlockedRowsReferenceTheirScopeRow`, `TestRecordBlockedRetryWork_RefusesABlockedRowWithoutItsScope`, `TestBlockScopeRows_CannotGoWhileBlockedWorkReferencesThem`, `TestEngineFlow_AssertPersistedInvariants_RejectsOrphanBlockScope`, `TestEngineFlow_AssertPersistedInvariants_AllowsDelayedRetryWorkWithTiming`, `TestEngineFlow_AssertPersistedInvariants_AllowsBlockedRetryWorkBackedBlockScope` |
| Stored times compared by order saturate at the ends of the int64 range, so a trial a saturated `Retry-After` puts past 2262 is not due after a restart; readers take only zero as "no time". | `TestStoredTimeNano_SaturatesAtBothEndsOfTheRange`, `TestUpsertBlockScope_SaturatedTrialSurvivesAReload`, `TestEngineFlow_HoldFromPersistedRetryState_ReadsBothEndsOfTheStoredRange`, `TestEngineFlow_AssertPersistedInvariants_AllowsDelayedRetryWorkAtBothEndsOfTheStoredRange` |
| The store and the inspector open the file they name when its folder's name holds `?` or `#`, with every pragma applied. | `TestSyncStore_ReopensAStoreInAFolderNamedWithURIDelimiters`, `TestSQLiteFileURI_EscapesTheDatabasePath` |
| Remote modification times saturate through the same encoder at every writer and come back through one decoder, so an item dated 2300 or 1601 is downloaded with the last or first storable time and the next pass plans nothing; a time re-dated to the epoch on either side converges. | `TestStoredTimeNano_RemoteModificationTimeWritersAgree`, `TestRunOnce_ARemoteFileDated2300DownloadsWithTheLastStorableTime`, `TestRunOnce_ARemoteFileDated1601DownloadsWithTheFirstStorableTime`, `TestRunOnce_AFileRedatedToTheEpochConverges`, `TestStoredTimes_EveryDecodeIsDeclared` |

## Write Responsibilities

### Retry and block state invariants

`retry_work` rows are exact retry obligations. Since generation 29 the schema
refuses the malformed ones (`schema.go`): a row carries a non-empty path and
a positive attempt count; a delayed row has `next_retry_at` and a blocked row
has none; a blocked row has a scope; and a row blocked under a scope kept in
`block_scopes` (`ScopeKey.PersistsInBlockScopes`) names it in
`blocked_scope_key`, a foreign key to `block_scopes(scope_key)` that is set
on exactly those rows and equals their `scope_key`. A row blocked under a read
boundary leaves the key NULL: observation owns that boundary, and it has no
`block_scopes` row to reference. The key has no cascade, so a scope row
cannot be deleted while blocked work references it: `DiscardScope` deletes
the blocked rows first, a release clears the key of each row it makes ready,
and `UpsertBlockScope` updates a scope row in place rather than replacing it.
What the database cannot hold, a valid `ActionType` and every persisted block
scope having at least one blocked row, the engine debug invariant pass
asserts (`TestRetryWorkSchema_BlockedRowsReferenceTheirScopeRow`,
`TestRetryWorkSchema_ChecksRefuseTheStatesTheEngineUsedToAssert`,
`TestBlockScopeRows_CannotGoWhileBlockedWorkReferencesThem`).

This is the store's only foreign key. The other references between tables
(`baseline` and `remote_state`, `pending_creates`, `held_deletes`,
`delete_ledger`, `observation_issues.scope_key`, `baseline.parent_id`) are
not keys, each for a reason the sync model depends on
([ADR 0021](../adr/0021-foreign-keys-only-where-asserted.md)).

A blocked row exists only under an active scope: a failure whose scope
detection has not crossed its window is written as a delayed row with the
scope as evidence. The failure that activates a scope is recorded blocked
under it in the transaction that writes the scope row
(`RecordBlockedRetryWork` with the activation), so neither is ever stored
without the other
(`TestRecordBlockedRetryWork_AFailedBlockedRowLeavesNoScopeRow`). At startup
`ReleaseOrphanBlockedRetryWork` makes the blocked rows that reference no
scope row, those under read boundaries, due again
(`TestRecordBlockedRetryWork_UnderAReadBoundaryCarriesNoKey`). The status
snapshot read in the same pass carries `NeverSynced`, a store with no delta
cursor and an empty baseline, which status shows as not synced yet
(`TestReadDriveStatusSnapshot_AFreshStoreIsNeverSynced`,
`TestDriveStatusSnapshot_NeverSyncedClearsAfterTheFirstPass`).

A delayed row carries `condition_type` when a condition only the user can
clear refused the action at execution (R-2.10.71): OneDrive answered that the
path is too long, a local folder cannot be written, the file is too large. The
engine records it from the actionable result decision, waits on the durable
curve for every such row, and logs once, "Not syncing <path>: <reason>", when
the row is first written: at WARN, or at INFO when `sync`'s own output reports
the action in `status`'s words (sync-engine.md, A One-Shot Sync Reports What
It Left). Status reads these rows apart from the transient
"Retrying" ones (`ActionableRetryWork` in the snapshot) and projects them into
the same condition groups as `observation_issues`, so a folder OneDrive refused
shows under "Path too long" next to the folders the scanner refused. Before
generation 28 such a row was indistinguishable from a transient retry: the
soak of 2026-11-02 showed a refused folder as "Retrying (21 attempts)" for
nine hours with no issue and no log line.

### Stored times

A stored time that is compared by order (a deadline or a not-before time),
and a remote modification time, is written through one encoder,
`StoredTimeNano` (`domain_stored_time.go`): Unix nanoseconds, saturated at
the ends of the int64 range. A time past 2262 stores `math.MaxInt64`, a time
before 1678 stores `math.MinInt64`, the zero time stores 0, every such
column's "no time", and the epoch itself stores 1 ns after it
(`storedEpochNano`). `UnixNano` is undefined
outside that range, and a server's `Retry-After` that saturates at the
longest `time.Duration` (retry.md, "Reading `Retry-After`") puts a block
scope's trial about 292 years out: written with `UnixNano` it wrapped to a
time about 584 years earlier (1733 for a trial set in 2025), and after a
restart the trial was due at once
(`TestUpsertBlockScope_SaturatedTrialSurvivesAReload`,
`TestStoredTimeNano_SaturatesAtBothEndsOfTheRange`).

| Column | Time it holds | Bounded |
| --- | --- | --- |
| `block_scopes.next_trial_at` | the clock plus a server-given wait, or a local 60 s | no |
| `retry_work.next_retry_at` | the clock plus a backoff of at most an hour (75 minutes with jitter), or the clock at a release | yes |
| `observation_state.next_full_remote_refresh_at` | the clock plus the refresh cadence or the undecided-orphan backoff, or a clamp to the clock plus a fixed delay | yes |
| `delete_ledger.committed_at`, and the window bounds compared to it | the clock, and the clock less the 24-hour `DeleteSafetyWindow` | yes |
| `pending_creates.intended_at` | the clock | yes |
| `remote_state.mtime`, `baseline.remote_mtime` | the item's `lastModifiedDateTime` | no |

The trial and the remote modification time can lie outside the range with a
clock inside it; the others reach it only with a clock outside 1678 to 2262.
Reads need no mapping back: `time.Unix(0, math.MaxInt64)` is 2262, still the
far future, and `time.Unix(0, math.MinInt64)` is 1677, long past. Every
reader converts with `time.Unix` and compares or subtracts as `time.Time`,
which saturates, or compares the stored integers. Zero, and only zero, is
"no time" (`StoredTimeIsSet`, and `<> 0` in SQL): a time before 1970 is
negative and a time like any other. Read as none, the runtime hold of
persisted retry work armed no retry timer, the debug invariant refused the
row, admission dispatched a pre-1970 retry at once, and a pending create's
second record replaced its first intent's time
(`TestEngineFlow_HoldFromPersistedRetryState_ReadsBothEndsOfTheStoredRange`,
`TestEngineFlow_AssertPersistedInvariants_AllowsDelayedRetryWorkAtBothEndsOfTheStoredRange`,
`TestScheduler_ADelayedRowTimedBefore1970IsHeldUntilItsTime`,
`TestPendingCreate_AnIntentRecordedBefore1970KeepsItsTimeAndStaysFresh`).

Remote modification times are written by the item converter, the upload
outcome and the live row an executor precondition compares with the planned
one, all through `StoredTimeNano`, because they are compared with each other
(`TestStoredTimeNano_RemoteModificationTimeWritersAgree`). One decoder,
`RemoteModTime`, turns a stored one back into a file time, for a download
(`driveops.DownloadOpts.RemoteMtime`, a `time.Time` whose zero value sets
none) and for a local folder create. An item dated 2300 is downloaded with
the last storable time and one dated 1601 (the Windows file-time epoch) with
the first, or the filesystem's earliest time when it holds none that early;
written with `UnixNano` they were set about 584 years off, in 1715 and 2185.
Go's own `os.Chtimes` converts through `UnixNano`, so a time inside the range
is also the only kind a download can set exactly
(`TestRunOnce_ARemoteFileDated2300DownloadsWithTheLastStorableTime`,
`TestRunOnce_ARemoteFileDated1601DownloadsWithTheFirstStorableTime`,
`TestRunOnce_ALocalFolderForARemoteFolderDated2300GetsTheLastStorableTime`,
`TestRunOnce_ALocalFileDated2300UploadsAndConverges`). The accepted loss:
two remote times both past 2262 store the same value, so a change of only
the time between them is not seen; a change of content still is.

Local modification, change and birth times (`local_state.mtime`,
`baseline.local_mtime`, the ctime and birth-time columns) keep `UnixNano`:
they are compared only with themselves, never turned back into a time, the
wrap maps a given time to the same value every time, and saturating would
make two different far-future local times equal. The one place a stored
remote time stands for a local one, the download outcome's intended mtime
when the downloaded file cannot be stated, agrees with what the scanner
reads, since `time.Unix(0, s).UnixNano()` is `s`. A local file dated exactly
the epoch stores 0, which every reader takes for "unknown": the executor's
preconditions then skip their mtime test and rely on ctime, size, identity
and hash, and a baseline publication takes an observed side's time as
observed rather than filling the baseline's back, which had planned the same
`baseline_update` on every pass for a file re-dated to the epoch
(`TestRunOnce_AFileRedatedToTheEpochConverges`,
`TestRunOnce_ARemoteFileDatedTheEpochKeepsItsTimeLocally`). A move outcome
follows the same rule for the remote time: it takes the baseline's only when
its view did not observe the remote side
(`TestExecutor_MoveOutcome_TakesTheBaselineRemoteTimeOnlyForAnUnobservedRemoteSide`).
Source-reading tests hold every `time.Unix(0, …)` in `internal/sync` and `internal/driveops`
and every plain `UnixNano()` in `internal/sync` to a declared list of what it
decodes or encodes (`TestStoredTimes_EveryDecodeIsDeclared`,
`TestStoredTimes_EveryPlainUnixNanoIsDeclared`).

### Observation writes

`CommitObservation()` is the remote-observation boundary. It atomically:

- upserts or deletes `remote_state` rows derived from observation
- advances `observation_state.cursor`

The store persists the remote observation it is given. It does not own product
content filtering and does not silently drop configured-junk or ignored-path
rows. Sync visibility is applied by local observation for `local_state`, by
planner-visible temp views for `remote_state`, and by remote watch wake
optimization after raw observation progress has been committed.

Each `remote_state` row persists the true owning remote `drive_id` seen during
observation. `observation_state.content_drive_id` identifies the remote drive
for the mounted content root that owns the DB and cursor; it is not the
durable owner of every remote row. If a later observation corrects a row's
owning `drive_id` without changing path/hash/mtime metadata,
`CommitObservation()` still updates the stored row owner so downstream planning
and execution read the repaired durable truth.

Local observation writes belong to `local_state`. Full scans replace the entire
`local_state` snapshot in one transaction, including filesystem identity for
files and directories when the platform provides a device/inode pair (with the
entry's birth time where the filesystem records one, R-2.17.1; generation 22
added `local_birth_time` to `baseline` and `local_state` and
`local_root_birth_time` to `shortcut_roots`, so a store from generation 21
refuses to open and asks for `drive reset-sync-state`; generation 23 added
the sync folder's own birth time, `observation_state.sync_root_birth_time`,
R-6.2.12; generation 24 added `kept_local_folders`, see data-model). The same
transaction prunes `kept_local_folders` rows whose folder the snapshot no
longer shows at its path with the recorded identity. The same
transaction backfills that identity onto baseline rows that lack one (rows
written before baselines recorded identity): a folder needs the same path and
type, a file must also still match the baseline's hash, size and mtime. Without
it a rename of such an item could only propagate as a delete plus a re-upload
(R-2.17.1). The in-memory baseline cache is reloaded when any row changed.
Watch-mode
scoped local observations use store-owned exact helpers instead of an event
journal: exact path reads, upsert rows, exact path deletes, subtree deletes, and
atomic mixed patches for one engine-applied batch. A subtree delete removes the
path itself plus every row below `path/` by a range on the primary key: every
path below p sorts between `p/` and `p0` under BINARY collation, so the delete
seeks the key instead of reading the table, a SQL wildcard character in a name
is no pattern, a sibling such as `p-old` or `p.txt` stays, and non-ASCII names
compare by their bytes (`TestApplyLocalStatePatch_SeeksThePrimaryKey`,
`BenchmarkDeleteLocalStateSubtree`: on 100,000 rows the range removes a folder
of 1,000 rows in 6 ms where a substr() prefix test took 44 ms, and 100
single-file deletes in 12 ms where it took 4.4 s). Every other path-prefix
predicate in the store is the same range (`prefixBounds`, whose upper bound is
the prefix with its last byte raised by one, so a prefix ending in `:twin:`
works as one ending in `/`). An observation commit also lists the shadowed
remote twins, whose marker sits inside the path: the partial index
`idx_remote_state_twin_shadows` (generation 31) holds those rows alone, so
neither that list nor the check for parked rows reads the table, and a
window costs the same however much the drive already holds
(`TestObservationCommit_ScansNoTablePerWindow`,
`BenchmarkCommitObservationWindow` on 100,000 rows: a watch poll's window of
2 items took 17.4 ms with the scans and 0.28 ms without them, a window of 200
new files 30.2 and 13.9 ms).

`observation_state.local_truth_complete` records whether `local_state` is a
complete local mirror. Full local snapshot replacement marks it complete. Dropped
local observation batches, dropped hash requests, watcher errors, and failed
safety scans mark it incomplete, and the log says which, so later stale-work checks know that local absence or presence is not
proof until a full refresh succeeds. Worker-start and admission freshness checks
therefore read this store-owned confidence bit before using `local_state` to
supersede old actions.

Observation-owned durable problems belong to `observation_issues`, not retry
lanes or `block_scopes`. Read-denied subtree boundaries are represented as
observation issue rows tagged with the corresponding `ScopeKey`; later truth
reads derive blocked descendants from those tagged boundary issues instead of a
second durable scope table.

Only observation-owned reconciliation mutates `observation_issues`.
Worker-result handling, held retry release, and held trial release may read
observation facts, but they must not create, clear, or rewrite
`observation_issues`.

Observation-owned reconciliation has one scope of authority: a batch is one
whole observation pass's findings for the issue types it manages, and it
replaces the stored issues of exactly those types.

### Mutation writes

`CommitMutation()` is the successful-execution boundary. It updates `baseline`
and, when needed, keeps `remote_state` aligned with the remote truth implied by
the successful action.

Baseline writes also publish the local filesystem identity observed for the
successful mutation, for directories as well as files: remote folder creates
record the observed local folder's identity, and local folder creates and
downloads stat the entry they just materialized (a failed lookup records "no
identity", never a stale one). Local move detection compares that last-synced
identity to the next `local_state` snapshot; when identity is unavailable, file
moves may fall back to unique content-hash candidates, but directory moves do
not. Move outcomes publish only observed or proven local facts (R-2.17.3).
A folder move commits its whole subtree: `commitMove` re-paths every baseline
row below the old folder path in the same transaction (and, for a
local-origin move that just moved the remote subtree, the `remote_state` rows
too), then rebuilds the baseline cache. A local move also carries the rows
below its source on this computer when that is not where the folder's own row
was (`rowsMadeAtALocalMoveSource`): a folder moved here whose move is undone
for OneDrive's nesting has its row at the path it returns to, and what the
plan made in it first was committed where it sat here. Left there, such a row
put a folder OneDrive made below the folder OneDrive then moved into it, and
that move waited on every pass (planner seeds 4250291 and 3713008,
`TestCommitMutation_LocalMoveCarriesRowsMadeBelowItsSource`,
`TestRunOnce_AFolderMadeInAFolderMovingBackFollowsIt`). Rows below a source
another item has a row at are that item's, and stay. A row that follows its folder can meet
another item's row at its new path: the folder reached the path on both sides
before its own row did, and an item OneDrive made there meanwhile was already
synced. `path` is unique, so one of the two rows goes, in the same transaction
(`dropPathClashesTx`): the item OneDrive holds at the path keeps it, and with
OneDrive's rows naming neither, the row recorded there stays. Dropping a row
deletes nothing on either side; it only lets an item that still exists read as
new. The commit logs each dropped row at Debug. Without the rule the store
refused the folder's re-key on every pass, and all work below the folder with
it (model test seed 360544). Graph and `rename(2)` both move the
subtree, and the planner omits the descendant moves they cover, so descendant
rows left at old paths replanned as moves whose source had vanished and were
superseded on every pass.

The baseline cache is one object for the store's lifetime: watch holds the
pointer `Load` returned at startup, so a full rebuild (`reloadPatchTx`,
used after a folder move or an impossible cache state) refills that object in
place. Swapping in a new object once orphaned watch's pointer, so later commits
never reached it and planning failed with "missing baseline entry for
comparison path", restarting the drive runner. Planning additionally reads its
baseline in the same read transaction as the comparison rows
(`PlanningSnapshot.Baseline`, `ReadPlanningSnapshot`), so a commit landing between the cache and the
snapshot cannot make the two disagree.

Every baseline row is written through one helper, `upsertBaselineRowTx`, whose
`baselineRowArgs` is the single mapping from a `BaselineEntry` to the columns of
`sqlUpsertBaseline`. Outcome commits, local refreshes, placeholder adoption and
the following of an adopted placeholder (pending creates, below) all pass an
entry rather than positional values, so adding a baseline column
changes the statement and that one mapping
(`TestSQLUpsertBaseline_WritesEveryBaselineColumn`,
`TestUpsertBaselineRowTx_RoundTripsEveryColumn`).

That same store boundary also owns publication-only planner actions:

- `ActionBaselineUpdate` publishes an upsert for converged current truth.
  Its item type is the observed remote's, also where the baseline recorded
  another: a folder both sides replaced with the same file is recorded as
  that file, since keeping the folder's type would plan the same update on
  every pass (R-2.17.4,
  `TestRunOnce_AFolderBothSidesReplacedWithTheSameFileConverges`,
  `TestCrashRecovery_AFolderReplacedOnOneDriveWhoseDownloadWasCutConverges`).
  A hash or size the view left unknown is filled from the baseline only when
  the baseline holds the same item type: a folder that replaced a file keeps
  none of the file's content. An observed remote's eTag is recorded even when
  it is empty: the comparison reads the eTag from remote_state, so the
  baseline's in its place would plan the same update on every pass
  (`TestPublicationMutation_RecordsTheObservedItem`).
- `ActionCleanup` publishes a delete for baseline rows absent from both current
  snapshots.

### Outcome writes

A remote move writes the item's new path to `remote_state` and, for a file, the
eTag the move gave it (`MovedETag`), because OneDrive's change list reports the
move only at a later poll. With the eTag from before the move in the row, the
file's next upload, move or delete is planned against it, found stale by the
live check and superseded on every pass until that poll. An outcome without a
`MovedETag` leaves the stored one.

The target store API persists three durable control authorities:

- `observation_issues` for durable current-truth/content problems
- `retry_work` for exact delayed work
- `block_scopes` for shared blockers and trial timing, plus
  `slow_start_threshold`, the release ramp's memory of where the last 429
  stopped it (sync-engine.md "Release ramps", R-6.8.24): a one-shot pass and
  a restart rebuild the runtime from this row, so the memory lives here

Supporting outcome mutations should stay separate by owner:

- observation-findings reconciliation that replaces the stored issues of the
  batch's managed issue types in one transaction
- exact retry-work upsert/delete helpers
- retry-work rearm helpers that reschedule exact held work without inventing
  new planning or observation authority
- scope release/discard/extend helpers that mutate `block_scopes` and linked
  blocked `retry_work` in one transaction. Release is by explicit rows
  (`ReleaseScopeWork`): the engine names the blocked rows of one ramp batch
  in its held order (the store has no held-order column, and blocked rows all
  carry `next_retry_at = 0`, so there is nothing store-side to order by);
  the store marks exactly those rows ready now and deletes the scope row in
  the same transaction when no blocked row remains under it, so a
  probationary scope is never persisted without blocked work (R-6.8.24). It
  returns the rows it released, as they are afterwards, beside whether the
  scope row went. A discard (`DiscardScope`) deletes the rows blocked under
  the scope, then the scope row, and returns the deleted keys; a row that only
  names the scope (released work, or work that recorded it as evidence) keeps
  its attempt count and next retry time. `ClearBlockedRetryWork` reports
  whether it deleted a row. The engine's retry cache is written from these
  results alone (`engine_retry_work.go`, sync-engine.md)
- retry-resolution helpers that delete exact `retry_work` and return the
  resolved `retry_work` row for engine-owned cleanup decisions

`retry_work` is the single durable lane for exact pending roots regardless of
whether their next execution boundary is worker-side I/O or the engine-owned
publication-drain stage. The store does not split publication retries into a
second durable table. Admission, completion, held-release, and
direct permission handlers all act on that same durable lane; the store owns
the rows, while the engine owns the policy around them. Delayed exact retries
and blocked scope retries now use separate store helpers, but they still land
in the same `retry_work` table shape. Blocked rows are canonicalized
engine-side: all runtime paths persist `blocked=true`, the exact `scope_key`,
and the next due retry/trial time. Condition family, HTTP status, and error
text remain runtime/log concerns instead of durable retry-row columns.
Current-truth loading, planner-input loading, and dry-run scratch preparation
for that policy live in `engine_current_plan.go`, while startup/runtime
reconcile and admission live in `engine_startup.go` and
`engine_runtime_start.go`. Dry-run scratch preparation uses a temporary
`SyncStore` seeded from committed truth and removes its temporary directory
after planning. Dry-run engine startup uses the normal durable sync-store open
path, so schema creation, observation-state materialization, and close-time WAL
checkpointing remain normal operational side effects. Generic checkpointing is
WAL-only; semantic cleanup for observation issues, retry work, or block scopes
belongs to the reconciliation helpers that own those rows. `Close` runs its
checkpoint detached from the caller's cancellation (a close during shutdown
still checkpoints) and bounded by `StoreCloseCheckpointTimeout` (10 s), so
callers pass their context as it is and a disk that stopped answering cannot
hold a close forever; the watch control plane's engine close bound is that
bound plus 5 s. A checkpoint that fails on close is said once at Warn, and
the close goes on; a second close does nothing
(`TestSyncStore_CloseSaysAFailedCheckpointAtWarn`,
`TestSyncStore_SecondCloseDoesNothing`).

The store does not own a mixed failure table, failure-role transitions,
timer-time stale-row cleanup, or a store-owned grouped condition projection.

Within that observation-findings boundary, pure reconciliation policy stays
separate from SQLite mutation. The store computes the exact observation issue
upserts and deletes to reconcile in a deterministic helper, then applies that
plan inside one transaction. SQLite helpers do not own the policy for what a
batch manages, and they do not re-infer managed issue types from
`ObservationFindingsBatch` during apply. That policy should read as explicit
set reconciliation: current managed observation issues, desired managed
observation issues, exact deletes, exact upserts. The key used for those exact
deletes is the same managed issue identity used on both the current and
desired sides; the store does not need a second delete-only shape to express
it. The same helper (`buildObservationReconcilePlan`) refuses a batch that
reports an issue of a type it does not manage, before anything is written and
with an error naming the type and the path: a batch deletes only rows of its
managed types, so such a row would outlive every later batch that stops
reporting it. Every production batch satisfies the rule (the local batch
manages every type a local scan reports, the remote batch reports only
`remote_read_denied` or `remote_root_not_found`, both of which it manages),
so the refusal marks a constructor
bug rather than an input the store tolerates.

Derived truth inspection stays read-only and authority-based. Observation-owned
boundary issues tagged with read-scope keys suppress descendant truth through
`syncdomain.NewTruthAvailabilityIndex`; timed `block_scopes` for write blockers do not change
truth availability on their own.

`observation_issues.issue_type` and `retry_work.condition_type` hold an
`IssueType` (sync-domain.md), and the store is where it meets its stored
string. A read parses the stored value (`ParseIssueType`): a value no member
has, an empty `issue_type` included, fails the read naming the row, because
truth availability has no verdict for it and guessing one could read a path
as absent; an empty `condition_type` is a transient failure and reads as no
condition. A write refuses the same values, so a row the read would refuse is
never written. What an issue says about truth is one exhaustive switch,
`truthVerdictForIssueType` (`domain_truth_status.go`), read through
`ObservationIssueBlocksLocalTruth` and `observationIssueBlocksRemoteTruth`:
every member has a stated verdict on the local and the OneDrive side of its
path, and on OneDrive's side of everything beneath it (only `remote_name_twin`
bounds a subtree by its type; the other subtree boundaries are read scope
keys). A value outside the enum, which only a programming error can produce
once the store has refused it, is unavailable truth on both sides of its path
rather than "not blocking"; until 2026-11-11 remote truth was two equality
tests, so such a value left OneDrive's side readable. It bounds no subtree,
since nothing says what it would cover.

### Admin writes

Administrative write helpers are split by authority:

- store compatibility helpers diagnose incompatible DBs
- `store_reset.go` owns explicit delete-and-recreate reset, the rebind's
  identity clear and `drive forget-mount`'s removal of one recorded mount point
  (`ForgetMountBoundary`, with `ReadMountBoundaries` its read-only listing;
  R-6.2.18, `TestForgetMountBoundary_ForgetsOneRecordAndNothingElse`)

### Pending creates

`local_move_intents` (generation 30, `store_local_move_intents.go`) holds
the local file moves between their record and their end: old and new stored
path, written before the rename and deleted once the old name is gone. One
that outlives its move names an old name the move could not remove; the
planner-visible local rows leave that path out while it has no baseline row
(`sqlHideLocalMoveLeftovers`), and the engine's next start settles it
(sync-execution.md, R-2.12.9).

A new file is created as an empty item first and filled by ID second; until
the content commits, that empty item is a real OneDrive file (and a
path-routed upload session makes one too, L-34). Seen by the next pass without
memory of who made it, it was a create_conflict: the user's file was renamed
to a conflict copy and the empty file downloaded. `pending_creates`
(generation 18, keyed by path since generation 27, `store_pending_creates.go`)
is that memory: the executor records the intent at the path before the
request that creates the item, and the item ID before the
first content byte is sent. One rule holds for a row's whole life: it ends
at the first moment its file can no longer receive this client's upload, and
no remote change is ever swallowed, and no item adopted, because a row
exists. The comment block at the top of `store_pending_creates.go` lists
every way a row is written and every way it ends. A removed shared folder's
store is the one that is deleted with rows left in it: `ReadUnfinishedCreates`
names the empty files they stand for first, and leaves out a file that was
empty here too, whose empty file on OneDrive may be the whole file
(`TestReadUnfinishedCreates`). A row whose item was only met at the path, not
named by the create's answer, says so (`item_claimed`,
`TestReadUnfinishedCreates_LeavesOutAnItemOnlyFoundAtThePath`): sync may
fill that file, but nothing proves that this client made it, so it is left
out too and stays with the people who share the folder. The intent is what
survives a process dying with the creating request in flight (live,
2026-11-01: OneDrive created the empty
item two seconds after the kill, so no hook recorded it): an empty file
observed at the intended path within `PendingCreateIntentTTL` (72 h) is
claimed as the placeholder, `claimIntendedPlaceholderTx`, and adopted like a
recorded one; content at the path, an expired intent, or an empty file the
baseline already holds drops the intent. The last is a zero-byte file whose
create completed (it never runs the hook) while its intent outlived it,
canceled as it succeeded or with a failed clear; claimed, the record named a
file that stays empty and was never dropped
(`TestCommitObservation_IntentDoesNotClaimAFileTheBaselineHolds`). A
folder's deletion observed at the path neither claims nor drops the intent:
sync deletes a folder on OneDrive before it creates the file that replaced
it here, and the delta that follows reports both, in either order; dropped on
the folder's tombstone, the intent left the file's empty item to read as
someone else's, a conflict copy of the user's file and the empty one
downloaded in its place (`TestCommitObservation_AFolderDeletedAtThePathKeepsTheIntent`,
chaos seed 63). So does a file's deletion there
(`observationLeavesIntent`): a file deleted on OneDrive and edited here is
uploaded again at its path, or the client's own delete echoes at the path its
folder has since moved to, and after a crash that deletion arrives with the
new empty item
(`TestCommitObservation_AFileDeletedAtThePathKeepsTheIntent`,
`TestCrash_ReuploadOfADeletedFileKeepsItsNameWhenTheDeleteIsReportedAfterTheCrash`).
An attempt known to have created nothing clears the intent, unless an earlier
attempt left a fresh intent without an item at the path before it: that
attempt's outcome is still unknown, so a refusal short of a 409 keeps it
(`TestUploadNewFile_RefusedRetryKeepsTheIntentOfAnEarlierLostCreate`). An attempt that was
canceled, or whose create ended without an answer
(`graph.ErrCreateOutcomeUnknown`), is not known to: its create may have
landed or may still land, so the intent is kept. An attempt that succeeded
clears its intent even when a shutdown canceled it as it finished, on a
context detached from the action's and bounded by `OutcomeCommitTimeout`:
kept, the intent of a zero-byte file (which runs no create hook) outlived a
file that was already synced
(`TestUploadNewFile_ZeroByteCreateLeavesNoPendingRow`). The runtime-state
step that follows planning prunes what no create, upload or observation
needs any more (`PrunePendingCreates`, one transaction), told by its caller
what the pass observed before it planned (`PassObservation`):

- after any plan, every intent past the TTL;
- after a pass that observed OneDrive and then the local tree (a one-shot
  sync, a watch bootstrap), also every intent whose path a complete local
  scan (`local_truth_complete`) visits and finds empty, with local and
  remote truth both available there. That pass's remote observation ran
  first and claimed the empty file of every create that had landed, so an
  intent still without an item is one whose create never reached OneDrive,
  and the user renamed or deleted the file. Nothing retries it, and the
  intent stayed for good, able to claim an empty file a stranger made at
  that path, which the next pass then deleted (model test, chaos seeds 9
  and 11);
- after any plan, the row naming an item whose baseline row records empty
  content on both sides and whose path the local tree holds as an empty file:
  an adopted placeholder whose local file is empty too plans nothing and
  commits nothing, so its row stayed for good and absorbed every later move
  of the item's eTag as the placeholder following it. Nothing is left to
  upload, and an echo of an empty file is no change
  (`TestPrunePendingCreates_DropsTheRecordOfASettledEmptyPlaceholder`,
  `TestRunOnce_AdoptedPlaceholderWithAnEmptyLocalFileLosesItsRecord`);
- after any plan, the row naming an item at a path the full local scan does
  not visit (the content filter hides it, a shortcut root reserves it): this
  engine plans nothing there, so no upload goes into the item. Every such
  row ends in this step, whether or not observation adopted its item
  (`TestPrunePendingCreates_DropsTheRecordOfAnItemAtAPathTheScanDoesNotVisit`;
  end to end, `TestRunOnce_PlaceholderAtAPathTheFilterHidesLosesItsRecord`).
  The commit that removes an adopted item's hidden baseline row would end
  that row too, but this step runs before the plan executes. An intent there
  is kept: it names no item, and its TTL ends it.

The prune never runs while an upload of the engine is in flight: a one-shot
pass prunes before it executes its plan, and a watch replan waits until no
action is running
(`TestWatch_ReplanWaitsWhileAnUploadRunsBeforeItPrunesPendingCreates`).

A watch replan refreshes the local tree only and plans on the OneDrive
changes the observers committed before it, so its prune keeps a fresh intent
whose file is gone: a create whose answer was lost may have landed without a
change batch showing it yet, and dropped at that point its empty file would
have been downloaded as a stranger's. The batch that shows it claims it, and
the next replan deletes the placeholder. An intent whose create never landed
goes once a remote poll that began after the last create attempt at its path
ended has been applied without claiming it, a poll that returned no items
included ([sync-engine.md](sync-engine.md), `watchCreateAttempts`;
`DropGoneCreateIntentsAt` judges such a path as after a pass that observed
OneDrive first), at the next start, or once it expires. That record of
attempts is held in memory by the watch loop, so the row has no column for
it; after a restart the start pass judges older intents. A path the content
filter hides or a shortcut root reserves, a read boundary on either side or
another issue that blocks truth, and suspect local truth also keep the
intent: absence there proves nothing. A create that lands after its intent
was dropped (its change shows only in a later poll) reads as an empty remote
file and is downloaded, the lesser harm
(`TestPruneAbandonedCreateIntents_DropsWhatNoCreateWillClaim`,
`TestRunOnce_CreateIntentOfAFileRenamedAwayIsDropped`,
`TestRunOnce_EmptyItemOfAKilledCreateWhoseFileWasDeletedIsRemoved`,
`TestWatchRuntime_ReplanKeepsAFreshCreateIntentForTheBatchThatShowsItsFile`,
`TestWatch_FreshIntentOfAGoneFileIsDroppedAfterTheNextRemotePoll`;
`TestCommitObservation_IntentClaimsTheEmptyFileACrashLeftUnrecorded`,
`TestCommitObservation_IntentDoesNotClaimContentOrOutliveItsTTL`,
`TestPendingCreateIntent_ClearedWhenNothingWasCreatedAndKeepsAKnownItem`,
`TestRunOnce_EmptyItemACrashLeftUnrecordedIsFinishedNotConflicted`,
`TestRunOnce_CreateWhoseAnswerWasLostFinishesIntoItsOwnEmptyFile`, and the
`upload.created_unrecorded` crash point). The intent survives a power loss:
the store commits in WAL mode with `synchronous(FULL)`. A loss that also
takes committed WAL frames (a disk that never honored the fsyncs, a copy
restored without the WAL) takes the intent too, and then nothing tells the
empty item from another client's empty file: the restart meets two files
created at one name and keeps both (R-2.3.5), the local file renamed to a
conflict copy and the empty item downloaded at the path, the same lesser
harm with nothing lost. When the cut upload was a conflict copy's own, that
empty file carries the copy's name
(`TestCrashRecovery_ConflictCopyWhoseUploadWasCutAfterTheCreate`).
The executor is the second place
that claims on an intent, with the same freshness test
(`PendingCreate.IntentIsFresh`, which the prune asks too) and no schema of
its own: a
retry of the create that gets 409, at a path that held an intent without an
item before the retry and within the same 72 h, records the file of exactly
that name, live and empty, with `RecordPendingCreate` and uploads into it by
ID with If-Match ([sync-execution.md](sync-execution.md),
`TestUploadNewFile_CreateWhoseAnswerWasLostIsFinishedByTheRetry`). A 409
without such an intent claims nothing
(`TestUploadNewFile_ConflictNeverClaimsAFileThatIsNotItsOwnEmptyCreate`). The observation commit then classifies an observed item with a record:
still empty and not synced, it is adopted as a baseline row whose local side
is the empty content, so the planner uploads by ID with If-Match, or deletes
the placeholder with If-Match when the local file is gone; still empty after
the upload committed (a delta page captured mid-upload), it is stale and not
recorded as a remote change; content or a delete drops the record (R-5.6.15,
`TestCommitObservation_OwnPlaceholderIsAdoptedAsEmptySyncedContent`,
`TestCommitObservation_PlaceholderWhoseETagMovedWithoutContentIsStillAdopted`,
`TestCommitObservation_PlaceholderStateSeenAfterTheCommitIsNotARemoteChange`,
`TestRunOnce_InterruptedCreateFinishesIntoItsOwnPlaceholder`). The item ID
and its emptiness identify the placeholder, not the creation eTag: opening
and canceling an upload session on the empty item moves its eTag without
content (live, e2e `TestE2E_SyncWatch_FileModification`), and matching on it
dropped the record, so every retry of the create got 409 and upload-only
mode never delivered the file. For the same reason an already adopted
placeholder that is still empty at its path is observed with
`followAdoptedPlaceholderTx`: its baseline row takes the observed eTag and
modification time and keeps its "synced empty content" facts. Where neither
side has a hash (zero-byte files on Business) those two are all the remote
comparison has, and a moved eTag with the local file changed read as an
edit on both sides, a conflict copy of the user's file plus a download of
the empty one
(`TestCommitObservation_AdoptedHashlessPlaceholderWithMovedETagIsNotAConflict`).
Stale, adopt and follow read the item as still empty, which takes a known
size of zero. An observation whose size Graph did not report (R-2.4.16)
arrives as size 0 and says nothing about emptiness: it is observed like any
item, nothing is adopted, followed or swallowed as a stale echo, and the
record stays for an observation that knows (`placeholderSizeUnknown`;
`TestCommitObservation_AdoptedPlaceholderOfUnknownSizeIsNotFollowed`,
`TestCommitObservation_UnknownSizeOfAPendingItemIsNotAStaleEcho`,
`TestCommitObservation_UnknownSizeOfAPendingItemIsNotAdopted`). An adopted
placeholder renamed or moved online while still empty takes its record to
its new path: left at the old path, the record was found by a later create
there that met 409, which uploaded into the item at its new path; dropped,
the stale-echo rule above would be lost for an upload by ID into the item
already on its way, whose If-Match is checked when its session opens and not
by every fragment. A path that already holds another record keeps that one,
and the moved record ends rather than stay at the path its item left: two
records never name one item (`movePendingCreateOfItemTx`;
`TestCommitObservation_AdoptedPlaceholderRenamedWhileEmptyTakesItsRecordAlong`,
`TestCommitObservation_AdoptedPlaceholderRenamedOntoARecordedPathLeavesNoRecordBehind`).
An adopted placeholder renamed online whose eTag and modification time moved
with the rename, on a drive that gives empty files no hash, is planned as the
rename it is, and the user's file goes into it by ID without a conflict copy
(`TestRunOnce_AdoptedHashlessPlaceholderRenamedOnlineIsFinishedWithoutAConflict`).
Adopted and followed rows are put into the in-memory baseline after the
commit.

Outside observation and the prune, a row ends or moves in the transaction
that commits an outcome (`CommitMutation`, `settlePendingCreatesTx`, before
the commit's crash point, so recovery from a kill mid-create is untouched).
A file outcome whose committed remote content is empty (a zero-byte create,
an empty file uploaded into a placeholder, an empty file downloaded or found
equal) drops the row at its path and the row naming its item: a zero-byte
create that watch observation claimed before the attempt cleared its intent
otherwise kept a row naming the item for good, and a later change of the
file on OneDrive was absorbed as the placeholder following its eTag
(`TestUploadNewFile_ZeroByteCreateClaimedByTheObserverLeavesNoPendingRow`,
`TestRunOnce_ClaimedZeroByteFileThenRemoteMtimeChangeIsARemoteChange`). An
outcome that removes an item from the baseline (a delete on either side,
another item's row taking the path) drops the row naming that item
(`TestCommitMutation_DeleteOutcomeDropsTheRecordOfItsItem`). An outcome that
commits content keeps its row for the stale echo until observation sees the
content (`TestCommitMutation_UploadWithContentKeepsTheRecordForItsEcho`). A
move takes the row naming its item to the item's new path, and a folder move
every row below the folder's previous baseline path, as it re-paths the
baseline (`movePendingCreatesTx`): the placeholder can still receive the
upload, and only there. Left at the old path, the row was found by a create
there that met 409, which uploaded into the item at its new path. A new path
that already holds a row keeps it, and the moved row ends, with one
exception: a row naming an item the move displaces from the baseline is
dropped first, so the moved row takes the path
(`TestCommitMutation_MoveOutcomeTakesTheRecordOfItsItemAlong`, which has a
case for each). The attempt
itself drops the record of an item the cleanup after its failure reported
removed (`graph.CreatedItemError.Removed`, `ForgetRemovedPlaceholder`, on a
detached bounded context; `TestUploadNewFile_RemovedPlaceholderLeavesNoRecord`).

A baseline row at the
placeholder's path whose item OneDrive no longer holds there (deleted, or
moved away, often in the same window: a folder replaced by a file, a file
renamed online while edited here) does not block adoption: the create could
only succeed because OneDrive had freed the name, so that row is dropped and
the item, if it lives on elsewhere, reads as a new remote item
(`TestCommitObservation_PlaceholderReplacesTheBaselineOfAnItemOneDriveDeleted`,
`TestCommitObservation_PlaceholderReplacesTheBaselineOfAnItemMovedAway`,
`TestCommitObservation_PlaceholderDoesNotDisplaceALiveBaselineItem`). The
record naming that item goes with its row: kept, it named an item without a
baseline row, which the next observation would adopt at its new path as an
untouched placeholder, and with no local file there the plan would delete it
online
(`TestCommitObservation_APlaceholderTakingAFreedPathEndsTheRecordOfTheItemThatLeftIt`).

### Remote twins

`remote_state.path` is unique, and stored paths are NFC, but OneDrive keeps
some canonically equivalent siblings as distinct items (live probe L-33:
U+FB2A next to U+05E9 U+05C1, U+1F71 next to U+03AC). The second such item
used to fail the observation commit with "UNIQUE constraint failed:
remote_state.path", and every retry of the drive with it. Now the first item
to hold a path keeps it and every other twin is stored at a shadow path below
it, `P/:twin:<itemID>` (':' cannot occur in a stored name), with its subtree
placed under the shadow through the observed parent ID
(`store_remote_twins.go`). Each commit recomputes a `remote_name_twin`
observation issue for every such P; the issue blocks remote truth for P and
its subtree, so neither twin syncs and a baselined holder keeps its baseline
(no local delete is derived). When the holder is deleted or moves away, the
lowest-ID twin is promoted to P with its subtree; a twin renamed to a distinct
name simply moves there. A delete a live read proved (`ForgetRemoteItem`) does
the same as one OneDrive reported (R-2.12.6,
`TestCommitObservation_RemoteTwinsInOneBatchDoNotFailTheCommit`,
`TestCommitObservation_RemoteTwinRecoversWhenOneIsDeletedOrRenamed`,
`TestRunOnce_RemoteTwinsAreHeldAndTheDriveKeepsSyncing`). Insert and update
failures name the item ID and path.

### One window, one set of facts

Twins must be real: two items that still claim one stored path once the
whole window is applied. Applied item by item, a window made ordinary moves
look like twins whenever the newcomer arrived before its path's occupant left
(a swap, save-as-new-then-rename, delete and re-create across pages, or a full
rescan's orphan delete synthesized after the replacement), and every such
window warned the user about "two items". A tombstone applied before a move
out of the deleted folder also took the moved folder's unreported children
with the folder's subtree delete, and those files then read as deleted on
OneDrive. `applyObservationWindowTx` (R-2.12.7) therefore:

1. keeps only the last observation of each item (each is a full snapshot);
2. parks every live item whose row holds a real path other than the one it
   is reported at at `:park:<itemID>`, subtree included (shadowed twins hold
   no real path and are not parked);
3. applies tombstones and orphan deletes, then live items, folders above
   others first and otherwise in window order (`parentsFirst`), so a moved
   folder places the rows it carries before anything new lands below it: the
   row of a file moved into a folder OneDrive then deleted, which the window
   never names, is one of them, and the file that took its name waits as a
   twin until the full check the delete brings forward (R-2.17.2) instead of
   failing the commit
   (`TestRunOnce_AFileSwappedIntoADeletedFolderDoesNotStopTheDrive`);
4. returns any parked row the window did not place to its old path,
   re-rooted under the current path of its nearest parked ancestor (old paths
   are read before anything is parked, so a child carried along by its
   parked folder records its real path), offers every path parking freed to
   a twin shadowed at it, and fails the transaction if any `:park:` path is
   left (`requireNoParkedRemoteRowsTx`).

A newcomer whose path is still held after step 3's predecessors is a real
twin and takes the twin path above. The spec's alternative, deleting a row
outside the window that holds a newcomer's path as stale, was not taken: a
genuine canonically equivalent twin is exactly such a row, and deleting it
would read as a remote delete and plan a local one.

## Read Responsibilities

Read-only store helpers are intentionally narrow:

- raw/narrow reads for `remote_state`, `local_state`, `baseline`,
  `observation_state`
- raw/narrow reads for `observation_issues`
- raw/narrow reads for `retry_work`
- raw/narrow reads for `block_scopes`
- derived read helpers that compose only those durable authorities into
  query-scoped debug views such as per-path truth availability

`remote_state` reads return the durable per-row `drive_id` from the table
itself. Fallback content drive IDs exist only for empty stores or absent per-row
durable state and must not overwrite a stored row owner on read.

`remote_state` intentionally does not persist remote parent ancestry. Sparse
path recovery during observation still uses baseline parent context, and
successful execution reconstructs outcome parent IDs from live Graph results or
baseline path resolution before baseline publication.

`status` composes directly from those authorities plus counts derived from
`baseline` and `remote_state`. The store must not own grouping or rendering
policy for `status` or watch summaries, and it keeps no last-sync history table.
Shared condition-family grouping and ordering belong to
`internal/sync/syncdomain/condition_keys.go`, while raw grouped projection over durable
authorities belongs to `internal/sync/syncstore/condition_projection.go`; neither
responsibility belongs to store query helpers.
Store maintenance must also keep `block_scopes` honest:

- timed scopes may exist only while blocked `retry_work` still exists for the
  same `scope_key`
- no persisted scope row may be orphaned from blocked `retry_work`; if blocked
  work no longer references the `scope_key`, the row is durable garbage and
  invariant checks must fail loudly

That liveness rule is shared with engine startup normalization and runtime
scope release/rearm handling. The store does not invent a separate notion of
when an empty timed scope may survive; it applies the same "blocked work or
discard" policy the engine uses during normal current-plan build/runtime-state
reconcile.

Pruning an empty scope removes only the scope row. Ready `retry_work` that no
longer depends on that scope must survive pruning; only explicit discard of a
still-blocked scope may delete the blocked work under it.

`block_scopes` persists only:

- `scope_key`
- `trial_interval`
- `next_trial_at`

`scope_key` remains the durable identity used by `retry_work`, while in-memory
scope semantics are reconstructed from `DescribeScopeKey` during read/write
validation. The shared raw block-scope read path therefore validates the
durable key once and returns a canonical `BlockScope` shape without storing a
second copy of parsed metadata in SQLite.

`ScopeKey.PersistsInBlockScopes()` is the single sync-domain rule for whether a
scope belongs in `block_scopes`. Timed blocked-work scopes persist there;
observation-owned read boundaries do not.

`observation_state` persists the restart-safe next full-remote refresh deadline
and local-truth confidence, not the runtime mode that produced the remote
deadline. Runtime decides whether the current observation path is delta-based or
enumerate-only and then stores the next due time accordingly. When watch mode
shortens that persisted deadline after startup, the same watch step must rearm
the live timer immediately so the process does not keep sleeping on the
superseded later deadline.

`retry_work` stores only exact held roots. Dependents blocked behind those
roots remain dependency state in the current runtime; they are not persisted as
cascade retry rows.

That exact-root rule includes publication-only actions such as
`ActionBaselineUpdate` and `ActionCleanup`. They may persist in `retry_work`, but
their retry still re-enters the engine-owned publication-drain stage rather
than worker dispatch.

Read-denied subtree boundaries do not persist as `block_scopes`. They remain
tagged on `observation_issues` via `ScopeKey`, and truth-status reads derive
blocked descendants from those boundary facts.

`store_inspect.go` owns one read-side shape: `DriveStatusSnapshot`, the raw
durable authorities used by `status` and watch. Truth availability over
requested paths is derived from `observation_issues` and their boundary-tagged
`ScopeKey` facts by `syncdomain.NewTruthAvailabilityIndex`, without materializing
fake durable descendant rows.

The inspector opens the store `mode=ro` and `query_only` and takes no lock: a
reader runs beside a live engine. Every writer outside an engine holds the
store lock first (sync-engine.md, Sync root and store ownership).

`DriveStatusSnapshot.RemoteDriftItems` (status "Remote changes") uses the
content test of the planner's `remote_changed`, one SQL text both queries hold
(`sqlRemoteContentChanged` in `sqlite_compare.go`): folders differ only by path
or type, and a file by its hash when both sides have one, else by a size both
know, its mtime when neither has a hash, and its eTag. Baseline stores no folder mtime, so comparing folder times counted every
remote folder as drift on a converged drive (R-2.10.48). The rows are read,
not counted, and `ReadDriveStatusSnapshot` keeps those the drive's
`ContentFilterConfig` makes `Visible`, the test `store_planner_visible.go`
applies to the planner's rows: a drive limited by `included_dirs` observes the
whole account's change list, and counting it all reported thousands of pending
remote changes forever (`TestReadDriveStatusSnapshot_RemoteDriftCountsOnlyTheSyncScope`).

`DriveStatusSnapshot.LocalDriftItems` (status "Local changes") is the local
half, on the planner's `local_changed` test (`sqlLocalContentChanged`): a `local_state` row without a
baseline row, a baseline row without a `local_state` row, a type change, or a
file whose hash differs (size and mtime decide only when neither side has a
hash); folders differ by presence or type alone and the root row is not an
item. In watch mode `local_state` is live truth, so an edit counts from the
moment the observer commits it until its upload lands, and the drive is
`syncing` or `pending` rather than `up_to_date` while the engine still owes a
plan or a transfer for it (R-2.10.50). Without it, 300 committed edits whose
plan a livelocked watch loop never dispatched would read as "Up to date" for an hour
(`TestReadDriveStatusSnapshot_LocalDriftUsesPlannerContentTest`).

`ReadDriveStatusSnapshot` reads the whole snapshot in one read
transaction, so a writer that commits between two of its queries is seen in
full or not at all, never as an issue without the retry row committed with it
(`TestReadDriveStatusSnapshot_AWriteBetweenItsReadsIsNotSeenHalf`).
`sqlListRetryWorkRetrying` is the one definition of "Retrying": unblocked rows
no user-clearable condition refused, with at least three attempts, and
`RetryingItems` is the number of rows it lists
(`TestReadDriveStatusSnapshot_RetryingIgnoresBlockedAndLowAttemptRows`).
`SyncedFileCount`, the number a rebind of the sync folder asks to confirm, is
one count of the baseline and reads nothing else of the store
(`TestSyncedFileCount_ReadsTheBaselineAlone`).

Unresolved work: `DriveStatusSnapshot.UnsyncedIssueCount`
(`condition_projection.go`) counts the observation issues in a snapshot that
keep a file unsynced: an issue counts when `status` lists it
(`storedConditionListed`, the filter `ProjectStoredConditionGroups` applies)
and its type leaves a file unsynced (`IssueTypeLeavesFileUnsynced`,
sync-domain.md). Retry work is not read, because every retry row a live pass
leaves belongs to an action of that pass's plan, which the run already counts
as failed or left; held deletes are a deliberate hold and are not read either.
`DriveStatusSnapshot.InterruptedRemovalCount` counts the listed
`local_interrupted_removal` issues the same way, for
`Report.InterruptedRemovals`. The engine reads both at the end of a one-shot
run, for the exit status and for a removed shared folder's final drain
(sync-engine.md, A One-Shot Sync Reports What It Left, R-6.6.28,
`TestDriveStatusSnapshot_UnsyncedIssueCountIsWhatStatusListsLessDeliberateHolds`).

A snapshot commit reports whether its findings batch
left a different persisted issue set (a finding appeared, cleared, or changed
type or scope); the watch loop replans on that report and not on the
re-report every full scan makes of a persistent finding (R-2.8.21,
`TestBuildObservationReconcilePlan_ReportsChangeOnlyWhenTheIssueSetDiffers`).

A folder's item ID is the one folder fact that is not content but must still
reach the baseline: `metadata_drift` is 1 for a folder present on all three
sides whose remote item ID differs from the baseline's, so an `unchanged`
folder becomes a publication-only `baseline_update` that rebinds it, and
`commitUpsert` moves the children's `parent_id` from the dead item to the new
one (R-2.10.49); the baseline cache is rebuilt after such a rebind so cached
children carry the new parent too. Without it, uploads into a folder deleted and re-created
online targeted the dead ID forever. A folder missing locally whose remote ID
changed is still classified by `remote_changed`, which ignores folder IDs;
that case belongs to the comparison-facts work, not this rule.

## State-DB Diagnosis And Reset

Two store-owned helpers isolate DB lifecycle policy:

- `store_compatibility.go` opens an existing DB, classifies unreadable or
  unsupported stores, and returns typed incompatible-store errors. The one
  store it changes is one an older version wrote: `schema.go` reads the
  generation marker before it compares the shape (`refuseOtherStoreGeneration`,
  a `storeGenerationError` that knows which side of the current generation it
  is on), and an older one is rebuilt in place, its family deleted the
  database last and a canonical store bootstrapped, while the engine holds the
  store lock (R-2.5.9). The state is a cache of local and remote truth and a
  store without a baseline plans no delete (`sync-planning.md`, "No
  baseline"), so this is the reset `drive reset-sync-state` does, run when no
  version could still use the old store. A newer store is refused unmodified
  with the `newer_version` reason: rebuilding it would throw away the newer
  version's state each time an older binary started, which is what two
  installs of different versions taking turns at one binary path do. A store
  without a readable marker, or with another shape at the current generation
  (a build that changed the schema without a new generation), names no
  version, so it stays refused for an explicit reset. A rebuild whose delete
  fails returns that failure as an ordinary startup error and keeps the older
  store for the next start; a reset would fail the same way.
  `readWithInspector` applies the same generation rule before any read
  (`refuseInspectedStoreFromAnotherVersion`): a store another version wrote
  is a typed refusal with the `older_version` or `newer_version` reason, so
  `status` names it instead of failing on a column it does not know. The
  inspector never rebuilds. `schema_test.go` records the canonical schema's
  fingerprint per generation, so a schema change that does not raise
  `currentSyncStoreGeneration` fails its test: a changed schema under an old
  generation is the one store neither side can name.
  After a successful open it runs `PRAGMA quick_check`; a finding other than
  `ok`, or `SQLITE_CORRUPT` while the schema is read, is the `corrupt` reason
  with the same reset guidance (R-2.5.8). A damaged `remote_state` b-tree can
  hide rows, and a hidden row reads as a remote delete, so startup refuses the
  DB instead of planning from it. `quick_check` skips `integrity_check`'s
  index cross-check, which keeps it linear and cheap enough for every open.
  Only damage is `corrupt`: a check that fails for another reason (a
  canceled context, `SQLITE_BUSY`, an I/O or scan error) is an ordinary
  startup failure, never a reason to reset (`integrityCheckFailure`). Only an
  existing store is incompatible, and a family file that cannot be checked
  (permission denied, an I/O error) is an error, never absent
  (`StateDBFamilyExists`)
- `store_reset.go` deletes one drive's DB file family and recreates a fresh
  canonical DB in place. The family is `config.StateDBFamily` (config owns it
  with the state DB paths, so its own discovery uses the same list): the
  `-wal`, `-shm` and `-journal` sidecars, then the database, last. Every
  delete of a store (reset, purge, a shortcut child's cleanup) takes all of
  them in that order. The database goes last so that a delete cut short leaves
  a store the rerun still finds and finishes. All of them go because SQLite
  pairs a write-ahead log with a database by file name alone: a log beside a
  database that did not write it is replayed into it. A log left alone is
  deleted when a database is created at that name, so a store created where
  sidecars remained starts empty
  (`TestStateDBFamily_SQLitePairsALogWithADatabaseByNameAlone`). The callers
  hold the store's offline-change lock (`LockDriveForOfflineChange`)
  (`TestRemoveStateDBFiles_RemovesALeftoverJournal`)

Engine startup may use the diagnosis helper, but it must not call the
destructive reset helper automatically. The explicit CLI reset command owns the
delete-and-recreate action.

## Baseline Cache

`SyncStore` maintains an in-memory baseline cache as a rebuildable
optimization. If the store detects impossible cache state, it drops and reloads
from SQLite instead of creating a second authority.

The cache (`baselineCache`, `baseline_cache.go`) is the only writable
baseline in memory, and only the store writes it: its indexes and its `put`,
`delete` and `swap` are unexported. `Load` hands every run the same cache as a
`syncdomain.BaselineView`, whose lookups return entries by value, so no holder
can change an entry another holder reads, and a commit never rewrites a value a
reader already has. A reload swaps the indexes in place, because watch holds
its startup view for the whole run
(`TestCommitMutation_FolderMoveKeepsHeldBaselineViewCurrent`).
`loadBaselineWithRunner` returns an immutable `syncdomain.BaselineSnapshot` of
the rows a transaction sees.

Nothing that can fail follows `COMMIT`. Each writing transaction decides
what the cache must change (`baselineCachePatch`) inside the transaction:
one entry put or deleted, or, after a folder move, a folder rebind, a
forgotten reupload subtree or an identity backfill, a rebuild read through
the transaction itself. After `COMMIT` the patch is applied, which cannot
fail, so an error from `CommitMutation`, `CommitObservation` or
`CommitLocalSnapshot` always means nothing was committed
(`TestFault_FolderMoveCacheReloadFailureCommitsNothing`,
`TestCommitMutation_UnknownActionChangesNeitherDatabaseNorCache`).
`CheckCacheConsistencyForTest` compares every field of every entry with the table and
returns `errBaselineCacheDiverged` naming the paths; the sync invariant suite
runs it after every scenario, model round and crash recovery
(`TestCheckCacheConsistency_ReportsAMismatchInAnyColumn`).

Planning reads its baseline as a snapshot taken in the plan's own read
transaction (`PlanningSnapshot.Baseline`); `PlanCurrentState` and the delete
safety hold take `*syncdomain.BaselineSnapshot`, a type the cache is not, so
the cache cannot be handed to the planner
(`TestPlanning_UsesBaselineFromTheComparisonSnapshot`).

## Schema And Open Semantics

`NewSyncStore()`:

1. prepares the managed DB path
2. opens SQLite in WAL mode
3. creates or validates the current canonical schema
4. returns a ready store

The database is opened by its SQLite URI, `SqliteFileURI` (`store.go`),
built with `net/url`: the path is percent-encoded, because SQLite reads a
`?` in a `file:` URI as the start of the query and a `#` as the start of a
fragment. Interpolated unescaped, a data folder named `data?v=1#part` opened
a database file `data` beside the folder, and the pragma after the `?` was
lost. The URI carries the pragmas every pooled connection applies: WAL,
`synchronous(FULL)`, foreign keys, a busy timeout of `storeBusyTimeout`
(5 s) and a journal size limit of `storeJournalSizeLimitBytes` (64 MiB).
A test's store, opened through the test helpers (`syncstoretest.TestStoreHooks`,
the engine tests' `newTestEngineInputs`, the planner's exhaustive check),
sets `Hooks.SkipFsync` and opens with `synchronous(OFF)`: it is thrown away
with its temp directory and no test cuts the power, and the waits for the
disk were most of what a test's commit cost. A store opened with zero hooks,
which is every production store, keeps `synchronous(FULL)`
(`TestHooks_ZeroValueIsProduction`, `TestEngineHooks_ZeroValueIsProduction`),
and the delete-boundary crash test runs on it
(`TestCrashRecovery_DeleteBoundariesDeleteOnce`,
`TestTestEngines_SkipFsyncUnlessTheTestKeepsIt`). The store hands its
`*sql.DB` to no importer: a test that seeds or reads tables below the typed
API gets the database through `Hooks.OnOpen`, which the store calls once as
it opens (`TestHooks_OnOpenIsToldTheStoreAndItsDatabase`), and which
`syncstoretest.WithRawDB` (every store `syncstoretest` and the engine test
helpers open) sets to keep it for `syncstoretest.RawDB(tb, store)` until the
test ends. Production never sets a `Hooks` field (R-6.10.29), so no product
code can reach the handle; a package outside the sync tree, which cannot
import `syncstoretest` (the CLI's tests), opens a connection of its own on
the closed store's file. The store's own tests use its unexported `db`. The inspector's read-only URI (`mode=ro`, `query_only`, `inspectorBusyTimeout`,
1 s) is built the same way
(`TestSyncStore_ReopensAStoreInAFolderNamedWithURIDelimiters`,
`TestSQLiteFileURI_EscapesTheDatabasePath`). Tests in other packages open a
state database through `synctest.SQLiteFileURI`, which a test holds equal to
the store's builder over paths with `?`, `#`, `%` and spaces; a
source-reading test refuses any Go file in the repository that joins
`"file:"` to a path or hands `sql.Open` anything but one of the two builders
(or `":memory:"`)
(`TestSQLiteFileURI_TheTestBuilderMatchesTheStoreBuilder`,
`TestSQLiteDSNs_AreBuiltOnlyByTheTwoBuilders`).

The target architecture prefers a new store generation plus explicit reset over
compatibility bridges. New DBs bootstrap directly into the current schema.
Non-canonical stores are rejected loudly at the store boundary.

## Logging

Every committed change of durable state leaves one debug record, written after
the commit: counts for a bulk write, the path and the key for a single row,
and the reason for a delete or a prune. A transaction that changed nothing (an
idle safety scan's snapshot, the same cursor or findings again) leaves none,
so an idle watch stays quiet. Where the engine already records the outcome of
a write, such as a resolved `retry_work` row, the store adds nothing.

- An open is Info: `sync store initialized` with the path, whether the store
  was created, the schema generation, the row counts and the duration. The
  integrity check, a refused store and the close are Debug.
- A stored time is logged as a time, or as `none` when the row holds none.
- The observation cursor is a delta link, which can carry a token: records say
  that it moved, never its value. Records hold no SQL arguments.

## What The Store Does Not Own

The store does not own:

- the actionable set
- dependency ordering
- retry scheduling policy
- worker dispatch
- status rendering policy

Those concerns belong to the engine or CLI.

## The Store By Item

`Hooks.Items` opens a store of generation 35, which keeps what `syncdecide`
remembers ([sync-decision.md](sync-decision.md)). Only tests set it: a run
opens the store the rest of this document describes, whose schema is
unchanged.

| Table | Holds |
|---|---|
| `items` | one row per file or folder under its own number: the agreement, and per side (`l_`, `r_`) presence, place, version, temporary name, facts and begun step |
| `remote_tree` | what OneDrive was last seen to hold, by OneDrive's ID and parent ID |
| `remembering` | when the store began: a listing from before is no evidence |
| `out_of_sight` | what could not be read here at the last look, so that the next one tells what has just gone out of sight |
| `baseline`, `remote_state` | views over the two above, by path, for what reads the synced state by path |

Every other table is the one of today's schema. A begun step is JSON: nothing
asks for a part of it.

`acceptItemSchema` reads the generation first. A store of this generation is
opened only when each table, index and view is exactly as this version makes it,
compared with a store just made in memory; otherwise it is refused with the
reset guidance (R-2.5.5). An empty database gets all of it in one transaction.

- **The tree** (`store_remote_tree.go`). A folder that moves is one row, so an
  observation window needs no parking and no order: where every live item is
  goes in first, then the deletes, each with what is still in it. Two items
  of one name stand in one folder; the `remote_state` view gives the second a
  twin path (R-2.12.6). A window looks for twins of what it placed only.
- **A look** (`store_look.go`). `ReadLook` finds inside SQLite the settled
  items, which both sides hold as agreed, and returns the rest with the
  surroundings `Known` asks for and a count of what it left out. Paths the
  filter hides, paths whose truth is unavailable and the folders of other
  engines become entries that are left alone, also where no row shows them.
  Two items at one name are looked for in what was read; direct answers are
  laid over the listing first (`Listing.Now`). OneDrive's listing can be behind
  its items by a minute, so what sync did up to `listingLag` before it
  began is read directly. A create that neither it nor the direct read shows
  counts as not landed once the listing began after the request ended.
  `remembering` has the time the store began and whether it is still new. It is
  until `NoteListing` is told of a listing that began at least `listingLag`
  later and lacks nothing the store has on OneDrive: the one a decision was just
  made from, or a poll of the watch that brought nothing.
  What comes back grows with the changes, not with the drive, except on a
  first sync, where everything is a change.
- **A disk with another device number** (`renumberDeviceTx`). A scan that changed
  rows, finds one device the items do not name and misses the one they do changes
  the number on the items: the sync folder itself has been proven the same
  (`TestByItem_ANewDeviceNumberDeletesNothing`).
- **What is remembered about an item** is keyed by it, so that it goes where the
  item goes. `retry_work` has one row for an item and a kind of action
  (`RetryWorkKey.ID`): a file whose folder gets another name keeps its attempts
  and its backoff (`TestByItem_ARetryFollowsItsItem`). Its paths say where the
  work was last, for `status`, and the prune against a plan gives back those
  that changed, so that an upload session opened for the old path ends.
  `held_deletes` has the item with what the user was shown and confirms.
  `kept_local_folders` has the items that OneDrive no longer has and that stayed
  here for what sync ignores in them (R-2.17.2); a row goes once that is no
  longer so.
- **A step** (`store_step.go`). `NoteStep` writes a step down before it runs;
  `CommitStep` records in one transaction what it left, on the item and in
  `remote_tree` or `local_state`, with the delete ledger. Notes and records
  that wait for the store's connection at the same time are written together
  by the first of them (`shareTx`, `store_step_share.go`): one commit, and one
  `fsync`, for all, and none returns before that commit, so a step still runs
  only once its note is durable. When the shared transaction fails, each is
  written again alone, so that only the one at fault fails. The statements of
  these writes stay prepared. A folder delete that
  left ignored content keeps the item on this side alone and records it in
  `kept_local_folders`. The empty files sync made and has not filled are the
  begun makes with OneDrive's ID (`listUnfinishedMakes`, R-2.4.24), without
  those whose ID was only found at the name (`Begun.Claimed`).
- **A release.** `TakeItem` returns an item whole and leaves a row that says
  OneDrive alone has it, because other rows may name it as their folder;
  `PutItem` puts it back when its file could not be deleted here. A run that
  dies in between ends in the next one
  (`TestByItem_AReleaseCutByACrashEndsInTheNextRun`).

`TestStoreByItem_APartOfTheDriveDecidesAsTheWholeDoes` changes both sides at
random and checks on every look that the part gives the decision of the whole,
and after every step that the store and the work hold the same item.
