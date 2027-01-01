# Sync Store

GOVERNS: internal/cli/status.go, internal/cli/status_snapshot.go, internal/sync/syncstore/store_step_share.go, internal/sync/syncstore/store_held_deletes.go, internal/sync/syncstore/store_items.go, internal/sync/syncstore/store_items_own.go, internal/sync/syncstore/store_look.go, internal/sync/syncstore/store_remote_tree.go, internal/sync/syncstore/store_step.go, internal/sync/syncstore/store_delete_ledger.go, internal/sync/syncstore/store_local_hash_cache.go, internal/sync/syncstore/block_scope_rows.go, internal/sync/syncstore/waiting_work_projection.go, internal/sync/syncstore/condition_projection.go, internal/sync/syncstore/observation_reconcile_policy.go, internal/sync/syncstore/schema.go, internal/sync/syncstore/store.go, internal/sync/syncstore/store_compatibility.go, internal/sync/syncstore/store_inspect.go, internal/sync/syncstore/store_local_state.go, internal/sync/syncstore/store_observation_issues.go, internal/sync/syncstore/store_observation_state.go, internal/sync/syncstore/store_read_remote_state.go, internal/sync/syncstore/store_reset.go, internal/sync/syncstore/store_retry_work.go, internal/sync/syncstore/store_waits.go, internal/sync/syncstore/retry_work.go, internal/sync/syncstore/store_scope_admin.go, internal/sync/syncstore/store_scratch.go, internal/sync/syncstore/store_sql_encoding.go, internal/sync/syncstore/store_write_synced.go, internal/sync/syncstore/store_read_synced.go, internal/sync/syncstore/store_write_block_scopes.go, internal/sync/syncstore/store_write_observation.go, internal/sync/syncstore/tx.go, internal/sync/syncstore/kept_statements.go, internal/sync/syncstore/store_sync_root.go, internal/sync/syncstore/store_test_seams.go, internal/sync/syncstore/doc.go

Implements: R-6.2.18, R-2.5, R-2.5.7, R-2.5.8, R-2.5.9, R-2.8.8, R-2.8.17, R-2.12.7, R-2.10.33, R-2.10.48, R-2.10.50, R-2.10.49, R-2.15.1, R-6.5.1, R-6.5.2, R-6.7.40

## Overview

`SyncStore` is the sole durable owner of per-mount sync state. It owns:

- canonical schema application and validation
- what is remembered of each item, the steps begun on it included
- the last seen state of this computer and of OneDrive
- observation issue persistence
- retry-work persistence
- block-scope persistence
- observation resume/cadence and local-truth-confidence persistence
- state-DB diagnosis and explicit reset support
- read-only raw row access used by `status`

It does not own decisions about what to sync, execution policy, or a competing history/status
model.

The store keeps every file and folder as an item under its own number, with
what each side was last seen to hold of it, so that a decision
([sync-decision.md](sync-decision.md)) follows the item wherever it goes:

| Table | Holds |
|---|---|
| `items` | one row per file or folder under its own number: the agreement, and per side (`l_`, `r_`) presence, place, version, temporary name, facts and begun step |
| `remote_tree` | what OneDrive was last seen to hold, by OneDrive's ID and parent ID; `left_alone` marks what sync touches neither itself nor in it |
| `local_state` | what the last scan and the watcher saw here, by path |
| `out_of_sight` | the folders here that the last scan could not or did not look into, with the look at which each went out of sight |
| `synced`, `remote_state` | views over `items` and `remote_tree`, by path, for what reads the synced state by path; both name the index they find a folder's entries by, as SQLite takes a far slower one below an `OR` (`TestPathViews_FindAFoldersItemsByIndex`), and give the path a type, without which SQLite looks no path up in them (`TestPathViews_AreJoinedByPathThroughAnIndex`) |

[data-model.md](data-model.md) names every table and column. A begun step is
JSON: nothing asks for a part of it.

A statement that looks a table up by something no index holds makes SQLite read
the whole table to build one each time it runs. When a test of `syncstore` ends,
every statement its store was sent is explained, and one that does so fails the
test (`requireNoIndexIsMissing`, `missing_index_test.go`).

### Kept statements

SQLite reads and plans the text of a statement each time it is sent one, which
costs more than most of the store's statements do. The store's driver
(`SqliteDriverName`, `kept_statements.go`) wraps SQLite's: each connection keeps
the statements it ran, by their text, until it closes. Every query goes through
it, in a transaction or not, so no caller prepares anything for that. A statement
is not among the kept ones while it runs or its rows are being read, so nothing
closes it then (`TestKeptStatements_WhatIsBeingReadIsNotClosed`), and the same text
runs meanwhile as a statement of its own, of which one is kept
(`TestKeptStatements_AStatementRunsWhileItsRowsAreRead`). A connection keeps 128
at most and closes the one that has not run for the longest, because a text built
with as many placeholders as it has values is a new one each time
(`TestKeptStatements_WhatHasNotRunForLongGoes`). An engine's connection has about
110, which take 0.65 MB.

When a table is made or goes, SQLite reads every statement anew at its next run,
which keeps them right (`TestKeptStatements_AStatementRunsOnTheTablesAsTheyAre`)
and costs what keeping them saves. So the temporary tables of a look are made once
for a connection, and only what is in them goes with the look
(`TestReadLook_LeavesItsTablesEmptyForTheNextLook`).

### A tree of rows

`store_remote_tree.go` keeps OneDrive's side, each item under its ID with the ID
of its folder. A folder that moves is one row, so
an observation window (`treeWindow`) needs no order: where every live item is
goes in first, then the deletes, each with what is still in it. What a report
leaves out is as an earlier one had it
(`TestCommitObservation_ASparseReportKeepsWhatItLeavesOut`). What is at the top of
the drive has an empty ID for its folder, so nothing may use an empty ID for an
item: taking one out would take all out, and is refused, as is recording one
(`TestStoreItems_AnItemWithoutAnIDChangesNothingInTheTree`). An item whose folder has no row
is kept as reported. What sync leaves alone has a row too, so that what is in it
is recognized whenever it comes, but a look loads neither its contents nor,
while the folder around it is settled, the thing itself
(`TestCommitObservation_WhatSyncLeavesAloneIsNoPartOfTheMirror`,
`TestStoreItems_APartWithWhatSyncLeavesAloneDecidesAsTheWholeDoes`).

### A look

`ReadLook` (`store_look.go`) finds inside SQLite the settled items, which both
sides hold as agreed, and returns the rest with the surroundings `Known` asks
for and a count of what it left out. Paths the filter hides, paths whose truth
is unavailable, the folders of other engines and those the decision found out of sight
(`LookOptions.OutOfSight`) become entries that are left
alone, also where no row shows them. Two items at one name are looked for in
what was read; direct answers are laid over the listing first (`Listing.Now`).
OneDrive's listing can be behind its items by a minute, so what sync did up to
`ListingLag` before it began is read directly. A create that neither it nor the
direct read shows counts as not landed once the listing began after the step and
there is nothing here to make any more. What comes back grows with the changes, not with the drive, except on a
first sync, where everything is a change.

A look is one transaction that is rolled back: it writes only temporary tables
of its own connection, so it takes no write lock, and a writer on another
connection never stalls a decision
(`TestReadLook_ReadsWhileAnotherConnectionHoldsTheWriteLock`).
`TestStoreItems_APartOfTheDriveDecidesAsTheWholeDoes` changes both sides at
random and checks on every look that the part gives the decision of the whole,
and after every step that the store and the work hold the same item.

### Another device number

A scan that changed rows, finds one device the items do not name and misses the
one they do changes the number on the items (`renumberDeviceTx`): the sync folder itself has
been proven the same (`TestSteps_ANewDeviceNumberDeletesNothing`).

### What goes where the item goes

What is remembered about an item is keyed by it. `retry_work` has one row for
a step on an item (`syncdecide.Task`: the item, the side, the kind): a file whose folder gets
another name keeps its attempts and its backoff
(`TestSteps_ARetryFollowsItsItem`). Its paths say where the work was last, for
`status`, and the prune against a plan gives back those that changed, so that an
upload session opened for the old path ends. `held_deletes` has OneDrive's ID of
the item with what the user was shown and confirms. `kept_local_folders` has the items that
OneDrive no longer has and that stayed here for what sync ignores in them
(R-2.17.2); a row goes once that is no longer so.

### Shared folders

Shortcut status display metadata is sync-owned but derived from
`ShortcutRootState`; the store records the state, not presentation copy.
Read-only shortcut status helpers return `ShortcutRootStatusView`, a sync-owned
projection that gives the CLI display-ready fields without exposing raw
policy fields such as places or state detail.

For parent namespace engines, it also owns the record of the drive's shared
folders, a file beside the database that outlives it. It is not child content state: it
describes the
shortcut's place on OneDrive, the shared folder's folder here, the place both
last had, the target, and the lifecycle state ([sync-shortcut.md](sync-shortcut.md)). Child content retry,
observation issues, and target sync state remain in the child engine's own
state DB.

The folder identity in a record is what the parent knows the folder by wherever it
is, and what a child engine checks its folder against, so that one deleted and
made again is not read as an emptied shared folder. A removed shared folder stays
protected until its last sync is acknowledged or the user deletes the folder
here, which changes nothing in the shared folder; multisync then deletes the
child's state database and other artifacts.
If child artifacts are purged but the live-parent acknowledgement fails, the
parent's cleanup-pending record remains durable retry work: multisync keeps nothing
of its own about it.

## Ownership Contract

- Owns: SQLite truth, transactions, restart-safe rows, and narrow read helpers.
- Does Not Own: Graph calls, local filesystem observation, decisions, worker
  scheduling, or status rendering policy.
- Source of Truth: the canonical SQLite schema plus the rows it defines.
- Allowed Side Effects: SQLite reads, writes, schema bootstrap/validation,
  checkpoints, and explicit reset/recreate.
- Mutable Runtime Owner: `SyncStore` owns its DB handle. It has no background goroutines.
- Error Boundary: store methods add SQLite/store context, but they do not
  invent new sync policy.

## Verified By

| Behavior | Evidence |
| --- | --- |
| The store's clock, which dates delete-ledger rows, retry and trial timing, is given when the store opens (`OpenEngineSyncStore`'s `now`; nil is the wall clock) and never replaced: the engine declares itself before it opens its store and passes its run clock as a method value, so the store reads the engine's clock from its first read (sync-tree binding, protected roots) and follows a test that replaces the run clock after construction. | `TestEngine_StoreAndExecutorTellTheEngineClocksTime` |
| The store's test seams are one `Hooks` value (`store_test_seams.go`), passed to `OpenEngineSyncStore` and carried by every inspector the store opens over its connection; its zero value opens through the SQLite driver with `synchronous(FULL)`, makes every crash point a no-op and reads a status snapshot without pausing between its halves (`BetweenSnapshotReads`), and only `SkipFsync`, which tests set, turns synchronous off (R-6.10.29). | `TestHooks_ZeroValueIsProduction`, `TestHooks_SkipFsyncTurnsSynchronousOff` |
| The store remains the sole durable owner of schema validation/open semantics and explicit reset flows. | `TestNewSyncStore_CreatesDB`, `TestNewSyncStore_CreatesCanonicalSchema`, `TestNewSyncStore_RejectsNonCanonicalSchema`, `TestRunDriveResetSyncStateWithInput_ResetsAndRecreatesStateDB` |
| A store write that fails part-way (a statement inside the transaction, or the commit itself) leaves the database as it was before, and the same write succeeds once the fault is gone; a failed read is returned, never answered as an empty result. Proven through `Hooks.Driver`, the seam the tests use to open the store through a fault-injecting wrapper of the SQLite driver that fails the next statement matching a SQL fragment or the next commit. | `TestStoreItems_AFailedCommitChangesNothing`, `TestSteps_AStoreThatCannotWriteOnceLosesNothing`, `TestFault_ReadFailureIsReturnedNotEmpty` |
| Synced state, local observation truth, remote mirror truth, observation cursor/confidence, observation issues, retry work, and block scopes survive close/reopen as one restart authority. | `TestSyncStore_ReopenPreservesDurableRecoveryTruth` |
| Dry-run current-plan scratch stores are temporary SQLite stores seeded from committed truth, the database in one transaction and the record of the shared folders beside it, and removed after preview planning. They carry every fact the plan is read from, unknown sizes and the old names of interrupted local moves included. | `TestCreateScratchPlanningStore_SeedsCommittedStateAndCleansUp`, `TestCreateScratchPlanningStore_PlansFromWhatTheLiveRunPlansFrom` |
| Read-only status and derived-truth queries continue to depend on store-owned raw-authority helpers rather than ad hoc writable opens; shortcut status leaves the store through sync-owned status views instead of raw shortcut-root rows. | `TestReadDriveStatusSnapshot`, `TestReadPathTruthStatus_DerivesUnavailableTruthFromDurableAuthorities`, `TestQuerySyncState_UsesReadOnlyStatusSnapshotHelper`, `TestStatusCommand_UnreadableStateStoreIsReportedAsUnavailable`, `TestBuildChildStatusDrive_RendersLifecycleState` |
| The synced state is what the items say when it is asked: a write shows in the next answer, whoever wrote and however it is asked. | `TestSynced_SaysAtOnceWhatTheItemsSay`, `TestSynced_EveryQuestionHasTheSameAnswer`, `TestStoreItems_WhatIsInAFolderFollowsItsMove` |
| A folder's items and those with a file number are found by an index, however many items there are. | `TestSynced_AFolderAndANumberAreFoundByIndex` |
| A look returns what is not settled, with its surroundings, in one transaction that takes no write lock; the engine holds no SQL or table name of it. | `TestStoreItems_APartOfTheDriveDecidesAsTheWholeDoes`, `TestStoreItems_ARowThatCannotBeReadEndsTheLook`, `TestReadLook_ReadsWhileAnotherConnectionHoldsTheWriteLock` |
| A folder re-created online (new item ID, same path) stays the item it was, and uploads land in the live folder; a full rescan where every item has a new ID plans no transfers (R-2.10.49). | `TestRunOnce_FolderRecreatedOnlineRebindsAndUploadsIntoTheNewItem`, `TestRunOnce_FullRescanWithEveryFolderReboundPlansNoTransfers` |
| One observation window converges to the same remote_state whatever its order: swaps, renames onto a freed name, create-before-move-away, delete and re-create across pages, a folder moved out of a deleted folder, and a full rescan that lists only the replacement raise no remote name twin (R-2.12.7). | `TestCommitObservation_PathSwapInOneWindow`, `TestCommitObservation_CreateAtPathBeforeOccupantRenamedAway`, `TestCommitObservation_DeleteAndRecreateSamePathAcrossPages`, `TestCommitObservation_FolderMovedOutOfADeletedFolderKeepsItsSubtree`, `TestCommitObservation_RepeatedItemInOneWindowUsesItsLastObservation`, `TestCommitObservation_SubtreeRepathOntoAHeldPathKeepsBothApart`, `TestCommitObservation_WindowResultIsOrderIndependent`, `TestStoreItems_AWindowAppliesInAnyOrder`, `TestRunOnce_FullRescanWithItemReplacedAtSamePath` |
| Engine startup refuses a state DB that fails `PRAGMA quick_check` with the `corrupt` reason and reset guidance, instead of planning from a damaged `remote_state`; a check that fails for any other reason is an ordinary failure (R-2.5.8). | `TestNewEngine_RequiresResetForCorruptStateDB`, `TestIntegrityCheckFailure_OnlyDamageIsCorrupt`, `TestCheckStoreIntegrity_CanceledCheckIsNotDamage` |
| A sound store that cannot be opened now is an ordinary startup failure without reset guidance, stays as it is, and is opened by the next start (R-2.5.5). | `TestOpenEngineSyncStore_ASoundStoreThatCannotBeOpenedNowNeedsNoReset` |
| Engine startup rebuilds a store an older version wrote (its generation marker is below the current one) under the store lock, deleting nothing on either side afterwards; refuses one a newer version wrote, unmodified, with the `newer_version` reason; keeps refusing one with no readable marker or another shape at the current generation; and reports a rebuild whose delete fails as an ordinary failure that keeps the older store (R-2.5.9). | `TestRunOnce_StoreFromAnOlderGenerationIsRebuiltAndDeletesNothing`, `TestNewEngine_StoreFromANewerGenerationIsRefusedUntouched`, `TestNewEngine_RequiresResetForUnsupportedStoreGeneration`, `TestApplySchema_NewerGenerationIsNamedNewer`, `TestApplySchema_CurrentGenerationWithAnotherShapeIsNotAGenerationMismatch`, `TestApplySchema_AnOlderGenerationIsNamedOlderWhateverItsShape`, `TestOpenEngineSyncStore_RebuildThatCannotDeleteKeepsTheOlderStore`, `TestFormatStartupResultMessage_StandaloneNewerStoreSaysToRunTheNewerVersion`, `TestReadDriveStatusSnapshot_NamesAStoreAnotherVersionWrote`, `TestReadDriveStatusSnapshot_CurrentGenerationReads`, `TestCanonicalSchema_EverySchemaChangeRaisesTheGeneration` |
| A successful upload, download, folder create or move without a remote item ID is refused, because the next observation knows the item by nothing else (R-2.5.7). | `TestSyncStore_RefusesAnOutcomeWithoutAnItemID` |
| A content change that a check before a step proved clears that synced row's stored change time and nothing else, so the next scan reads the file instead of trusting the row (`ForgetSyncedLocalCtime`, R-2.2.4, R-6.2.4). | `TestSyncStore_ForgetSyncedLocalCtime_ClearsOnlyTheChangeTime` |
| A folder move is one row, and what is in the folder follows it. | `TestStoreItems_WhatIsInAFolderFollowsItsMove`, `TestRunOnce_LocalFolderMoveSurvivesFolderETagChurn` |
| Local filesystem identity is persisted for files and directories in `local_state` and on the item, allowing local move detection without shortcut-specific sibling scans; an item recorded without one gains it at the next scan. | `TestReplaceLocalState_PersistsFilesystemIdentity`, `TestRunOnce_AFolderWithoutAnIdentityGainsItAndMovesAsOne`, `TestLoad_CarriesTheFilesystemIdentity` |
| A full local snapshot is applied as a diff: only changed, added and removed `local_state` rows are written, the call reports whether anything changed, the rows and the table are compared in one pass in path order, holding only what differs, so an idle watch safety scan writes no rows. | `TestReplaceLocalState_UnchangedSnapshotWritesNoRows`, `TestReplaceLocalState_WritesOnlyTheDifference`, `TestReplaceLocalState_RandomSnapshotsLeaveTheSnapshot` |
| A full snapshot commits a scan's findings and rows in one transaction; a subtree delete is a primary-key range that treats SQL wildcards as literal path bytes while preserving path case. | `TestScopedLocalStateMutation_UpsertReadAndDeleteExactPath`, `TestDeleteLocalStatePrefix_DeletesDirectoryAndDescendantsOnly`, `TestDeleteLocalStatePrefix_EscapesSQLWildcards`, `TestDeleteLocalStatePrefix_SeeksThePrimaryKey`, `TestLoop_ASnapshotCommitsRowsAndFindingsTogether` |
| Parent shortcut-root lifecycle state is stored in the parent sync store, rebuilt into parent-owned observation protection, and applied before the parent publishes child work and cleanup work to multisync. A shortcut is retired only by a delete that OneDrive confirmed, never by a listing that lacks it; child final-drain acknowledgement first persists `removed_release_pending`; release cleanup later moves old roots to `removed_child_cleanup_pending`; a release that fails is durable state, never a pass error: its reason (or a change of that) is persisted and reported once as a plain warning, a release that fails for the same reason is retried every pass at Debug, and neither returns an error (that would fail every one-shot run and end the watch remote observer); child artifact cleanup acknowledgement deletes cleanup-pending rows; of several shortcuts to one shared folder all but one wait. Cleanup requests are derived from these rows with explicit child mount ID and local-root scope, not reconstructed by multisync. | `TestSyncStore_applyShortcutTopologyPersistsParentShortcutRoots`, `TestSyncStore_OnlyADeleteRemovesAShortcutFromTheRecord`, `TestSyncStore_markShortcutChildFinalDrainReleasePendingIsDurable`, `TestSyncStore_acknowledgeShortcutChildArtifactCleanupRemovesCleanupPendingRoot`, `TestSyncStore_AShortcutAtARemovedOnesPlaceTakesNothingFromIt`, `TestSyncedBy`, `TestEngine_AReleaseIsFinishedNextTimeAndFreesTheName`, `TestEngine_AFolderThatCannotBeRemovedIsSaidOnceAndTriedAgain`, `TestEngine_AReleaseIsFinishedNextTimeAndFreesTheName`, `TestNewMountEngine_LoadsPersistedShortcutProtectedRoots`, `TestShortcutTopology_PersistsParentStateBeforeHandler` |
| A shortcut is moved or deleted only by the parent engine, by binding item ID; the placement that did it records the outcome. | `TestRunOnce_AShortcutFollowsItsFolderRenamedHere`, `TestEngine_ASharedFolderDeletedHereLosesItsShortcutOnly`, `TestEngine_AShortcutDeleteThatWasNotRecordedIsFinishedNextTime` |
| An issue type or condition type that no `IssueType` member names is refused at the store boundary on read and on write (R-2.5.6); every member has a stated verdict on local and remote truth and on the remote subtree, and a value outside the enum leaves both sides of its path unavailable; a remote twin's subtree is unavailable on OneDrive's side by its type alone. | `TestSyncStore_ListObservationIssues_RefusesUnknownStoredIssueType`, `TestSyncStore_ReconcileObservationFindings_RefusesToWriteAnUnknownIssueType`, `TestScanRetryWorkRow_ConditionTypeMustBeEmptyOrAMember`, `TestUpsertRetryWork_RefusesAConditionTypeNoMemberHas`, `TestIssueKinds_WhatSyncDoesAndSaysForEachKind`, `TestObservationIssueBlocksLocalTruth_ValueOutsideTheEnumIsUnavailable`, `TestObservationIssueBlocksRemoteTruth_ValueOutsideTheEnumIsUnavailable`, `TestTruthAvailabilityIndex_OnlyASubtreeBoundingTypeBlocksDescendants` |
| An observation findings batch replaces the stored issues of exactly the types it manages, and a batch that reports an issue of a type it does not manage is refused before anything is written, naming the type and the path: such a row would outlive every later batch that stops reporting it, as an interrupted removal's report outlived the file (R-2.10.10, R-6.4.9). | `TestBuildObservationReconcilePlan_RefusesAnIssueOfATypeTheBatchDoesNotManage`, `TestSyncStore_ReconcileObservationFindings_RefusesAnIssueOfATypeTheBatchDoesNotManage`, `TestSyncStore_ReconcileObservationFindings_OnlyClearsManagedFamilies`, `TestSyncStore_ReconcileObservationFindings_InterruptedRemovalLastsAsLongAsTheLeftover` |
| The schema refuses malformed retry/block durable state (an empty path, no attempt, failed work without a retry time, work that waits for a scope without its scope row, a scope row deleted under the work that waits for it). | `TestRetryWorkSchema_ChecksRefuseTheStatesTheEngineUsedToAssert`, `TestWaitingWorkSchema_RowsReferenceTheirScopeRow`, `TestSaveScopes_SavesAllOrNothing`, `TestEngineFlow_AssertPersistedInvariants_AllowsDelayedRetryWorkWithTiming`, `TestEngineFlow_AssertPersistedInvariants_AllowsAScopeWorkWaitsFor` |
| Stored times compared by order saturate at the ends of the int64 range, so a trial a saturated `Retry-After` puts past 2262 is not due after a restart; readers take only zero as "no time". | `TestStoredTimeNano_SaturatesAtBothEndsOfTheRange`, `TestUpsertBlockScope_SaturatedTrialSurvivesAReload`, `TestEngineFlow_AdmitReady_ReadsBothEndsOfTheStoredRange`, `TestEngineFlow_AssertPersistedInvariants_AllowsDelayedRetryWorkAtBothEndsOfTheStoredRange` |
| The store and the inspector open the file they name when its folder's name holds `?` or `#`, with every pragma applied. | `TestSyncStore_ReopensAStoreInAFolderNamedWithURIDelimiters`, `TestSQLiteFileURI_EscapesTheDatabasePath` |
| Remote modification times saturate through the same encoder at every writer and come back through one decoder, so an item dated 2300 or 1601 is downloaded with the last or first storable time and the next pass plans nothing; a time re-dated to the epoch on either side converges. | `TestStoredTimeNano_RemoteModificationTimeWritersAgree`, `TestRunOnce_ARemoteFileDated2300DownloadsWithTheLastStorableTime`, `TestRunOnce_ARemoteFileDated1601DownloadsWithTheFirstStorableTime`, `TestRunOnce_AFileRedatedToTheEpochConverges`, `TestStoredTimes_EveryDecodeIsDeclared` |

## Write Responsibilities

### Retry and block state invariants

`retry_work` is the exact work that failed, and when it is tried again. The
schema refuses a malformed row (`schema.go`): each carries a non-empty path, a
positive attempt count and a `last_try_at`, after which `wait` has to pass.

That work is blocked is not a fact of its own. The run works it out from the
open scopes when it needs it (`Scheduler.BlockingScope`), and no stored answer
says so. `waiting_work` is what the run last worked out: which work waits for
which scope, and when it was last tried, which orders the trials. `status` and the watch summary show it, a new
run keeps a scope for it until its plan takes that work up, and the plan prunes
it. Each row has a foreign key to `block_scopes(scope_key)` with no cascade, so
none waits for a scope that nothing will trial. A read boundary is
observation's and has no scope row, so no work waits for one. `SaveScopes`
writes the scopes and what changed of the work that waits for them in one
transaction and updates a scope row in place rather than replacing it, so
neither is ever stored without the other. Work that failed earlier and waits now
has a row in both tables: the wait changes neither its attempts nor its time
(`TestWaitingWorkSchema_RowsReferenceTheirScopeRow`,
`TestRetryWorkSchema_ChecksRefuseTheStatesTheEngineUsedToAssert`,
`TestSyncStore_SaveScopes`, `TestSaveScopes_SavesAllOrNothing`).

This is the store's only foreign key. The other references between tables
(`items` and `remote_tree`, `held_deletes`, `kept_local_folders`, `lost_items`,
`delete_ledger`, `observation_issues.scope_key`, the parents in `items`) are
not keys, each for a reason the sync model depends on
([ADR 0021](../adr/0021-foreign-keys-only-where-asserted.md)).

A failure whose scope
detection has not crossed its window is written as a failure with a retry time.
The status snapshot read in the same pass carries `NeverSynced`, a store with no delta
cursor and an empty synced state, which status shows as not synced yet
(`TestReadDriveStatusSnapshot_AFreshStoreIsNeverSynced`,
`TestDriveStatusSnapshot_NeverSyncedClearsAfterTheFirstPass`).

A delayed row carries `condition_type` when a condition only the user can
clear refused the step at execution (R-2.10.71): OneDrive answered that the
path is too long, a local folder cannot be written, the file is too large. The
engine records it from the actionable result decision, waits on the durable
curve for every such row, and logs once, "Not syncing <path>: <reason>", when
the row is first written: at WARN, or at INFO when `sync`'s own output reports
the step in `status`'s words (sync-engine.md, A One-Shot Sync Reports What
It Left). Status reads these rows apart from the transient
"Retrying" ones (`ActionableRetryWork` in the snapshot) and projects them into
the same condition groups as `observation_issues`, so a folder OneDrive refused
shows under "Path too long" next to the folders the scanner refused.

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
| `block_scopes.last_try_at` | the clock; with `wait` after it, a server-given wait or a local 60 s, the next trial | only without `wait` |
| `retry_work.last_try_at` | the clock; `wait` after it is a backoff of at most an hour (75 minutes with jitter) | yes |
| `observation_state.next_full_remote_refresh_at` | the clock plus the refresh cadence or the undecided-shortcut backoff, or a clamp to the clock plus a fixed delay | yes |
| `delete_ledger.committed_at`, and the window bounds compared to it | the clock, and the clock less the 24-hour `DeleteSafetyWindow` | yes |
| `remote_tree.mtime`, `items.r_mtime` | the item's `lastModifiedDateTime` | no |

The trial and the remote modification time can lie outside the range with a
clock inside it; the others reach it only with a clock outside 1678 to 2262.
Reads need no mapping back: `time.Unix(0, math.MaxInt64)` is 2262, still the
far future, and `time.Unix(0, math.MinInt64)` is 1677, long past. Every
reader converts with `time.Unix` and compares or subtracts as `time.Time`,
which saturates, or compares the stored integers. Zero, and only zero, is
"no time" (`StoredTimeIsSet`, and `<> 0` in SQL): a time before 1970 is
negative and a time like any other. Read as none, the debug invariant would
refuse the row
(`TestEngineFlow_AdmitReady_ReadsBothEndsOfTheStoredRange`,
`TestEngineFlow_AssertPersistedInvariants_AllowsDelayedRetryWorkAtBothEndsOfTheStoredRange`).

Remote modification times are written by the item converter, the upload
outcome and the live row an executor precondition compares with the decided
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
`items.l_mtime`, the ctime and birth-time columns) keep `UnixNano`:
they are compared only with themselves, never turned back into a time, the
wrap maps a given time to the same value every time, and saturating would
make two different far-future local times equal. The one place a stored
remote time stands for a local one, the download outcome's intended mtime
when the downloaded file cannot be stated, agrees with what the scanner
reads, since `time.Unix(0, s).UnixNano()` is `s`. A local file dated exactly
the epoch stores 0, which every reader takes for "unknown": the executor's
preconditions then skip their mtime test and rely on ctime, size, identity
and hash, and an item takes an observed side's time as observed, so a file
re-dated to the epoch settles
(`TestRunOnce_AFileRedatedToTheEpochConverges`,
`TestRunOnce_ARemoteFileDatedTheEpochKeepsItsTimeLocally`).
Source-reading tests hold every `time.Unix(0, …)` in `internal/sync` and `internal/driveops`
and every plain `UnixNano()` in `internal/sync` to a declared list of what it
decodes or encodes (`TestStoredTimes_EveryDecodeIsDeclared`,
`TestStoredTimes_EveryPlainUnixNanoIsDeclared`).

### Observation writes

`CommitObservationWindow()` is the remote-observation boundary. It atomically:

- applies the window to `remote_tree`
- advances `observation_state.cursor`

The store persists the remote observation it is given. It does not own product
content filtering and does not silently drop configured-junk or ignored-path
rows. Sync visibility is applied by local observation for `local_state`, by a
look for `remote_tree`, and by remote watch wake optimization after raw
observation progress has been committed.

`observation_state.content_drive_id` identifies the remote drive for the mounted
content root that owns the DB and cursor. A row of `remote_tree` names no drive:
every request for an item goes to that one.

Local observation writes belong to `local_state`. Full scans replace the entire
`local_state` snapshot in one transaction, including filesystem identity for
files and directories when the platform provides a device/inode pair (with the
entry's birth time where the filesystem records one, R-2.17.1). The same
transaction prunes `kept_local_folders` rows whose folder the snapshot no
longer shows. An item recorded without an identity takes the one the next look
finds at its place; without it a rename could only propagate as a delete plus a
re-upload.
A step that changed the disk writes the rows it changed itself
(`store_step.go`). Its subtree delete removes the
path itself plus every row below `path/` by a range on the primary key: every
path below p sorts between `p/` and `p0` under BINARY collation, so the delete
seeks the key instead of reading the table, a SQL wildcard character in a name
is no pattern, a sibling such as `p-old` or `p.txt` stays, and non-ASCII names
compare by their bytes (`TestDeleteLocalStatePrefix_SeeksThePrimaryKey`,
`BenchmarkDeleteLocalStateSubtree`). The move of a folder's local rows uses the
same range (`prefixBounds`, whose upper bound is the prefix with its last byte
raised by one). An observation commit reads nothing of the drive but what the
window names: it looks for twins of the items it placed, by an index on parent
and name, so a window costs the same however much the drive already holds
(`TestObservationCommit_ScansNoTablePerWindow`,
`BenchmarkCommitObservationWindow`).

`local_state` is the last full scan and not proof of what is there now: every
plan starts with a scan of its own.

Observation-owned durable problems belong to `observation_issues`, not retry
lanes or `block_scopes`. Read-denied subtree boundaries are represented as
observation issue rows tagged with the corresponding `ScopeKey`; later truth
reads derive blocked descendants from those tagged boundary issues instead of a
second durable scope table.

Its rows of the type `change_waits` are what the last decision left undone, with the reason in
`waits_for` (R-2.10.73). They are for `status` alone: `ReadLook` drops them, because the path of
such a row says nothing of what stands there now.

Only observation-owned reconciliation and the saving of a decision mutate `observation_issues`.
Worker-result handling, held retry release, and held trial release may read
observation facts, but they must not create, clear, or rewrite
`observation_issues`.

Observation-owned reconciliation has one scope of authority: a batch is one
whole observation pass's findings for the issue types it manages, and it
replaces the stored issues of exactly those types.

### Steps

The store records each step twice
(`store_step.go`). `NoteStep` writes the step down before it runs, on the item
(`l_begun`, `r_begun`), so that the next look tells its result from a change of
the user, also when the process died in between
(`TestStoreItems_ACrashLosesTheRecordNotTheNote`). Given no note, it takes back
the one of a step that changed nothing. A note into a folder that a decision has
forgotten meanwhile is refused, and the step is stale: no look could read an item
that names a folder which is none
(`TestStoreItems_ANoteOfAStepIntoAForgottenFolderIsRefused`). A look during a transfer can have taken in
the empty item of a create that then fails and is removed: the item gets back the
side it had when the step began, and the removed one leaves `remote_tree`, where
its absence would read as the user's delete, and stays out until OneDrive reports it
gone: a change list asked for before the removal still has it
(`TestStoreItems_AMakeTakenBackAfterALookLeavesTheItemAsItWas`). `CommitStep` records in one transaction
what the step left: on the item, and in `remote_tree` or `local_state`, with
the delete ledger, so that the next look finds the two agreeing before
OneDrive's change list or a scan reports it. The place is the one that the item has
after the step (`Item.After`) and not the one the step names: a look can have seen a file renamed
while its content was written, and the write leaves it there
(`TestStoreItems_AWriteLeavesAFileWhereALookHasSeenItSince`).

Notes and records that wait for the store's connection at the same time are
written together by the first of them (`shareTx`, `store_step_share.go`): one
commit, and one `fsync`, for all, and none returns before that commit, so a
step still runs only once its note is durable. When the shared transaction
fails, each is written again alone, so that only the one at fault fails
(`TestShareTx_WritesWhatWaitsTogetherAndFailsOneByOne`). When none can begin,
because another process holds the store, one wait is over for all, and for those
that came meanwhile (`TestShareTx_StepsWaitForAnotherConnectionOnce`).

A step records the local filesystem identity it observed, for folders as well
as files (a failed lookup records "no identity", never a stale one), and only
observed or proven local facts (R-2.17.3): the next look recognizes a moved
entry by them. A folder delete that left ignored content keeps the item on this
side alone and records it in `kept_local_folders`.

**A release.** `TakeItem` returns an item whole and leaves a row that says
OneDrive alone has it, because other rows may name it as their folder;
`PutItem` puts it back when its file could not be deleted here. A run that dies
in between ends in the next one
(`TestSteps_AReleaseCutByACrashEndsInTheNextRun`).

### Outcome writes

The store persists three durable control authorities:

- `observation_issues` for durable current-truth/content problems
- `retry_work` for exact work that failed, and when it is tried again
- `block_scopes` for shared blockers and trial timing, plus
  `slow_start_threshold`, half the pace that drew the last 429 (sync-engine.md "The
  pace of a drive", R-6.8.24): a one-shot pass and a restart rebuild the runtime
  from this row, so what is known of the limit lives here

Supporting outcome mutations should stay separate by owner:

- observation-findings reconciliation that replaces the stored issues of the
  batch's managed issue types in one transaction
- the failure of exact work (`RecordRetryWorkFailure`) and its end
  (`ResolveRetryWork`, which returns the row it deleted for engine-owned cleanup
  decisions). The engine's retry cache is written from these results alone
  (`engine_retry_work.go`, sync-engine.md)
- the open scopes and what waits for them, in one transaction (`SaveScopes`)
- the prune of both work tables to the current plan
  (`PruneRetryWorkToPlan`), which moves a row with its item

The store owns the rows, while the engine owns the policy around them.
Condition family, HTTP status, and error
text remain runtime/log concerns instead of durable retry-row columns.
Reading the look and preparing a dry run's scratch store
for that policy live in `engine_current_plan.go`, while startup/runtime
reconcile and admission live in `engine_startup.go` and
`engine_runtime_start.go`. Dry-run scratch preparation uses a temporary
`SyncStore` seeded from committed truth and removes its temporary directory
afterwards. Dry-run engine startup uses the normal durable sync-store open
path, so schema creation, observation-state materialization, and close-time WAL
checkpointing remain normal operational side effects. Generic checkpointing is
WAL-only; semantic cleanup for observation issues, retry work, or block scopes
belongs to the reconciliation helpers that own those rows. `Close` runs its
checkpoint detached from the caller's cancellation (a close during shutdown
still checkpoints) and bounded by `StoreCloseCheckpointTimeout` (10 s), so
callers pass their context as it is and a disk that stopped answering cannot
hold a close forever; the watch control plane's engine close bound is that
bound plus 5 s. A checkpoint that a reader of the store kept from finishing
counts as failed, though SQLite reports no error
(`TestSyncStore_CheckpointAReaderKeepsFromFinishingIsAFailure`). One that fails on close is said once at Warn, and
the close goes on; a second close does nothing
(`TestSyncStore_CloseSaysAFailedCheckpointAtWarn`,
`TestSyncStore_SecondCloseDoesNothing`).

Only the store ends a transaction it began. The end of a run's context ends the wait
to begin (for the connection, for the write lock) and each statement, which then fails
with the context's error, and no commit begins after it, but for the one that makes the
schema in an empty database, which holds nothing yet; a commit that has begun is
finished. The transaction itself begins on a context of its own (`beginTx`), because
`database/sql` rolls back one whose context ends by itself, between any two statements,
and what runs next would fail as if the store had. SQLite does roll back by itself when
a stop interrupts a write, so the rollback that then finds nothing is no failure. Any
other failure of a rollback is returned, or noted at Debug after a stop
(`tx.go`, `TestPerfTx_AStopLeavesTheEndOfTheTransactionToItsOwner`,
`TestPerfTx_AStopInterruptsAWrite`, `TestPerfTx_AStopEndsTheWaitToBegin`,
`TestPerfTx_AStopDuringACommitLetsItFinish`, `TestPerfTx_AFailedRollbackIsReported`,
`TestSyncStore_AStopWhileManyRowsAreWrittenSaysSo`).

The store does not own a mixed failure table, failure-role transitions,
timer-time stale-row cleanup, or a store-owned grouped condition projection.

Within that observation-findings boundary, pure reconciliation policy stays
separate from SQLite mutation. `buildObservationReconcilePlan` compares the
batch with the stored issues, by path, and says which paths lose their issue and
whether anything differs; the store then writes the batch's issues and clears
those paths inside one transaction. A path has one stored issue: what a batch
reports there replaces it, whatever its type. The issues of the twins
(`remote_name_twin`) are reconciled by the same function, as a batch of that one
type (`TestCommitObservation_ATwinReplacesAnotherIssueAtItsPath`). The helper
refuses a batch that reports an issue of a type it does not manage, before anything is written and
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
never written. What an issue says about truth is in its row of the issue
table (`truthVerdictForIssueType`, sync-domain.md), read through
`ObservationIssueBlocksLocalTruth` and `observationIssueBlocksRemoteTruth`:
every member has a stated verdict on the local and the OneDrive side of its
path, and on OneDrive's side of everything beneath it (only `remote_name_twin`
bounds a subtree by its type; the other subtree boundaries are read scope
keys). A value outside the enum, which only a programming error can produce
once the store has refused it, is unavailable truth on both sides of its path
rather than "not blocking". It bounds no subtree,
since nothing says what it would cover.

### Admin writes

Administrative write helpers are split by authority:

- store compatibility helpers diagnose incompatible DBs
- `store_reset.go` owns explicit delete-and-recreate reset, the rebind's
  identity clear and its record of the shared folders' folders

### Files begun on OneDrive

A new file is created as an empty item first and filled by ID second; until the
content is there, that empty item is a real OneDrive file (and a path-routed
upload session makes one too, L-34). The begun make on the item (`r_begun`) is
what says who made it (R-5.6.15): it is written before the request that creates
the file, and again with the ID OneDrive gave before the first content byte is
sent. It says nothing about any other file, so no change on OneDrive is ever
swallowed because of it.

What a look makes of a begun make (`Recognize`, sync-decision.md):

- An item at that name with the content meant for it, or empty, is the file
  sync was making. An empty one that should hold content has none of it yet, so
  the upload goes into that item by ID; if the user's file is gone here, the
  empty item is deleted
  (`TestRunOnce_InterruptedCreateFinishesIntoItsOwnPlaceholder`,
  `TestRunOnce_EmptyItemACrashLeftUnrecordedIsFinishedNotConflicted`,
  `TestRunOnce_PlaceholderOfACreateWhoseFileWasDeletedIsRemoved`,
  `TestRunOnce_EmptyItemOfAKilledCreateWhoseFileWasDeletedIsRemoved`).
- Other content there is somebody else's file, and both are kept
  (R-2.3.5).
- Nothing there proves nothing while the request may still arrive. The make
  stays begun as long as this side has the file and, once it has not, until a
  listing that began after the request ended does not show it. That is judged
  once both sides are taken in, so the look that finds the file gone here ends it
  (`TestRecognize_ACreateOlderThanTheListingMayStillCome`,
  `TestRunOnce_CreateIntentOfAFileRenamedAwayIsDropped`,
  `TestLoop_ReplanKeepsAFreshCreateIntentForTheBatchThatShowsItsFile`,
  `TestWatch_FreshIntentOfAGoneFileIsDroppedAfterTheNextRemotePoll`). A watch
  knows that from its polls: one counts when no create was under way at its
  start (`watchCreateAttempts`, sync-engine.md,
  `TestWatch_PollThatMayHaveMissedTheCreateKeepsTheIntent`).

An attempt known to have created nothing takes its note back, unless an earlier
attempt's create may have landed: a refusal short of a 409 says nothing of that
one (`TestUploadNewFile_RefusedRetryKeepsTheIntentOfAnEarlierLostCreate`). An
attempt that was canceled, or whose create ended without an answer
(`graph.ErrCreateOutcomeUnknown`), keeps it.

A retry of a lost create gets a 409. The executor claims the file of exactly
that name when it is live and empty, the note names no ID yet, and the note is
no older than `PendingCreateIntentTTL` (72 h, `CreateIsFresh`);
it uploads into it by ID with If-Match ([sync-execution.md](sync-execution.md),
`TestUploadNewFile_CreateWhoseAnswerWasLostIsFinishedByTheRetry`). Without such
a note a 409 claims nothing
(`TestUploadNewFile_ConflictNeverClaimsAFileThatIsNotItsOwnEmptyCreate`). An ID
found that way, not given by the create's answer, is marked (`Begun.Claimed`):
sync may fill that file, but nothing proves that this client made it.

A removed shared folder's store is deleted with makes still begun in it.
`ReadUnfinishedCreates` (`listUnfinishedMakes`, R-2.4.24) names the empty files
they stand for first. It leaves out those that are only claimed, which stay with
the people who share the folder, and those whose file here is empty too, since
the empty file on OneDrive may be the whole one
(`TestUnfinishedCreates_AreThoseWhoseItemOneDriveNamed`). The note says itself in
which folder on OneDrive the file was made (`Begun.ParentID`, written with the
item's ID and carried to the next try): the store has no ID for the synced folder,
so for a file made directly in it nothing else would tell that somebody has moved
it out since and made it theirs
(`TestShortcutCleanupRemovesTheEmptyFileOfAnUnfinishedUpload`). A note without that
folder names no file to remove.

A note survives a power loss: the store commits in WAL mode with
`synchronous(FULL)`, which syncs the log before a commit returns, and with
`fullfsync(ON)`, without which that sync ends in the disk's own cache on macOS
(`TestNewSyncStore_ACommitReachesTheDiskItself`). A loss that also takes
committed WAL frames (a disk that never honored the syncs, a copy restored
without the WAL) takes the note too, and what the step left is then read as what
the user did. No content is lost, but names are: nothing tells the empty item of a
create from another client's empty file, so both are kept, the local file renamed
to a conflict copy and the empty item downloaded at the path; a conflict copy just
renamed here is a file the user renamed, so OneDrive's file gets that name; and a
file a swap put aside on OneDrive keeps its temporary name.

### Remote twins

OneDrive keeps some canonically equivalent siblings as distinct items (live
probe L-33: U+FB2A next to U+05E9 U+05C1, U+1F71 next to U+03AC), and stored
names are NFC, so two rows of `remote_tree` can have one name in one folder. They
stay two items at one path, each with what is in it (`remoteTwin`). Each commit that
placed a twin, or that finds an issue of the kind, makes the
`remote_name_twin` issues those of the tree. What holds the twins back is each look at
the tree, not the issue: it leaves alone every two entries of one name in one folder,
with all that is in them (`layAnswers`), so neither twin syncs and nothing here is
deleted. The issue tells the user. When one of the two is deleted, moved or renamed,
the issue goes and the other syncs. A delete a live read proved (`ForgetRemoteItem`) does the
same as one OneDrive reported (R-2.12.6,
`TestCommitObservation_RemoteTwinsInOneBatchDoNotFailTheCommit`,
`TestCommitObservation_RemoteTwinRecoversWhenOneIsDeletedOrRenamed`,
`TestRunOnce_RemoteTwinsAreHeldAndTheDriveKeepsSyncing`).

### One window, one set of facts

Twins must be real: two items that still have one name in one folder once the
whole window is applied. A window can report a newcomer before the item whose
name it takes has left (a swap, save-as-new-then-rename, delete and re-create
across pages, or a full rescan that lists only the replacement), and
a folder's deletion before the move of what was in it. `treeWindow.apply`
(R-2.12.7) therefore:

1. believes the last report of an item about whether it is there;
2. puts every live item where it is reported, by its ID and its parent's ID;
3. then applies the deletes, each with what is still in the folder, so that what
   moved out of it stays.

An item of the window that ends as a twin of one the window says nothing about
means that the other is gone unreported (it went into a folder never synced here
that was then deleted): it waits as a twin until the full check this brings
forward (`windowMissesADelete`, R-2.17.2,
`TestCommitObservationWindow_MissesADeleteWhenAnItemIsAtAnUnreportedOnesPath`,
`TestRunOnce_AFileSwappedIntoADeletedFolderDoesNotStopTheDrive`). It is not
deleted as stale: a genuine canonically equivalent twin is exactly such a row,
and deleting it would read as a remote delete and plan a local one.

## Read Responsibilities

Read-only store helpers are intentionally narrow:

- raw/narrow reads for `local_state`, `observation_state` and the views
  `remote_state` and `synced`
- raw/narrow reads for `observation_issues`
- raw/narrow reads for `retry_work` and `waiting_work`, and for the work of both
- raw/narrow reads for `block_scopes`
- derived read helpers that compose only those durable authorities into
  query-scoped debug views such as per-path truth availability

`status` composes directly from those authorities plus counts derived from
`synced` and `remote_state`. The store must not own grouping or rendering
policy for `status` or watch summaries, and it keeps no last-sync history table.
Shared condition-family grouping and ordering belong to
`internal/sync/syncdomain` (`condition_keys.go`, `issue_table.go`), while raw grouped projection over durable
authorities belongs to `internal/sync/syncstore/condition_projection.go`; neither
responsibility belongs to store query helpers.
Store maintenance must also keep `block_scopes` honest:

- a scope stays until its next trial is due, whether or not anything is blocked
  under it: a `Retry-After` is about the drive, so the file that waited for it
  can go and what is there in its place waits as long
- past that time a scope that nothing waits for has nothing to trial, and
  `PruneBlockScopesWithoutWork` deletes it

The engine ends a scope by the same rule (`saveScopes`). A scope that
holds nothing up is not shown: `ProjectStoredConditionGroups` skips it.

Pruning a scope removes only the scope row; `retry_work` names no scope and is
left alone.

`block_scopes` persists only:

- `scope_key`
- `trial_interval`
- `last_try_at` and `wait`, whose sum is the next trial

`scope_key` remains the durable identity used by `waiting_work`, while in-memory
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

Read-denied subtree boundaries do not persist as `block_scopes`. They remain
tagged on `observation_issues` via `ScopeKey`, and truth-status reads derive
blocked descendants from those boundary facts.

`store_inspect.go` owns the read-only inspector and what it reads:
`DriveStatusSnapshot`, the raw durable authorities and counts for `status`;
`DriveConditions`, the part of it that keeps items from syncing, which an engine
reads alone (`SyncStore.ReadDriveConditions`), since it costs nothing on a
healthy drive while each count goes through every item; and what the store at a
path has recorded as synced (`ReadSyncedItems`). Truth availability over
requested paths is derived from `observation_issues` and their boundary-tagged
`ScopeKey` facts by `syncdomain.NewTruthAvailabilityIndex`, without materializing
fake durable descendant rows.

The inspector opens the store `mode=ro` and `query_only` and takes no lock: a
reader runs beside a live engine. Every writer outside an engine holds the
store lock first (sync-engine.md, Sync root and store ownership).

`DriveStatusSnapshot.RemoteDriftItems` (status "Remote changes") counts the
items of `remote_state` that are new, at another path or of another type, those
gone from it, and the files whose content changed. What a content change is, the
decision alone says (`contentChanged` in `syncdecide`): it gives the side of the
item another version, and the `synced` view's `remote_changed` and
`local_changed` compare that with the version both sides agreed on. A comparison
of hashes here would be a second rule: the view shows the agreed hash of a side
only while that side still has it, so an edit that a one-way sync may not carry
over would stop counting with the plan that found it
(`TestDriveStatusSnapshot_AnEditTheModeHoldsBackKeepsCounting`). A folder's times
are never compared (R-2.10.48). The rows are read,
not counted, and `ReadDriveStatusSnapshot` keeps those the drive's
`ContentFilterConfig` makes `Visible`: a drive limited by `included_dirs` observes the
whole account's change list, and counting it all reported thousands of pending
remote changes forever (`TestReadDriveStatusSnapshot_RemoteDriftCountsOnlyTheSyncScope`).
A shared folder's store is read with the drive's filter for its folder
(`ContentFilterConfig.In`, `TestBuildChildStatusDrive_ReadsTheStoreAsASharedFolder`).

`DriveStatusSnapshot.LocalDriftItems` (status "Local changes") is the local
half, by the same rule: a `local_state` row without a synced row, a synced row
without a `local_state` row, a type change, or a file whose content changed; the
root row is not an item. An edit counts from the decision after the scan that
finds it until its upload lands, and the drive is `syncing` or `pending` rather
than `up_to_date` while the engine still owes a transfer for it (R-2.10.50)
(`TestReadDriveStatusSnapshot_LocalDriftUsesTheDecisionsContentTest`).

`ReadDriveStatusSnapshot` reads the whole snapshot in one read
transaction, so a writer that commits between two of its queries is seen in
full or not at all, never as an issue without the retry row committed with it
(`TestReadDriveStatusSnapshot_AWriteBetweenItsReadsIsNotSeenHalf`).
`sqlListRetryWorkRetrying` is the one definition of "Retrying": rows of work that
waits for no scope and that no user-clearable condition refused, with at least three attempts, and
`RetryingItems` is the number of rows it lists
(`TestReadDriveStatusSnapshot_RetryingIgnoresBlockedAndLowAttemptRows`).
`SyncedFileCount`, the number a rebind of the sync folder asks to confirm, is
one count of the synced state and reads nothing else of the store
(`TestSyncedFileCount_ReadsTheSyncedStateAlone`).

Unresolved work: `DriveStatusSnapshot.UnsyncedIssueCount`
(`condition_projection.go`) counts the observation issues in a snapshot that
keep a file unsynced: an issue counts when `status` lists it
(`storedConditionListed`, the filter `ProjectStoredConditionGroups` applies)
and its type leaves a file unsynced (`IssueTypeLeavesFileUnsynced`,
sync-domain.md). Retry work is not read, because every retry row a live pass
leaves belongs to a step of that pass's plan, which the run already counts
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

Whether something is the drive's own is asked of `items` alone (`HasOwnAt` by path, `HasOwnFolder`
by identity): both sides have had it, or it has begun to go up, and one has it still. By path, an item counts only
where the side that has it has it now, this one first. `HasOwnFolder` has no index and reads
all items, so it is asked only of a folder found at the place of a shared folder whose own
folder is not known. `IsProvenOwn` reads the same and asks for more, a creation time for a
folder: the scan and the watch ask it once for what they find at a name kept for a shared
folder. The `synced` view leaves out an item that OneDrive deleted and the drive keeps here,
so it is not asked
(`TestSyncStore_WhatIsTheDrivesOwn`).

## State-DB Diagnosis And Reset

Two store-owned helpers isolate DB lifecycle policy:

- `store_compatibility.go` opens an existing DB, classifies unreadable or
  unsupported stores, and returns typed incompatible-store errors. The one
  store it changes is one an older version wrote: `schema.go` reads the
  generation marker before it compares the shape (`readableStoreGeneration`,
  a `storeGenerationError` that knows which side of the current generation it
  is on), and an older one is rebuilt in place, its family deleted the
  database last and a canonical store bootstrapped, while the engine holds the
  store lock (R-2.5.9). The state is a cache of local and remote truth and a
  store that remembers nothing plans no delete (sync-decision.md), so this is the reset `drive reset-sync-state` does, run when no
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
  `ok`, or `SQLITE_CORRUPT`, `SQLITE_NOTADB` or an unknown schema format while the schema is read, is the `corrupt` reason
  with the same reset guidance (R-2.5.8). A damaged `remote_state` b-tree can
  hide rows, and a hidden row reads as a remote delete, so startup refuses the
  DB instead of planning from it. `quick_check` skips `integrity_check`'s
  index cross-check, which keeps it linear and cheap enough for every open.
  Only damage is `corrupt`: a check that fails for another reason (a
  canceled context, `SQLITE_BUSY`, an I/O or scan error) is an ordinary
  startup failure, never a reason to reset (`integrityCheckFailure`). An open
  that fails is judged by the same rule: only another version, another shape,
  no readable marker or damage makes a store incompatible, and every other
  failure (a full disk, no free file handle, a denied right, a lock, a stopped
  start) is returned as it is (R-2.5.5), a full disk by that name, since SQLite
  calls it an I/O error (`IsLocalDiskFull`). `sync --watch` then exits 1, which a
  service manager restarts, and not 65, which it does not (R-6.6.31). A family
  file that cannot be checked is an error, never absent (`StateDBFamilyExists`)
- `store_reset.go` deletes one drive's DB file family and recreates a fresh
  canonical DB in place. The family is `config.StateDBFamily` (config owns it
  with the state DB paths, so its own discovery uses the same list): the
  `-wal`, `-shm` and `-journal` sidecars, then the database, last. Every
  delete of a store (reset, purge, a shortcut child's cleanup) takes all of
  them in that order. The record of the shared folders beside it is not of the family. The database goes last so that a delete cut short leaves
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
delete-and-recreate step.

## Reading The Synced State

The synced state is what the items say when it is asked. Nothing outside the store
keeps it: a scan holds what is in the folders it is in, one from the sync folder down
to the one it reads, and drops each when it has done with it. So there is no copy that
a later write makes untrue, none to bring up to date and none to compare with the
store.

The questions are in `store_read_synced.go`: all of it (`Synced`), what is in a folder
(`SyncedIn`), what is at a path (`SyncedAt`), what stands here still at a path, or as a
file above it (`StandsAt`), what has an ID (`SyncedByID`) or had a file
number (`SyncedWithInode`), which items only this side has with one of some file numbers
(`OnlyHere`, by the paths here, since these were synced nowhere), the folders that are not synced any more
(`UnsyncedFolders`) and how many items there are (`CountSynced`). Each query is
read to its end before the next, because the store has one connection: a second
question while rows are open would wait for itself.

A question about an item by its own path compares names as they are spelled, by the index.
One about what has a name goes by OneDrive's rule (`namekey`, `name_key` in SQL):
`StandsAt`, where nothing is spelled so, and `GetRemoteStateByPath`. No index holds the
keys: one made by a function of this program would be wrong, and `quick_check` would not
say so, once a new Unicode table gives a name another key.

Two views say what is synced. `synced_items` says which items are and with which
facts, `synced` adds their paths by going down from the sync folder. A question about
a folder goes down to that folder only, name by name, and one about an item goes up
from it. A synced item can be in a folder that is not synced any more, as when
OneDrive deleted the folder after something was moved out of it. No answer about
the folder above leads there, so who goes through the state folder by folder
starts at the sync folder and at each of `UnsyncedFolders`
(`TestSynced_EveryQuestionHasTheSameAnswer`). A scan that did not would take a file
that moves behind its back for a deleted one
(`TestFullScan_WhatIsInAFolderThatIsNotSyncedAnyMoreIsNotGone`). The sync invariant suite reads the
state both ways after every scenario, model round and crash recovery.

What this costs in time and saves in memory is in
[sync-decision.md](sync-decision.md), A Part of the Drive.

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
`synchronous(FULL)`, `fullfsync(ON)`, foreign keys, a busy timeout of `storeBusyTimeout`
(5 s), which the end of a caller's context cuts short, and a journal size limit of `storeJournalSizeLimitBytes` (64 MiB).
`_txlock=immediate` has every transaction take the write lock as it begins: SQLite
does not wait where a transaction that began with a read goes on to write
(`TestStore_AWriteWaitsForAnotherConnection`, `TestStore_AStopEndsTheWaitOfAWrite`).
`ReadLook` writes nothing but temporary tables and begins as a reader
(`beginPerfReadTx`), so it waits for no writer.
A test's store, opened through the test helpers (`syncstoretest.TestStoreHooks`,
the engine tests' `newTestEngineInputs`),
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

`acceptSchema` reads the generation first. A store of this generation is opened
only when each table, index and view is exactly as this version makes it,
compared with a store just made in memory; otherwise it is refused with the
reset guidance (R-2.5.5). An empty database gets all of it in one transaction.
A changed schema is a new store generation, never a bridge from the old one.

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

- what to do about an item, and in which order
- retry scheduling policy
- worker dispatch
- status rendering policy

Those concerns belong to the engine or CLI.
