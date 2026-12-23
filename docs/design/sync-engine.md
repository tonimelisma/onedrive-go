# Sync Engine

GOVERNS: internal/cli/sync_flow.go, internal/cli/sync_runtime.go, internal/sync/api_types.go, internal/sync/debug_event_sink.go, internal/sync/doc.go, internal/sync/engine*.go, internal/sync/engine_config.go, internal/sync/engine_debug_events.go, internal/sync/engine_runtime*.go, internal/sync/engine_watch*.go, internal/sync/observation_findings.go, internal/sync/permission_evidence.go, internal/sync/permission_handler.go, internal/sync/permission_probe_local.go, internal/sync/permission_probe_remote.go, internal/sync/permissions.go, internal/sync/permissions_rdonly_bsd.go, internal/sync/permissions_rdonly_linux.go, internal/sync/report_left_work.go, internal/sync/engine_shortcut_alias_mutation.go, internal/sync/syncshortcut/shortcut_root_lifecycle.go, internal/sync/syncshortcut/shortcut_root_publication.go, internal/sync/watch_condition_log.go, internal/sync/watch_summary.go, internal/sync/unfinished_creates.go

Implements: R-6.2.17, R-2.1, R-2.1.7, R-2.12.8, R-2.8.21, R-2.15.3, R-2.8.3, R-2.8.5, R-2.8.6, R-2.8.7, R-2.8.8, R-2.8.9, R-2.8.10, R-2.8.11, R-2.10, R-2.14, R-2.16.2, R-2.16.3, R-6.3.4, R-6.3.5, R-6.6.17, R-6.6.30, R-6.8.24, R-6.8.25, R-6.3.8, R-6.3.9, R-6.3.10, R-6.10.29, R-2.4.18, R-6.10.31

## Overview

The engine is the single mounted content-root runtime owner. It coordinates:

- observation
- planning
- publication-only action commits
- execution
- durable outcome writes
- retry and trial scheduling
- scope lifecycle
- watch-mode refresh and maintenance work

The target engine persists durable content-sync status through three authorities:

- `observation_issues`
- `retry_work`
- `block_scopes`

It does not use a mixed failure table as durable control state.
Parent namespace engines also persist parent-owned shortcut alias lifecycle in
`shortcut_roots`. Those rows protect child-root paths from ordinary parent
content planning, record parent-scoped blockers and retries, and declare child
runner/cleanup publications for the control plane. They are not child content retry state: child
engines still own `observation_issues`, `retry_work`, and `block_scopes` for the
shared-folder target content inside the child projection.

`retry_work` and `block_scopes` are engine-owned control state, not
best-effort diagnostics. If the runtime cannot durably record or transition
required retry/scope state after an exact action result or admission decision,
it fails closed and terminates the current runtime. Product-facing last-sync
history is not a durable engine authority.

`observation_findings.go` is the engine-owned constructor boundary for
observation batches. Engine orchestration chooses when to reconcile those
batches durably or into a scratch planning store, but callers should not
assemble overlapping observation-managed batch shapes ad hoc. A batch's
managed types are the conditions it replaces: the local batch manages every
issue type a local scan reports (`LocalObservationManagedIssueTypes`, listed
in `sync-observation.md` under "Unavailable Is Not Absent"), so the full scan
that no longer reports a finding clears it, and the remote batch manages the
two root read issue types, `remote_read_denied` and `remote_root_not_found`,
so the next root observation replaces whichever one an earlier answer left
and a read that succeeds clears either
(`TestRootObservation_AnswerDecidesTheStoredRootIssue`); the release of a
removed shared folder that cannot be read reconciles the same batch empty.

## Ownership Contract

- Owns: single-mount runtime orchestration, watch-mode mutable state,
  worker-result classification, retry/trial scheduling, and scope lifecycle.
- Does Not Own: SQLite schema, Graph normalization, config parsing, or
  multi-mount daemon lifecycle. It holds no SQL text, table name or store
  transaction: every pass plans from the one store read
  `SyncStore.ReadPlanningSnapshot` (sync-store.md), in a one-shot pass, a dry
  run's scratch store and every watch replan, and hands the snapshot to the
  planner, which decides its rows (`Planner.PlanSnapshot`, sync-planning.md)
  (`TestEngineSources_CarryNoSQL`).
- Source of Truth: durable sync state in `SyncStore`, plus engine-owned
  in-memory runtime state for the currently running session.
- Allowed Side Effects: coordinating observers, planner, executor, and store
  writes through injected boundaries.
- Mutable Runtime Owner: `engineFlow` is the single per-run mutable owner.
  One-shot and watch both execute through that same runtime state; watch keeps
  it alive across timer ticks and observation batches. The `Engine` itself is
  fixed after construction apart from the owners it holds: the protected
  roots are a `protectedRootSet` (`engine_protected_roots.go`) that guards
  itself, read through `current` (a copy: by every observer build, which the
  loop, the full-refresh goroutine and the expired-delta recovery each do, and
  by housekeeping), because its `refresh` runs on the
  loop goroutine before every observation and off it on three goroutines: the
  full-refresh goroutine, the remote observer's expired-delta recovery, and
  the multisync orchestrator's goroutine, whose final-drain acknowledgement
  through `ShortcutChildAckHandle` reconciles the shortcut roots (R-6.3.4).
- Error Boundary: the engine translates observer, planner, executor,
  permission, and store outcomes into engine-owned reports, retries, scope
  transitions, and durable authority writes.

## Verified By

| Behavior | Evidence |
| --- | --- |
| A one-shot sync runs further passes while the previous pass's plan left work for the next (moves, re-keys, conflict copies, deferred or dropped work), up to four, never in dry-run and never after a pass that made no progress or failed an action; its report adds up every pass. Watch replans by itself once such a plan settles (R-2.1.7). | `TestRunOnce_OneShotUploadsLocalEditInsideFolderRenamedOnline`, `TestRunOnce_OneShotDryRunPlansOnePass`, `TestRunOnce_RemoteMoveWithLocalEditMovesThenUploads`, `TestRunOnce_SwapOfTwoNamesConverges`, `TestRunOnce_BothSidesRenamedIdenticallyKeepsTheRemoteEditPending`, `TestRunWatch_FinishesWorkTheBootstrapMovesLeaveForTheNextPass`, `TestRunWatch_FinishesTheRemoteEditBehindARekey`, `TestReport_WithPassAddsWorkAndKeepsTheLastHeldState`, `TestOneShotFollowUp_StopsWithoutProgressOnFailureAndAtTheBound` |
| One-shot sync remains a bounded observe-plan-execute run without a live user-intent mailbox. | `TestBootstrapSync_NoChanges`, `TestBootstrapSync_WithChanges`, `TestOneShotEngineLoop_ClosedResultsStillProcessBufferedRetryWork`, `TestOneShotEngineLoop_UnauthorizedTerminatesAndDrainsQueuedReady` |
| Dry-run one-shot sync builds a preview without executor, durable cursor commits, durable observation-findings writes, or shortcut child publication, while normal engine startup/store/close housekeeping still runs. | `TestRunOnce_DryRun_NoExecution`, `TestLoadDryRunCurrentObservation_ObservationFindingsStayScratchOnly`, `TestLoadDryRunCurrentObservation_LocalObservationFindingsStayScratchOnly`, `TestRunOnce_DryRun_MountRootDoesNotSaveScopedDeltaToken` |
| A plan with a row outside the decision table stops that drive's pass before anything executes (R-6.2.16, `sync-planning.md` Decision Table Kinds). Every unclassified row carries its decision inputs (`syncplan.DecideComparisons`, `reconciliationRowOf`, `DecisionState.Inputs`), so one-shot `sync` returns `sync: planning actions: sync: planner state is outside the decision table: "<path>" (comparison ..., reconciliation unclassified; <input>=<value> ...)`, and a watch replan ends with `sync: watch replan build_current_plan: ` before the same text, which ends the drive's runner for the R-2.8.11 restart backoff. No reachable state is unclassified, so the tests remove one rule from the table through the test-only `decideOverride`, a `syncplan.Decider` the run hands the planner (`engineFlow.decider`; nil in production). | `TestRunOnce_UnclassifiedRowFailsThePassNamingThePath`, `TestRunSteadyStateReplan_UnclassifiedRowEndsTheReplanNamingThePath` |
| A failure that names a scope whose detection window is not crossed yet, and whose scope is not active, is persisted as timed retry work carrying the scope as evidence (`decisionAsScopeEvidence`), never blocked under a scope that does not exist; the activating failure alone is recorded blocked first. At startup, after empty scopes are discarded, blocked rows that reference no `block_scopes` row (since generation 29 only rows under a read boundary can) are made due (`ReleaseOrphanBlockedRetryWork`), which healed stores earlier builds left with such rows (R-2.10.33; live on 2026-11-03: one 507 below the quota window left two rows blocked across a restart). | `TestRunOnce_AQuotaRefusalBelowTheWindowIsTimedRetryWorkNotABlock`, `TestRunOnce_ThreeQuotaRefusalsActivateTheScopeAndBlockTheRows`, `TestRunOnce_ABlockedRowWhoseScopeIsGoneIsReleasedAtStartup` |
| A one-shot sync whose pass left work under a pause OneDrive asked for (a drive throttle or the service scope still blocking, `EarliestPauseTrialAt`; the pass counts the refused requests as failed and holds the rest, so the held work is counted from the blocked retry rows, `countWorkBlockedUnderPause`) waits for that scope's trial when it is within `oneShotScopeWaitLimit` (ten minutes) and passes again within the four-pass bound (`oneShotScopeWait`, through the `engineHooks.wait` seam: tests on a manual clock skip the wait unless they advance their clock in it); a longer pause is logged and left to the next sync (R-2.1.7). | `TestRunOnce_WaitsOutAShortPauseBeforeTheNextPass`, `TestRunOnce_LeavesWorkBehindAPauseLongerThanTenMinutes` |
| A one-shot sync whose pass gave up on an action as superseded (`applySupersededCompletion`, counted in `runResults.superseded` and reported as `Report.Superseded`) passes again within the pass bound even when nothing succeeded (`oneShotFollowUp`), since the next plan sees the fresh truth; a 412 on a folder move while a file inside changed online used to leave both for the next sync (R-2.1.7). | `TestRunOnce_ReplansASupersededMoveInTheSameRun` |
| One page of the change list is fetched through `fetchDeltaPageWithRetry` (`retry.DeltaPagePolicy`, four attempts, 2 s doubling to 8 s on the observer's clock): a 5xx, a transport failure (a request that timed out among them, R-6.8.29) or a 429 with a Retry-After within `deltaPageRetryAfterLimit` (two minutes, waited as given) is tried again before `fetchPage` returns the error; other 4xx, an expired cursor and a longer Retry-After surface at once, and the loop stops only when its run has ended (`RunEnded`). The sync client set dispatches once by design, which is right for actions the engine retries itself but made one 504 on page 2 of 32 fail a whole one-shot run (R-2.15.5). | `TestFullDelta_RetriesAServerErrorOnAPage`, `TestFullDelta_WaitsAShortRetryAfterOnAPage`, `TestFullDelta_ALongRetryAfterOnAPageIsLeftToTheCaller`, `TestFullDelta_AClientErrorOnAPageIsNotRetried`, `TestFullDelta_GivesUpAPageAfterItsAttempts`, `TestFullDelta_RetriesATimedOutPageUpToItsPolicy` |
| The local permission probe makes a folder that can be listed but not written (mode 0555, an ACL) the boundary of a write denial into it (`isDirWritable`), so the directory gets one scope with a timed write trial instead of each file its own retry; a per-file denial is recorded with its condition, on the durable curve, and said once (R-2.10.13, R-2.10.71). | `TestPermHandler_HandleLocalPermission_UnwritableParentIsAWriteBoundary` |
| The engine decides three things per issue type in switches that name every member (sync-domain.md), each held by a test that reads the members from source: the retry curve (`retryDelayForCondition`: a name collision and a folder too large to verify wait on the durable curve whatever their class, every other member keeps the reconcile curve or is made durable by `ClassActionable`, and a value outside the enum waits on the durable curve), the boundary scope permission evidence names (`scopeKeyForPermissionEvidence`: the two local permission denials, a read-only filesystem and a remote write denial; every other member and a non-member name none, which the store refuses for blocked work), and the wording a block scope starts with (`blockScopeActivationWording`: throttling, an outage, a full drive, a full disk and a read-only filesystem in their own words, every other condition in words after the scope). Whether a condition clears without the user is one switch over every condition key (`ConditionClearsAutomatically`: throttling and an outage), which sets the block-scope line's level (Info, else Warn; `blockScopeActivationLine` derives it from the issue type's family) and keeps the watch condition summary below a warning (`watchConditionSummaryAddsActionable`); every condition key is labeled in user words by a switch over every key (`conditionLabelText`), and only a key outside the set is worded by its name. A failure kept as retry work with no condition is summarized under `transient_failure` (`noConditionSummaryGroup`), a log value and not an issue type (R-2.10.71, R-2.10.13, R-6.6.30, R-6.6.12). | `TestRetryDelayForCondition_EveryMemberIsDecided`, `TestScopeKeyForPermissionEvidence_EveryMemberIsDecided`, `TestBlockScopeActivationLine_EveryMemberIsDecided`, `TestBlockScopeActivationLine_AgreesWithTheFamilyVerdict`, `TestConditionClearsAutomatically_EveryKeyIsDecided`, `TestConditionLabel_EveryDeclaredKeyHasALabel`, `TestEngineFlow_LogFailureSummary_GroupsFailuresWithNoConditionApart` |
| One-shot and watch share the same admission/runtime contract, while watch alone keeps the runtime alive for future timer release. | `TestWatchRuntime_ArmRetryTimer_KicksImmediatelyWhenRetryIsDue`, `TestReleaseDueHeldRetriesNow_ReleasesHeldRetryEntriesOnly`, `TestReleaseDueHeldTrialsNow_ReleasesFirstHeldScopeCandidateAsTrial`, `TestPhase0_OneShotEngineLoop_TrialSuccessMakesFailuresRetryableAndReinjectableWithoutExternalObservation` |
| After a throttle, re-admission ramps from a bounded batch released in held order, a further 429 re-blocks and restarts the ramp, admitted work a scope activation blocks is taken back from the watch and one-shot outboxes, and a one-shot pass that ends with such work still held reports it as left for the next sync (`Report.LeftForNextSync`, the planned work neither completed nor failed; the summary counts it as "will be retried"), the scope row is deleted with its last blocked rows, and the 429s an episode costs stay bounded by the transfers in flight (R-6.8.24). | `TestRunOnce_ThrottledBacklogRampsInsteadOfFlooding`, `TestNextReleaseAllowance_RampsFromTheWorkerCountAndDoubles`, `TestEngineFlow_TrialSuccess_ReleasesOneBatchAndKeepsTheScopeOnProbation`, `TestEngineFlow_ThrottledMemberDuringProbation_ReblocksRetiresTheOutboxAndResetsTheRamp`, `TestWatchRuntime_ScopeActivationRetiresAdmittedWorkItBlocks`, `TestOneShotRunner_ScopeActivationRetiresPendingOutbox`, `TestSyncStore_ReleaseScopeWork_RemovesTheScopeWithItsLastBlockedRows`, `TestSyncStore_ReleaseScopeWork_EmptyBatchRemovesAScopeWithoutBlockedWork`, `TestSlowStartThresholdAfterThrottle_RemembersHalfTheBatchThatDrewThe429`, `TestSyncStore_BlockScope_Roundtrip`, `TestEngineFlow_ReleaseScopeBatch_ReportsThroughRuntimeSignals` |
| A released ramp batch's members are admitted at distinct instants spread over a one-second window on the engine clock, the trial at the Retry-After deadline is not jittered, the watch loop wakes for a parked member by its admit timer and a one-shot pass waits for its parked members in-loop and still completes (R-6.8.24). | `TestReleaseJitter_OneShotBatchIsAdmittedOverAWindow`, `TestReleaseJitter_OneShotBatchUnderReverseDispatch`, `TestWatchRuntime_ParkedBatchMembersWaitForTheirAdmitInstant` |
| A fresh plan opens into its backlog with two of a drive's actions in flight, doubling per round of successful completions up to the worker pool size; a 429 during the slow start hands the drive to the throttle scope, a plan that starts under a persisted scope is the scope's from the start, and the next fresh plan starts over (R-6.8.25). | `TestColdStart_OneShotRampsInFlightFromTwo`, `TestColdStart_OneShotHandsOverToTheThrottleScopeAndResetsPerPlan`, `TestWatchRuntime_DispatchIsGatedByTheColdStartAllowance`, `TestColdStart_AllowanceDoublesPerRoundToThePoolSize`, `TestColdStart_HandOverOpensTheTargetToTheScope` |
| Superseded action completions retire exact stale work without success, ordinary retry, blocker mutation, or old-plan dependent admission. | `TestClassifyResult_LocalPersistenceAndScopeRouting`, `TestEngineFlow_ProcessNormalDecision_SupersededRetiresSubtreeWithoutRetryOrSuccess`, `TestEngineFlow_ProcessTrialDecision_SupersededClearsExactRetryAndDiscardsEmptyScope`, `TestOneShotEngineLoop_SupersededCompletionRetiresDependentsWithoutSuccessOrRetry` |
| Admission validates ready actions against committed current truth before worker dispatch. Remote mismatches retire old-plan work as superseded, do not persist ordinary retry work, do not release dependents, and dirty watch mode for replacement planning. | `TestEngineAdmissionFreshness_RemoteMismatchRetiresWithoutDispatchOrDependents` |
| Canceled worker/admission freshness checks fail closed without store reads or side effects. A stopping run's completion, a scope trial's included, makes no permission probe and admits nothing (`isStoppingRun`): its newly-ready frontier completes as shutdown without a freshness read, a held row or a publication, and its due held work stays held. | `TestActionFreshness_CanceledContextFailsClosedWithoutStoreRead`, `TestOneShotRunner_HandleOneShotCompletion_AfterCancelCompletesReleasedReadyAsShutdown`, `TestEngineFlow_AStoppingRunAsksOneDriveNothing`, `TestEngineFlow_AStoppingRunAsksOneDriveNothingForATrial`, `TestEngineFlow_AStoppingRunReleasesNoHeldWork` |
| Post-sync housekeeping skips the transfer-artifact cleanup for a pass whose protected-root refresh failed, warns once per failure streak and resumes when the store reads again; a failing trash purge is one Warn naming the trash directory per streak, Debug on repeats, Info on recovery (R-6.6.30). | `TestPostSyncHousekeeping_SkipsTransferCleanupWhenProtectedRootsCannotBeRead`, `TestPurgeExpiredTrash_WarnsOncePerFailureStreak`, `TestPostSyncHousekeeping_SkipsProtectedShortcutRoots`, `TestPostSyncHousekeeping_SkipsConfiguredChildRoots`, `TestPostSyncHousekeeping_RespectsIncludedDirs` |
| A store failure while clearing `retry_work` after a successful action is returned from the completion path, and a store failure reading the persisted remote block scopes is returned from the 403 probe, and fails the completion, a scope trial's included, instead of answering "no blocked boundaries" or recording the 403 as ordinary retry work. | `TestClearRetryWorkOnSuccess_StoreFailureIsReturned`, `TestClearRetryWorkOnSuccess_RemovesResolvedRetryRow`, `TestPermHandler_Handle403_BlockScopeReadFailureIsReturned`, `TestEngineFlow_ProcessActionCompletion_BoundaryReadFailureFailsTheCompletion`, `TestEngineFlow_ProcessTrialDecision_BoundaryReadFailureFailsTheCompletion` |
| Repeated supersedes of one action are visible: Debug on each, one Warn per streak, reset on success. From the streak threshold the action is parked in retry_work with exponential backoff (30 s doubling to 1 h), so a wedge is a slow retry visible in status instead of a hot replan loop in watch mode (R-2.8.11). Only consecutive supersedes count: any other completion of the action, or a plan without it, resets the streak. | `TestRecordSupersede_WarnsOnceWhenTheSameActionKeepsGoingStale`, `TestPruneSupersedeStreaks_ForgetsActionsTheNewPlanLacks`, `TestApplySupersededCompletion_ParksTheSameActionAfterAStreak`, `TestSupersedeParkDelay_DoublesToACap`, `TestRunOnce_RandomizedBidirectionalEditsConverge` |
| Every ready frontier leaves through one engine-owned dispatch order (`engineHooks.dispatchOrder`, nil in production), and a test can serialize the worker pool to one worker (`engineHooks.serializeWorkers`), so a test pins the execution order forward, reversed or seeded-shuffled (R-6.10.31). A second hook (`engineHooks.recordFrontier`, nil in production) is told every publication-only action the engine applies and every action a frontier dispatches, after the dispatch order and also for a frontier of one action or of publications alone; it receives copies, so it records without being able to reorder, and the model test keeps it in its transcript. Every TestRunOnce_ scenario also passes with the frontier reversed, and one model-test seed replays the same actions and trees, as twenty runs of each of the chaos seeds 1, 2, 50 and 79 do (`TestModel_ChaosSameSeedReplaysIdentically`, R-6.10.34). `ONEDRIVE_GO_DISPATCH_ORDER=forward|reverse|shuffle:<seed>` runs the package's test engines under one order. The reversed re-run and the replay are exhaustive tests: `go test -short` (the per-PR `verify quick` lane) skips them (`SkipInShort`), and the full profiles and nightly CI run them. | `TestReverseDispatch_RunOnceScenariosPass`, `TestReverseDispatchTable_ListsEveryRunOnceScenario`, `TestModel_SameSeedReplaysIdentically`, `TestRecordFrontier_OneActionPassLeavesItsRecord`, `TestRecordFrontier_PublicationOnlyPassLeavesItsRecord`, `TestRecordFrontier_RecordsTheOrderTheFrontierLeavesIn` |
| Timing-dependent watch behavior is tested on a virtual clock (`InVirtualTime`, a `testing/synctest` bubble): the real timers run and the tests state exact durations -- one quiet period after the last signal, the max wait under sustained churn, one write-coalescing hash one cooldown after the last write, the safety scan at its interval -- without real waiting. | `TestDirtyBuffer_VirtualTime_FlushesOneQuietPeriodAfterTheLastSignal`, `TestDirtyBuffer_VirtualTime_ContinuousSignalsFlushAtExactlyTheMaxWait`, `TestHandleWrite_VirtualTime_RapidWritesCoalesceIntoOneHash`, `TestWatch_VirtualTime_SafetyScanFindsAMissedFileAtItsInterval` |
| One invariant assertion (`assertSyncInvariants`) checks a converged sync for the model test and key scenarios: a further pass changes nothing; the trees agree; every content either side held is still on a side, in the fake OneDrive's recycle bin or versions, or in the local trash; integrity and foreign-key checks pass; no `:park:` rows; baseline agrees with remote_state and local_state; retry_work, held deletes and pending creates are empty; no partials or upload sessions remain, and no empty file on either side outside an explicit allowance: the paths a scenario that syncs zero-byte files on purpose declares (`syncHarness.emptyFilesAllowed`) and the lost-WAL crash variant's placeholders, by item, with the hard links and renamed copies the user makes of them, by the file's identity (`syncHarness.allowCopiedPlaceholders`), so a lost claim's empty file at an ordinary name fails as one at a conflict-copy name does. | `TestStrayEmptyFiles_EveryEmptyFileNeedsAnAllowance`, `TestRunOnce_RandomizedBidirectionalEditsConverge`, `TestRunOnce_ItemMovedIntoRemotelyDeletedFolderIsDeletedLocally`, `TestRunOnce_RemoteMoveChainIntoVacatedPathConverges`, `TestRunOnce_RemoteFileReplacedByNonEmptyFolderWithLocalEditKeepsBoth` |
| The model test's operations cover the shapes that found most sync bugs: beyond create, edit, delete, move, mkdir and type change, a remote swap, a remote delete and re-create at the same path, the same rename on both sides, divergent renames, a local move with a remote edit and the reverse, a hard link, a move then re-create, a folder rebuilt with new inodes, case-only renames (on a case-sensitive filesystem), cross-side case-variant creates, percent and plus names, and wiping a side, whose first pass must hold the deletes. The model plays the user who renames a name collision the engine reports, and advances the engine clock past retry backoff between passes. The model test, its replay, chaos and crash variants, the planner model and the reconcile matrix are the exhaustive tier: skipped under `go test -short` (the per-PR lane), run by `verify public` and nightly CI; the named TestRunOnce_ scenarios they generalize stay in the short lane. | `TestRunOnce_RandomizedBidirectionalEditsConverge` |
| A process killed at a commit boundary recovers: crash points after OneDrive moved an item, after a local rename, after a new file's empty item exists but before its record (only the intent knows it is ours), after an upload reached OneDrive, after a download was renamed into place, after a local delete moved the file into the trash under a still-pending entry, after OneDrive deleted an item, after a replacing local move took the file at its destination into the trash and before it renamed, and before an observation window or an action outcome commits (`crash_points.go`; the `CrashAt` hook of `syncexec.Hooks` and of `syncstore.Hooks`, nil in production). A fresh engine on a snapshot taken at each point (committed database, local tree with its file identities, OneDrive as it is) converges with nothing lost, and so does one whose database lost every commit since the last checkpoint. At the replacing move's point a test of its own also holds the state the crash leaves: with the database as committed, the next plan finishes the move, deletes nothing on OneDrive and keeps the displaced file in the trash once (`TestCrashRecovery_ReplacingMoveBetweenItsTwoStepsFinishesTheMove`). At the two delete boundaries the file deleted on OneDrive is in the local trash exactly once and restores, the file deleted locally is deleted on OneDrive exactly once and neither re-uploaded nor downloaded again, and both baseline rows are gone. The model test also crashes every batch of a few seeds at a seeded point and continues on the recovered engine. The per-crash-point test runs in every lane; the seeded model variant is exhaustive and skipped under `-short`. | `TestCrashRecovery_EveryCrashPointConverges`, `TestCrashRecovery_DeleteBoundariesDeleteOnceAndKeepTheTrashEntry`, `TestModel_CrashAtSeededPointsRecovers` |
| Executor live preconditions use the same superseded completion path as worker-start and admission stale-work checks. | `TestExecuteRemoteDelete_NotFoundPreflightReturnsStalePreconditionAndDoesNotDelete`, `TestExecutor_RemoteDelete_ConditionalMismatchReturnsStalePrecondition`, `TestExecutor_RemoteMove_ConditionalMismatchReturnsStalePrecondition`, `TestExecutor_LocalDelete_FolderIdentityChangedReturnsStalePrecondition`, `TestExecutor_Upload_SourceHashChangedBeforeTransferReturnsStalePrecondition`, `TestExecutor_Download_TargetAppearsBeforeRenameReturnsStalePrecondition` |
| Shutdown is a fact about the run, never the shape of an error (R-6.8.29). The worker records on each completion whether the context it was started under had ended when the action returned (`ActionCompletion.RunEnded`, through `RunEnded`; the publication drain sets it from the run's context for the completions it builds), and the classifier reads that field and no context: a completion is a shutdown only when its run had ended and its error is the cancellation's own echo (`isCancellationEcho`); a separate failure that landed during the stop keeps its class. With the run going on, a request that timed out (`IsRequestTimeout`: a transport timeout carries `context.DeadlineExceeded` or says it timed out; a transfer the stall watchdog abandoned carries `graph.ErrTransferStalled`) is retry work with `request_timeout` and outage evidence (the next row), so its dependents wait for its retry instead of being dropped and a one-shot run counts it as left work it will retry; a cancel with a live run is retried too and said at Warn with the action's path and kind (`isLiveRunCancel`), since no cancel the engine makes reaches an action while its run goes on (syncexec's `ErrActionReturned` and `ErrWorkerPoolStopped`, the engine's `errOneShotPassFailed` and `errOneShotPassEnded`, each a `syncdomain.CancelCauseError`, which answers to `context.Canceled`: a request that carries one in place of `context.Canceled` still reads as canceled, so what a cancel interrupts once its run has ended is a shutdown). Only `isCancellationEcho`, `IsRequestTimeout`, `isLiveRunCancel` and `CancelCauseError.Is` read the two context errors off an error, and only `isWatchShutdownError`, `classifyResult`, `logSuppressedShutdownCompletionError` and `withTimerPanic` call `isCancellationEcho`, each where its run has ended; a source-reading test holds both lists by file and function for the engine and the watch control plane. | `TestClassifyResult_TransportTimeoutIsARequestTimeoutUntilTheRunEnds`, `TestClassifyResult_SuccessAndShutdown`, `TestRunEnded_AsksTheRunNotTheError`, `TestRunOnce_TimedOutRequestIsKeptForRetryAndLeftWork`, `TestRunWatch_TimedOutRequestIsRetriedAndItsDependentRuns`, `TestRunOnce_ACancelWhileTheRunGoesOnIsRetriedAndSaid`, `TestContextErrorChecks_OnlyNamedReadersReadTheShape`, `TestContextErrorChecks_FindsEachFormInItsFunction`, `TestClassifyResult_StalledTransferIsRetryableNotShutdown`, `TestRunOnce_AFatalFailureEndsTheTransferItInterruptsAsAShutdown`, `TestCancelCauses_AnswerToCanceledAndNameTheirCancel`, `TestIsWatchShutdownError_OnlyTheEndedRunsOwnCancellation`, `TestContextErrorChecks_RefusesAnUnnamedSite`, `TestWatch_MountRootPollThatTimedOutBacksOffAndPollsAgain` |
| A request OneDrive never answered while its run goes on is outage evidence as a 5xx is (R-2.10.3): the server-answer table reads it as `ServerAnswerServiceOutage` (`classifyServerAnswer`: no status and `IsRequestTimeout`, which also takes a TLS handshake timeout and a read whose connection's keepalive found the server gone, network errors that say they timed out, an answer whose body brought nothing for the stall window (`graph.ErrResponseStalled`), a request or a body read on an HTTP/2 connection closed because its ping went unanswered (`graph.ErrConnectionLost`: graph types the library's untyped failure, and sync reads only the type), and a token Microsoft sign-in never answered for, without which no request reaches OneDrive), so the request-timeout branch of `classifyResult` takes its evidence from `deriveScopeKey`, the function a 504 uses: `SKService`, counted in the service window (five paths in 30 s), and a trial that times out keeps the scope as a trial a 504 answers does. Its own issue stays `request_timeout`. The outage is then said as a 5xx outage is: one activation line, one `service_outage` condition in status, one line in the watch condition log. Only the service's silence counts: a timeout the end of the run landed on is a shutdown, any other timeout that lands once the run has ended is retry work with no evidence, a cancel of the run or of something narrower is no evidence, a read of the local file an upload sends that timed out is the disk's failure (a chain that holds `*fs.PathError` is no network timeout), and an outcome commit or created-item record that outlasted its bound carries `ErrStoreAccessTimedOut`, which `IsRequestTimeout` refuses and the shutdown test does not take for the stop's echo, so it is classified as any failed store access is (actionable), and a stopping run that cannot write that failure down says it could not record the result. | `TestClassifyResult_EveryTimedOutRequestIsOutageEvidenceLikeA504`, `TestRunOnce_TimeoutsAgainstOneSilentServiceOpenOneOutageScope`, `TestRunOnce_OneTimedOutRequestOpensNoOutageScope`, `TestRunOnce_AnOutageOfTimeoutsIsOneConditionNotOnePerFile`, `TestEngineFlow_ProcessTrialDecision_ATimedOutTrialKeepsTheOutageScope`, `TestEngineFlow_OnlyTheServicesSilenceIsOutageEvidence`, `TestWorkerPool_ACommitThatOutlastsItsBoundIsAStoreFailure`, `TestUploadNewFile_ARecordThatOutlastsItsBoundIsAStoreFailure`, `TestEngineFlow_ACommitThatOutlastsItsBoundWhileStoppingIsSaid` |
| Every request that did not reach OneDrive is one family with the timeouts (R-2.10.3): `syncexec.IsServiceUnreached` is `IsRequestTimeout` and `retry.IsUnreached` (a name the resolver does not find, a connection refused, a host or network that cannot be reached, a connection reset, each read off the `*net.OpError` or `*net.DNSError` net/http returns, never off a chain that holds a local `*fs.PathError`). The server-answer table reads every member as `ServerAnswerServiceOutage`, and `classifyResult` makes each retry work with `SKService` evidence in the service window while the run goes on, and retry work with no evidence once it has ended. A timeout's condition stays `request_timeout`; the others carry `service_outage`, so none is an issue that names the file. A cause that is plainly local (no route, network unreachable) gets the same scope and the same line, "OneDrive is temporarily unavailable": the remedy is the same and the scope's trial finds the network back either way. Until 2026-11-23 these were a per-file `unexpected_condition` a user was asked to act on, so a dead link or a laptop waking from sleep split one outage into a scope and a list of files with nothing wrong. | `TestIsUnreached_Table`, `TestClassifyResult_EveryUnreachedRequestIsOutageEvidenceLikeA504`, `TestRunOnce_RefusedConnectionsOpenOneOutageScopeAndNoFileIssue`, `TestRunOnce_OneRefusedConnectionOpensNoOutageScope` |
| A stale precondition is classified before any server answer its error chain also carries (only shutdown, a request that timed out, a durable name collision and a cancel with a live run come first), so a create's 409 resolved as stale, a conditional overwrite's 412 or any other status is superseded and replanned in the same run, not held as retry work; and a superseded completion never reaches the permission probes. Classified by its 409 first, a stale create waited on the durable curve, and a stale 412 was recorded as `transient_conflict` (R-2.8.7, R-5.6.2). | `TestClassifyResult_StalePreconditionIsSupersededWhateverStatusItCarries`, `TestEngineFlow_ProcessNormalDecision_StaleCompletionIsNeverProbedForPermissions`, `TestRunOnce_OverwriteRefusedWithA412IsReplannedInTheSameRun`, `TestRunOnce_UploadOnlyCollisionHiddenByListingLagIsFoundOnTheNextAttempt` |
| Watch runtime and admission record aggregate stale-work perf counters without exposing paths or IDs. | `TestEngineAdmissionFreshness_RemoteMismatchRetiresWithoutDispatchOrDependents`, `TestWatchRuntime_QueuePendingReplanRetiresOldOutbox`, `TestSnapshotAttrs_IncludesStaleWorkAndObservationCounters` |
| Watch shutdown enters drain before accepting cancellation-closed intake channels as terminal, and non-canceled scheduler closure is fatal instead of a clean stop, so retry and trial timers stop at the observable shutdown boundary. | `TestWatchRuntime_RunNonDrainingWatchStep_CanceledClosedReplanStartsDrain`, `TestWatchRuntime_RunWatchLoop_CanceledClosedReplanDrainsBeforeReturn`, `TestWatchRuntime_RunWatchLoop_CanceledClosedReplanDrainsFromBootstrapPhase`, `TestWatchRuntime_RunNonDrainingWatchStep_ClosedReplanWithoutCancelErrors`, `TestRunWatch_ShutdownStopsRetryAndTrialTimers` |
| The observer-backed watch loop starts through an explicit phase boundary after bootstrap quiescence, so a stale bootstrap phase cannot make steady-state watch exit cleanly without observer intake. | `TestWatchRuntime_BeginObserverBackedRunningStartsFromASettledBootstrap`, `TestWatchRuntime_BeginObserverBackedRunningRejectsDrainingOrDuplicateObservers`, `TestWatchRuntime_RunWatchLoop_BootstrapPhaseQuiescesToReady`, `TestRunWatchLoop_SteadyStateCompletionWithoutDrainingIsAnError`, `TestRunWatchUntilQuiescent_BootstrapCompletionStaysClean`, `TestStartObservers_RefusalDuringDrainClassifiesAsShutdown` |
| A panic inside a watch observer, the full-refresh goroutine or the debounce loop fails its mount instead of terminating the process, a panic in the socket.io wake source leaves watch polling on its interval, a worker's panic fails that action, and each is logged once at Error with its stack (`panicguard.Recovered`) so the failure stays diagnosable after the goroutine is gone (R-6.3.8, R-6.3.10). | `TestRecoverObserverPanic_DeliversPanicAsObserverError`, `TestRecoverObserverPanic_CleanExitReportsNothing`, `TestRecoverObserverPanic_FullChannelDoesNotBlock`, `TestRunWatch_LocalObserverPanicFailsMountInsteadOfCrashing`, `TestRunFullRemoteRefreshAsync_PanicFailsMountInsteadOfCrashing`, `TestRunWatch_SocketIOWakeSourcePanicKeepsWatchRunning`, `TestDirtyBuffer_DebounceLoopPanicClosesTheBatchChannel`, `TestWorkerPool_PanicRecovery`, `TestEveryGoroutineHasAPanicBoundary` |
| A timer callback's panic ends the run `RunOnce` or `RunWatch` bound with an error wrapping `panicguard.ErrPanic`, its actions in flight ending as at a stop; a panic while no run is bound is only logged; every observer the engine builds runs on its one real clock (R-6.3.10). | `TestRunOnce_ATimerPanicEndsTheRunAndTheActionInFlightIsAShutdown`, `TestRunWatch_ATimerPanicEndsTheRunAndTheActionInFlightIsAShutdown`, `TestRealClock_ATimerPanicWithNoRunBoundIsOnlyLogged`, `TestEngineBuildsOneRealClockAndEveryObserverRunsOnIt` |
| The protected roots are the one `Engine` field rewritten while a run is live; the lock keeps the loop's observer construction and the off-loop refreshes race-free (R-6.3.4). | `TestRefreshProtectedRootsFromStore_ConcurrentReadersAreRaceFree` (run under `-race`), `TestNewMountEngine_LoadsPersistedShortcutProtectedRoots` |
| Housekeeping's transfer-artifact cleanup reads the protected roots through the lock, so a parent's final-drain acknowledgement, which rederives them on the multisync orchestrator's goroutine, cannot race it (R-6.3.4). | `TestPostSyncHousekeeping_ReadsProtectedRootsUnderTheLock` (run under `-race`) |
| Parent engines persist shortcut-root state, merge that state into protected-root observation filters on startup, route protected-root lifecycle signals through the parent engine, and suppress/report protected roots without turning them into parent content. | `TestNewMountEngine_LoadsPersistedShortcutProtectedRoots`, `TestNewMountEngine_DoesNotProtectCleanupPendingShortcutRoot`, `TestSyncStore_applyShortcutTopologyPersistsParentShortcutRoots`, `TestApplyShortcutObservationBatch_PersistsParentStateBeforeHandler`, `TestFullScan_ProtectedRootIdentityMatchSuppressesRenamedRoot`, `TestFullScan_ExpectedSyncRootIdentityMismatchReturnsMountRootUnavailable`, `TestEngine_ReconcileRemovedFinalDrainMissingLocalAliasReleasesWithoutRemoteDelete` |
| Parent shortcut-root transitions are table-validated and watch-mode alias lifecycle stays engine-internal before only child work snapshots reach multisync. Ack handles are live-parent capabilities and zero handles fail loudly. | `TestShortcutRootTransitionMatrixEnumeratesEveryStateAndEvent`, `TestValidateShortcutRootTransitionAllowsKnownLifecycleEdges`, `TestValidateShortcutRootTransitionRejectsIllegalLifecycleEdges`, `TestWatchRuntime_HandleProtectedRootEventOwnsLocalAliasRename`, `TestShortcutChildAckHandleZeroReturnsExplicitErrors` |
| Console reporting states each fact once: sign-in and observer-exit failures are returned, not logged; persistent conditions (skipped files, block scopes, poll outages, socket.io retries, condition summaries, blocked shortcut cleanup) are reported when they start; shutdown bookkeeping stays below WARN. | `TestEngineFlow_FatalAuth_ReturnedOnceNotLogged`, `TestEngineFlow_SuppressedShutdownCompletionError_QuietForCancellationAndRepeatFatal`, `TestPollOutageLog_WarnsOncePerOutage`, `TestEngineFlow_SkippedFindings_WarnOnlyWhenNew`, `TestEngineFlow_BlockScope_ReportedOnceWhenItStarts`, `TestSocketIOWakeSource_RetriesNeverWarn`, `TestWatchRuntime_ObserverExit_ReturnedOnceWithCause`, `TestWatchRuntime_AnObserverWhoseRequestTimedOutIsWarnedAndReturned`, `TestWatchConditionSummary_WarnsOnlyForNewActionableKinds`, `TestEngineFlow_LogFailureSummary_AggregatesRetryWorkBelowWarn`, `TestEngine_ReconcileShortcutRootLocalStatePersistsCleanupBlockedWithoutError`, `TestEngine_ReconcileShortcutRootLocalStateRepeatedCleanupBlockedIsQuiet`, `TestWatchRuntime_DroppedObservationRescanFailureWarnsOnce`, `TestWatchRuntime_BootstrapWaitLogsOnlyWhenCountsChange`, `TestWorkerPool_CommitsCompletedOutcomeAfterPoolCancellation`, `TestFullScan_UnreadableFileIsSkippedItemNotWarning` |
| The local findings batch manages every issue type a local scan reports, held to the scanner's source by a test, so a full scan clears a finding it no longer reports (an interrupted removal's leftover the user deleted) and keeps one it reports again; while watching is unavailable the periodic fallback scan (`runFallbackScan`) hands its finding set over like a safety scan, the empty set included (R-6.4.9, R-2.8.22). | `TestLocalObservationManagedIssueTypes_ManageEveryTypeALocalScanReports`, `TestSyncStore_ReconcileObservationFindings_InterruptedRemovalLastsAsLongAsTheLeftover`, `TestRunOnce_InterruptedRemovalReportClearsOnceTheLeftoverIsGone`, `TestWatchRuntime_FallbackScanRecordsAndClearsFindings` |
| A rescan that changes no committed truth schedules no replan and leaves the admitted plan dispatchable. | `TestWatchRuntime_SafetyScanWithoutNewTruthKeepsAdmittedPlan`, `TestWatchRuntime_SkippedFindingsReplanOnlyWhenTheyChange` |
| Pending watch replans retire old-runtime work that has not started yet, including dependents released by already-running old actions, and leave replacement work to a fresh plan from current truth. | `TestWatchRuntime_RunNonDrainingWatchStepPrioritizesReadyReplanOverDispatch`, `TestWatchRuntime_QueuePendingReplanRetiresOldOutbox`, `TestWatchRuntime_PendingReplanRetiresDependentsReleasedByRunningAction`, `TestWatchRuntime_PendingReplanLocalObservationFailureReschedulesDirtySignal` |
| `RunOnce`, `RunWatch` and `Close` put the engine's own perf collector on their context (`withOwnCollector`), so what the transports, the store and the transfers record counts on the mount's collector without its owner wrapping the context; a context that already carries it is left as it is (R-6.6.15). | `TestRunOnce_CountsOnTheEngineCollectorWithoutAnOwnerWrap`, `TestRunWatch_CountsOnTheEngineCollectorWithoutAnOwnerWrap`, `TestEngine_WithOwnCollectorWrapsOnceAndReplacesAnother` |
| A startup proof that cannot clear a stored sign-in requirement because another process holds the catalog (by flock, or by the lock file a filesystem without flock uses), logs one Warn, keeps the requirement and starts; nothing is written without the lock, since the clear is a best-effort mark; the next start that can lock clears it (R-2.10.46). | `TestEngineStartup_LockedCatalogWarnsAndStarts` |
| A live one-shot run and a watch, after the startup stage and before their first plan, put back under its plain name every entry an interrupted spelling-only rename left under its temporary sibling name (`restoreSpellingRenameLeftovers`, `engine_spelling_leftovers.go`), so the plan reads the entry where it is and the rename is planned again from truth; a dry run moves nothing. The walk reads names only, plus one lstat per folder, and enters only the folders local observation enters: an excluded folder, a shared folder's own mount and another filesystem it does not cross are left alone, and so is a leftover whose plain name the content filter excludes. The move back is the rooted no-replace rename; a plain name the folder already holds in any spelling OneDrive treats as the same, a temporary name whose `-1` to `-9` suffix does not say which name it had, and a move back that fails keep the leftover where it is with a Warn naming both paths, and nothing is deleted. The one exception is a leftover that is the very file its plain name holds (same device and inode): a put-back or a respell where the system refuses the no-replace flag links the file to its plain name, and when the temporary name then cannot be removed (`synctree.ErrSourceNotRemoved`) both names hold one file. The next start removes that second name through `RemoveVerifiedRegularFile`, checked through the open descriptor to be the file the plain name holds and to have another name, so no content goes; a copy or a different file, the same bytes included, is kept and reported. A leftover is never read as a delete: until it is put back, observation hides it, and the scan keeps the synced path of the entry it finds under that name unavailable instead of deleted (R-2.12.8). | `TestRunOnce_SpellingRenameLeftoverIsPutBackBeforeThePlan`, `TestRunOnce_SpellingRenameLeftoverWhosePlainNameIsTakenIsKeptAndReported`, `TestRunOnce_DryRunLeavesSpellingRenameLeftover`, `TestRestoreSpellingRenameLeftovers_NoLeftoverTouchesNothing`, `TestRestoreSpellingRenameLeftovers_PutsBackFilesAndFolders`, `TestRestoreSpellingRenameLeftovers_KeepsWhatItCannotPutBack`, `TestRestoreSpellingRenameLeftovers_RemovesATemporaryNameTheFileWasPutBackBeside`, `TestRestoreSpellingRenameLeftovers_KeepsALeftoverBesideADifferentFileOfItsName`, `TestRestoreSpellingRenameLeftovers_LeavesFoldersSyncDoesNotObserveAlone`, `TestSpellingRenameArtifactPlainName` |
| A planning-state load error reads the same in a one-shot pass, the watch bootstrap and a watch replan, and names the failed query once (R-6.2.16). | `TestPlanningLoadError_SameTextInOneShotAndWatch` |
| A watch starts no observer before its fallible set-up has succeeded, returns only after the goroutines it started beside its loop have exited, and names, after one bound on the engine clock, a goroutine that ignores its context (R-6.3.4, R-6.3.9). | `TestStartObservers_LocalSetupFailureStartsNoObserver`, `TestRunWatch_ReturnsOnlyAfterObserversHaveExited`, `TestRunWatch_ObserverThatIgnoresItsContextIsNamedAfterTheBound`, `TestAckHandle_ConcurrentWithFullRefresh_IsRaceFree` |
| The scheduler's scopes, the watch timers and the dependency graph are owned by the run's goroutine without a lock; each accessor runs a test-installed owner check, and timer callbacks touch only their channels (R-6.3.4). | `TestOwnerCheck_DependencyGraphCatchesASecondGoroutine`, `TestOwnerCheck_SchedulerScopesCatchASecondGoroutine`, `TestOwnerCheck_WatchTimersCatchASecondGoroutine`, `TestWatchRuntime_TimerCallbacksTouchOnlyChannels`, `TestRunOnce_UsesRunStateOnlyFromItsGoroutine`, `TestRunWatch_UsesRunStateOnlyFromItsGoroutine` |
| The run's retry cache is written only from store results, in `engine_retry_work.go`: it equals the store after every completion, a scope discard deletes only the rows blocked under the scope and drops their cached rows, a release batch caches exactly what the store released, and a resolve clears the cached row and the hold whether or not the store had a row (R-2.10.33). | `TestEngineFlow_RetryCacheMatchesStoreAfterEveryCompletion`, `TestEngineFlow_DiscardScope_LeavesNoCachedRowTheStoreDeleted`, `TestEngineFlow_ReleaseScopeBatch_CacheEqualsStore`, `TestEngineFlow_ResolveWithoutStoreRow_ClearsTheCachedRow`, `TestRetryWork_IsTheOnlyEngineWriterOfRetryWork` |

## The Engine Clock Is One Capability

Every time-dependent decision in the runtime -- `Now`, delayed callbacks,
tickers, sleeps, and retry jitter -- goes through a single `SyncClock` value on
the engine. The local and remote observers the engine builds run on its real
clock (`wallClock`, which is that value unless a test replaced it through `engineHooks.clock`) for their
safety-scan ticks, retry sleeps, and write-coalesce timers. A pass's full local
scan, which runs no timer, measures its racily-clean window (R-2.2.4) on the
run's clock (`TestObserveLocal_MeasuresTheRacilyCleanWindowOnTheRunsClock`).
The observers stay on the real clock even when a test replaces the run's: a
timer callback's panic ends the run only on the clock that reports to the
engine's timer panics (below), and a test clock has none. A test that needs
the observers' waits in virtual time runs the engine inside a
`testing/synctest` bubble, where the real clock is the bubble's, as every
one-shot model run does (system.md, the chaos model). The transfer manager
judges a recorded upload session's expiry on the run's clock
(`driveops.WithClock`).

Independently injectable functions would let a test replace the time
while leaving a real ticker, and that pair describes a state production can
never reach -- a clock that has jumped an hour while the tickers pacing the
runtime have not moved. Assertions made under that mix would prove nothing about
production behavior.

The clock is the sync tree's scheduler too: every goroutine its product code
starts (the watch's observers, full refresh and socket.io wake source, the
worker pool, the debounce loop, the socket.io reader) is started by
`SyncClock.Go`, and the real clock's `Go` is the one `go` statement
(`TestSyncTree_StartsGoroutinesOnlyThroughTheClock`). `Go`, `AfterFunc` and
`Now` together are the seam a model owns: the watch model
(`TestModel_WatchModeConverges`) runs a watch on the model clock, whose waits
from a second to two hours end within milliseconds while the clock moves to
their due instant, so a watch's retry backoff passes as it would over a long
watch.

One interface makes the incoherent combination unrepresentable rather than
merely discouraged, which is the same "make illegal states unrepresentable"
rule the rest of the codebase applies to domain types, applied to the test
surface. Tests that need to observe rather than replace behavior wrap the clock
(`ObservingClock`, `observerTestClock`) so the underlying clock still supplies
the semantics.

## Construction

The Graph calls an engine is configured with (`EngineMountConfig`) are the
engine's own interfaces (`engine_graph_seams.go`): `DeltaFetcher`,
`SocketIOEndpointFetcher`, `ItemClient`, `DriveVerifier`,
`FolderDeltaFetcher`, `RecursiveLister` and `PermissionChecker`. The engine
hands the first three on to the observers and the executor, which declare the
narrower interfaces of the calls they make themselves (sync-observation.md,
sync-execution.md); an engine seam holds every method its consumers together
call and no other, so `ItemClient` carries no lookup by path and no permanent
delete.

`newEngine()` wires one mounted content root into a runtime:

- rooted sync tree
- store
- planner
- executor configuration
- transfer manager
- permission handler
- optional websocket wake source

The engine's test seams are one value, `engineHooks` (`engine_hooks.go`),
carried by `engineInputs.hooks` into `Engine.hooks`: the invariant checks, the
run's owner check, the dispatch order and serialized pool, the one-shot pass
limit and scope wait, the reconciliation query, the catalog clear, the run
clock, the stop's bound (`stopBound`, zero meaning `OutcomeCommitTimeout`),
the permission handler's read-only-filesystem probe (`readOnlyDir`), the
websocket wake-source factory, the lock `flock` and the sync tree
interposer, plus the hooks of the packages the engine builds from:
`syncexec.Hooks` (crash points, hashing, the detached store and outcome-commit
bounds), `syncstore.Hooks` (crash points, the database driver, skipped fsync,
the status-snapshot pause) and
`syncobserve.Hooks` (the watcher factory, hashing, the safety-scan and watch
loop callbacks, the write cooldown), which `newEngine` and
`localSource.observer` pass through unchanged. `newEngine` builds the executor
configuration in one call from `syncexec.ExecutorInputs` (R-6.10.30), with
the store as its pending-create and local-move-intent record, the trash and
transfer manager it built and the run clock (`nowFunc`), all required, and every worker pool from
`syncexec.WorkerPoolInputs`; neither has a setter. Each zero value is production
behavior (`TestEngineHooks_ZeroValueIsProduction`, and a
`TestHooks_ZeroValueIsProduction` in each package). Production code passes a
hooks value through and reads its fields but never sets one: `devtool verify`'s
test-conventions check refuses, in a non-test file, a hooks-typed composite
literal with a field in it and an assignment to a field of a hooks value
(R-6.10.29, `TestRunTestConventionsRefusesAProductionFileThatSetsAHook`). A
test that arms a crash after its engine has synced arms the crash switch its
test engine was built with. The callbacks a run reports to
(`Listeners`: debug events, activity, progress) are not test seams and stay
apart: they are part of `EngineMountConfig`, set when the engine is built, and
no setter exists, so a run's goroutines read them without a lock
(`TestNewMountEngine_ReportsToTheListenersOfItsConfig`).

Production entrypoints now call `NewMountEngine()` with:

- the authenticated session capabilities for the target mount
- `EngineMountConfig`, the sync-owned constructor input carrying the non-client
  runtime facts for that mount
- logger, perf collector, and drive-verification flag

`NewMountEngine()` is the only exported engine constructor. Config-shaped
inputs such as `ResolvedDrive` are compiled into `EngineMountConfig` above the
engine boundary; there is no extra exported builder layer above
`EngineMountConfig`, and `engineInputs` remains an internal seam for focused
engine tests rather than a parallel production construction model.

For mount-root runtimes, the engine also carries the configured
`remoteRootItemID`. That root item defines the remote boundary for scoped
observation, planning, and execution. Planner and executor consume that
engine-owned root context directly; ordinary actions do not re-thread
per-action target-root overrides. Mount-root delta capability is
resolved in config and passed into the engine as construction input; the
engine does not reopen catalog state just to decide whether a mount root
should try folder delta. Separately configured shared folders and managed
shortcut child mounts both use this mount-root engine path when their remote
root is below the backing drive root.

Permission handling is intentionally split three ways:

- probe/evidence (`permission_probe_*.go`, `permission_evidence.go`) gathers
  filesystem or Graph facts only
- runtime classification (`engine_result_classify.go`) owns the condition
  family and ordinary retry/scope class for the finished action
- direct engine runtime permission handlers (`engine_runtime_permissions.go`
  and `engine_runtime_lifecycle.go`) gather probe evidence when needed,
  persist exact retry work or blocked scope rows, activate or release timed
  write scopes, and emit engine-owned logs without an intermediate policy DTO

Normal completion handling and trial reclassification both reuse the same
engine-owned permission-evidence handlers. The probe still returns facts only;
the engine decides directly whether to persist delayed retry work, persist
blocked retry work, activate a timed scope, or fall back to generic result
handling.

The remote permission probe walks boundaries directly from the engine-owned
`driveID` and `remoteRootItemID`. There is no separate remote-root carrier object;
the root item ID is the only special case, and all ancestor walking uses the
same boundary-path helpers the probe already owns.

Permission timing follows the engine-owned runtime decision, not the probe:

- file-scoped permission failures persist delayed `retry_work` and arm the
  ordinary retry timer in watch mode
- boundary-scoped permission failures persist blocked `retry_work` and any
  timed write scope they own, but they do not arm the ordinary retry timer
- known-active-boundary outcomes are a true no-op for durable state and timer
  arming because the boundary is already active
- unmatched permission evidence falls back to the generic classified result
  path; trial reclassification reuses that same fallback instead of treating
  inconclusive permission probes as fatal runtime errors

Every persisted block scope has blocked `retry_work` under it, and the
transitions keep that true at each step (found by the chaos Graph layer):


- scope detection runs before a failure is persisted, so the failure that
  activates a scope (a 429, a 503 with Retry-After, or the failure that
  crosses the service window) is recorded once, blocked under that scope, as
  its first trial candidate. The activation is prepared first
  (`prepareBlockActivation`) and the store writes the scope row and the
  blocked row in one transaction; the ledger, the retirement of admitted
  work and the trial timer follow (`applyBlockActivation`). The five paths
  that activate a scope with a failure all do this: an ordinary failure
  (`persistFailureWithScopeEffects`, both arms), a failed trial that names a
  scope of its own (`applyTrialRetryFallback`), a trial reclassified as a
  full local disk (`applyTrialReclassification`), and a permission write
  boundary found by a failure or a trial (`recordPermissionBoundaryDenied`)
  (`TestEngineFlow_ProcessNormalDecision_ServiceRetryAfterBlocksTheTriggeringWork`,
  `TestEngineFlow_ProcessNormalDecision_ServiceWindowBlocksTheCrossingWork`)
- a failed trial whose failure names a scope of its own moves its work there
  and transitions the trial's scope in one step, discarding it if that was
  its only blocked work
  (`TestEngineFlow_ProcessTrialDecision_ServiceRetryAfterMovesTheTrialsOnlyWork`)
- admission that re-homes a scope's trial under a higher-priority scope
  discards the scope it left when nothing is blocked under it any more
  (`TestEngineFlow_AdmitReady_RehomedWorkDoesNotStrandItsOldScope`)

## Run State Is Split By Authority

`engineFlow`'s mutable state lives in two owners, each answering one
question about a run:

- `syncsched.Scheduler` -- the run's scheduling state behind one API: the
  dependency graph of the installed plan, which actions are queued and
  running, the plan's slow start, the work held for a retry or a block scope
  and the order it releases in, the active shared blockers and the windows
  that detect new ones, and the admission decision that joins them
  (`Admit`). It is pure decisions and bookkeeping: no store, no timers, no
  channels, no goroutines, no locks, and it imports only `syncdomain`. The
  loop applies the effects: every store write, every timer, the dispatch
  channel. `Install` starts every per-plan structure over
  (`TestScheduler_InstallReplacesEveryPerPlanStructure`); the windows and the
  action ID counter outlive a plan, and a watch's start resets the graph and
  the windows.
  Its one effect is Debug records: a hold and its release with the reason, a
  block scope's start and end, and the failures counted toward one. Holds are
  logged one by one up to `heldLogLimit` per plan.
- `runResults` -- what the run will report when it finishes

Tests reach the scheduler through the same API the loop uses; nothing in
package `sync` reads its maps.

Beside them, `retryWork` (`engine_retry_work.go`) is the run's one path to the
`retry_work` table: the only engine code that calls a `retry_work` mutator of
the store, holding a cache of the table that it writes only from what a store
call returned (R-2.10.33). The table is the one authority; the cache is
compared with it after every completion when invariant checks are on, and a
test holds the sources to the one write path
(`TestRetryWork_IsTheOnlyEngineWriterOfRetryWork`). A failure's action is
held from the row the store mutator returned for it (the failure's own
recording, a trial's reclassification, a permission probe's evidence), never
from a cache read after the write, so a hold cannot disagree with what was
persisted and there is no "missing row" path
(`TestEngineFlow_HoldFromPersistedRetryState_UsesTheReturnedRowNotTheCache`).

One goroutine, the one running `RunOnce` or `RunWatch`, owns all of them, and
none has a lock -- the scheduler's scopes, the watch timers and the dependency
graph included -- so the race detector reports the first access from a second
goroutine (R-6.3.4). Each carries an `ownerCheck` hook, nil in
production; a test sets `engineHooks.ownerCheckFactory`, which `beginRun` calls on
the run's goroutine, and the run's scheduler, timers and every dependency
graph it builds carry the check it returns, which counts a call from another
goroutine. The
engine's housekeeping streak flags and trash purge time (owned by its
`housekeeper`) and its run counter are plain fields for the same reason; the release streak flags stay atomic
because the orchestrator's final-drain acknowledgement writes them too, and
the `protectedRootSet` keeps its mutex for the goroutines its comment names. What
changes is that the compiler now shows
which owner a method touches, so "this decision is about scheduling" or "this
decision is about retry timing" is visible in the code rather than inferred
from field names on a struct that carried several dozen of them.

What only reads and writes scheduling state is the scheduler's: holding an
action takes it out of the running set and into the held work, and the due
trials are read against the active scopes, inside one type. What also
touches the store, a timer or the dispatch channel stays on `engineFlow`,
which calls the scheduler for the decision and applies the effect.

`engineFlow` is still large. Splitting the state was the part that could be
done without changing behavior; splitting the coordination is a separate
question about what the runtime does, not about where its fields live.

## Watch State Is Grouped And Qualified

`watchRuntime` holds its mutable state in three named fields: `loop` (phase,
outbox, pending replan), `resources` (observer streams, refresh channels,
the goroutines the watch starts beside its loop), and `timers` (the retry,
trial and admit timers; the loop alone arms and reads them, and each timer
callback only signals the channel it was handed when it was armed).

Two of the three were embedded. Embedding grouped the declarations but promoted
every field back to the top level, so any of the type's methods could still
reach anything, and the grouping was documentation rather than structure.
Qualified access makes each method's reach visible at its call sites, which is
the input any further decomposition of this type needs.

## Run Capabilities Are Passed, Not Reached For

Every per-run flow needs the same things regardless of what it is deciding:
somewhere to log, the durable store, the clock, the debug event stream and the
perf collector. Those arrive as `runtimeDeps`. The engine's configuration a
run reads (drive, remote root, sync folder and tree, worker counts, content
filter, local rules, shortcut namespace, websocket switch) arrives as
`runConfig`, and its test seams as a copy of `engineHooks`. All three are
taken in one place, `Engine.flowInputs`, which also takes the run's ID
(`TestEngine_EachRunGetsADistinctRunID`), and `newEngineFlow` builds the flow
from that `flowInputs` value (`TestEngine_FlowInputsCopyTheConfigurationAndHooks`).
`flowInputs` copies the hooks once and builds everything else of the run from
that copy (the pool size, the run clock in `runtimeDeps`, the remote source's
wake-source factory, the local source's observer seams), and the run reads its
pause wait, pass bound and the startup proof's catalog clear from `flow.hooks`,
so a hook a test sets on the engine after a flow exists reaches the next run
and never one already running
(`TestEngineHooks_SetAfterAFlowExistsDoNotReachThatFlow`). Only reads before a
run has a flow read `Engine.hooks`: the owner-check factory in `beginRun` and
the engine's own clock (`Engine.runClock`) between runs.

They were reached through a back-pointer to the whole `Engine`, and the flow
no longer holds one (`TestRuntimeArchitecture_NoRunStateHoldsTheEngine`).
`flowInputs` names each collaborator a run consults: the planner, the
executor configuration, the permission handler and the housekeeper, which
only the loop uses, and on the `observation` the off-loop goroutines hold, the
engine's `protectedRootSet`, a `remoteSource` (the Graph clients one by one,
the mount root, the remote_state path lookup and the orphan confirmation of
complete enumerations), a `localSource` (the sync tree, the folder identity,
the local observer builder and the one commit of a full local scan) and
`shortcutRoots`, the owner of the shortcut roots' rows, local projections and
child-work publication. The activity feed and the engine's real clock (whose
timer panics end a run) arrive with `runtimeDeps`. Start-up is the engine's:
`Engine.runStartup` proves the drive identity and settles the account's
sign-in requirement itself, and hands the flow only the scope normalization
and the baseline load in between.

`remoteSource`, `localSource` and `shortcutRoots` are built from the engine's
fields when a run starts, so a test that sets a field before the run sees it
in the run. The multisync orchestrator's ack handle takes a fresh
`shortcutRoots` per acknowledgement, on its own goroutine; that is why the
type touches only the store, the protected-root set (which guards itself), the
sync tree and values fixed at construction. The loop and the acknowledgements
change `shortcut_roots` at the same time, so every change of it is planned
inside the transaction that writes it (`syncstore.changeShortcutRoots`), and a
reconciliation, whose requests to OneDrive and work on disk cannot sit in a
transaction, stores each root's outcome by itself and only over the record it
started from (`ReplaceShortcutRoot`); a root the other goroutine changed
meanwhile is reconciled in the next pass
(`TestEngine_AShortcutRecordedDuringAReconciliationIsKept`). Both also publish
the child work, each repeating while the store has moved on, so the last one
handed over is the stored one
(`TestEngine_TheLastPublishedChildWorkIsTheStoredOne`). The state that outlives a run
stays on the engine and is shared by pointer: the protected-root set, the
housekeeper's streaks and the once-per-streak folder-delta fallback report.

The snapshot is deliberate. A run's capabilities, configuration and hooks do
not change underneath it, so the flow copies them at construction rather than
re-reading the engine on each access. The consequence is visible in tests:
swapping the engine's clock or a hook after a runtime exists has no effect on
that runtime, and the test helper that swaps the clock refreshes the deps
explicitly rather than relying on a read-through.

## Asking For Future Work

Completion, admission, and scope decisions do not reach for the watch runtime.
They report through `runtimeSignals`: arm the held timers, arm the retry timer,
arm the trial timer, or mark that a replan is needed. The interface holds only
what product code asks through it; the watch loop releases due held work
itself, on its own goroutine, so that request is no method of the seam.

One-shot and watch differ in exactly one way those decisions can observe:
whether there is a future. A one-shot pass returns when its work settles, so
nothing armed during it could fire and no replan mark has a reader. (A one-shot
run's follow-up passes are decided by the plan's `FollowUp`, not by replan
marks: a superseded action means truth changed under the run, which the next
sync observes.) Watch keeps
the runtime alive across timer ticks and observation batches, so all four mean
something.

Passing `watch *watchRuntime` into `engineFlow` methods and nil-checking it
would make a parent take its own child as a nullable parameter, since
`watchRuntime` embeds `*engineFlow`. `engineFlow` could not be reasoned about
without knowing which callers passed nil, and the type relationship would be
circular. The no-op implementation states the same rule as a fact about
one-shot rather than as an absence every call site must remember to check.

`watchInspector` is the parallel seam for the debug-only invariant pass, which
production leaves disabled through `engineHooks.assertInvariants`; it holds the
reads that pass makes and nothing else (the watch loop reads its own phase
directly). It is separate
from `runtimeSignals` because the two have different lifetimes, and keeping them
apart stops a debug-only read from re-introducing the production coupling.

## One-Shot Sync

`RunOnce()` keeps one-shot behavior intentionally simple. Each pass:

1. shared startup prep and durable startup checks (first pass only)
2. observe and commit current remote/local truth once
3. load planner inputs once from that committed truth
4. compute SQL structural diff and reconciliation once
5. build the current actionable set in Go from structural reconciliation plus
   explicit truth-availability overlays
6. reconcile durable retry/blocker state to that actionable set, and drop
   the create intents no create will claim: expired ones, and, since this
   pass observed OneDrive before the local tree
   (`PassObservedRemoteThenLocal`), those whose file the scan found gone
   ([sync-store.md](sync-store.md), Pending creates)
7. commit any ready publication-only actions directly through the store and
   drain publication-only dependents before worker dispatch
8. execute remaining concrete work once using the same blocker/trial admission
   model watch mode uses
9. persist outcomes

There is no mid-pass mailbox for user intent. New external DB writes during a
one-shot run are durable state for a later run.

### A One-Shot Sync Finishes Its Own Follow-Up Work

Planning moves is conservative by design (sync-planning.md, Follow-Up Work):
a plan that moves, re-keys or conflict-copies items, or defers or drops work
until those have happened, leaves ready work for the pass after it, and says
so in `ActionPlan.FollowUp`. Watch mode always has a next pass; a one-shot
sync used to stop after the first and report success with that work left
(a local edit inside a folder renamed online stayed unuploaded until the next
`sync`). `RunOnce` therefore runs passes until one leaves nothing for the
next (R-2.1.7):

- after a live pass whose plan has `FollowUp.pending()`, another full pass
  runs: a fresh runner, the baseline loaded again, remote and local truth
  observed again, planned and executed exactly like the first. The planner
  says when; the engine never guesses from counts;
- it stops at the first pass whose plan leaves nothing, that made no progress
  (`Succeeded == 0`), that failed an action (failures wait in retry backoff and
  the summary already says they will be retried), when the context is done,
  or after `oneShotMaxPasses` (4) passes, after which the next sync finishes;
- a dry run is always one pass: it executes nothing, so a second pass would
  plan from the same truth;
- a follow-up pass decides the full refresh again without the caller's
  request (the first pass did it) and never carries `ConfirmDeletes`: the
  first pass released the confirmed deletes, and any held since are judged
  by the hold again;
- each pass commits its own delta cursor and observation progress, publishes
  its own shortcut child snapshot and logs its own `sync pass starting` /
  `sync pass complete` lines; a Debug line names why a follow-up runs.
  Post-sync housekeeping runs once, after the last pass, when any pass
  executed (see Post-Sync Housekeeping below);
- the returned `Report` covers the run (`Report.withPass`): action counts,
  `Succeeded`, `Failed` and `Errors` add up across passes, `Duration` runs from
  the first pass's start, and what is still held back (`DeferredByMode`, held
  deletes) is the last pass's, because a deferral every pass sees is a state,
  not work done again. The CLI's `Done in ...` line therefore covers every
  pass.

This is not a settle loop for delta lag (R-2.16.3): a follow-up pass runs only
when the run's own plan left work, and it observes OneDrive exactly like any
pass.

The current-plan pipeline is the handoff boundary between planning and runtime
startup. Observation remains entrypoint-specific, but once an entrypoint has
produced observed current truth the engine runs the same named stage sequence:
observe current truth, load current inputs, build the current plan, then
reconcile runtime state by pruning/loading surviving `retry_work` /
`block_scopes`. In code, `engine_current_plan.go` owns that shared
observe/load/build/reconcile pipeline. Stale `retry_work` and empty
`block_scopes` are pruned there, not from timer held-release paths.

Scope startup cleanup follows the same policy with a deliberate
decision-then-apply split: the engine first derives which persisted scopes are
still justified by blocked `retry_work`, then applies only the required delete
mutations. The same timed-scope liveness rule also drives runtime
rearm-or-discard handling and store-side prune helpers so empty timed scopes
do not survive by accident in one path but not another.

Within that one-shot flow, the engine now treats current-plan construction as
an explicit stage sequence: observe current truth, load current inputs, build
the current plan from that observed state, then either reconcile runtime state
or keep the dry-run build in memory without touching durable held-work state.
Dry-run engine construction uses the same state-store open, startup
normalization, and close housekeeping path as a live one-shot run. Dry-run
current observation writes the fresh remote snapshot, remote observation
findings, local snapshot, and local skipped-item findings into a scratch
planning store only; the live `observation_issues`, local snapshot, and remote
cursor remain unchanged. Dry-run also suppresses all executor-owned local
sync-tree mutators and remote Graph content mutators; the allowed side effects
are operational setup/housekeeping and scratch planning artifacts, not local or
remote content mutation. Live, dry-run, watch bootstrap, and steady-state watch
replans all use that same current-plan pipeline; they differ only in how they
collected the observed state, whether the executor runs, and whether a
deferred cursor commit is present.
The top-level coordinators should stay at that stage level rather than
inlining planner input loads, durable prune/load logic, or runtime-start
bookkeeping. The same rule applies to the explicit runtime-start,
publication-drain, and post-sync housekeeping stages: keep them next to their
stage so a reader can see the flow at a glance. Current-plan construction
should read from `engine_current_plan.go`; runtime-start/admission should read
from `engine_runtime_start.go`; and completion plus publication drain should
read from `engine_runtime_completion.go` plus the trial-specific
`engine_runtime_completion_trial.go`, with the retry delays and supersede
streaks a completion records in `engine_runtime_retry_delay.go`.

Parent child-admission readiness is part of the normal parent run path.
Multisync attaches a child work snapshot sink before it starts a selected
parent engine, then consumes live parent publications from the normal
current-plan pipeline.
That pipeline performs the same remote observation cadence decision, full local
observation, current-plan build, retry/block reconciliation, and shortcut-root
lifecycle publication the parent needs for ordinary work. One-shot parents
publish after current parent state and protected-root decisions reach an
accepted snapshot point; multisync stores that exact published snapshot for
the active runtime and starts that parent's child work only after that parent
reaches its one-shot safe point. Parent A's children do not wait for unrelated
parent B, but no one-shot child starts from a parent snapshot that is merely
cached from an earlier run. Watch initial startup starts parent runners only;
watch bootstrap and steady-state changes admit children from live parent
publications and reconcile only that parent child runner set.
Child runner admission is therefore derived from fresh parent local and remote
truth rather than a long-lived control-plane cache, and multisync never
constructs a temporary startup parent engine for shortcut admission.

Once one-shot shutdown has started, late worker completions no longer re-enter
the normal outbox path. The engine runs them through the same shutdown
completion boundary watch drain uses, immediately collapsing any newly-ready
frontier back into shutdown completion instead of handing it to dispatch.
A stopping run's completion runs on a context marked as such (`isStoppingRun`),
which admission, the frontier's reduction (the publication drain and the
release of due held work, `reduceReadyFrontier`), the permission probes, a
scope trial's included, and the persisted invariant checks read: it records
what happened and starts nothing, so it needs no freshness read, while
ordinary canceled worker/admission freshness checks fail closed and do not
authorize executor side effects. Likewise, one-shot idle waiting must release
any already-due held retry or trial work before blocking on worker
completions; held-work timing remains part of the shared engine runtime, not
a watch-only side path. A stopping pass releases no due held work, neither
while idle nor in a completion it drains: its held work stays for the next
sync (`TestEngineFlow_AStoppingRunReleasesNoHeldWork`). A scope trial that
succeeded still releases its scope's next batch, the record of that success:
the batch completes as shutdown, its rows unblocked for the next sync. If
idle held-release reduction fails after shutdown-completing a returned exact
frontier, the one-shot runner consumes that shutdown work immediately instead
of surfacing the same outbox to a second shutdown-completion pass.

Full-remote-refresh cadence is restart-safe even when a full remote refresh
returns no delta cursor. The engine still advances the persisted cadence in
`observation_state` so enumerate-only and mount-root sessions do not fall
into back-to-back expensive full refreshes.

A periodic refresh that fails, or whose result cannot be saved, is armed again
by the loop (`retryFullRefresh`) on `retry.FullRefreshPolicy`: after 1 minute,
doubling to 1 hour, reset by the first one that succeeds. Its saved deadline
has passed, so arming at that would run it again at once; and only a success
arms the daily timer, so without this a watch that failed once checked nothing
again while it ran. A failed refresh asks for no replan, as it changed nothing
(`TestRunFullRemoteRefreshAsync_AFailedCheckRunsAgainOnABackoff`,
`TestHandleRemoteObservationBatch_FullRefreshApplyFailureRunsTheCheckAgain`).

The poll and the periodic refresh list OneDrive from two goroutines, and the
loop saves each listing as it arrives. They take turns (`syncobserve.ListingTurn`,
one per run): a turn lasts from before the first page until the loop has saved
the listing. Without it a refresh begun before a poll could be saved after it
and put rows back to an older state, and since the poll's cursor was past the
newer one, OneDrive never reported the difference again. The cost is that a
poll waits out a refresh that is running
(`TestWatch_VirtualTime_APollAndAnotherListingNeverOverlap`,
`TestRunFullRemoteRefreshAsync_HoldsTheListingTurnUntilItsResultIsSaved`,
`TestWatch_MountRootPollDropsTheFreshIntentOfAGoneFile`).

That cadence is capability-driven, not websocket-driven:

- delta-based observation schedules the next full remote refresh 24 hours out
- enumerate-only observation schedules it 1 hour out

Websocket wakeups are additive only. They wake delta polling sooner, but they
do not replace delta polling and they do not change the full-refresh cadence.

### A One-Shot Sync Reports What It Left

Every end of a one-shot pass records what its actions came to through one
function (`recordPassCounts`, or `Report.setPassCounts` for a plan that never
ran): `Succeeded`, `Failed`, the failures kept for retry (`failureKeptForRetry`
over the result class, the predicate the activity feed's `WillRetry` reads
too), the failures awaiting the user (`failureAwaitsUser`: an action refused
per item for a named condition, recorded with that condition so `status`
lists it, R-2.10.71; the predicate that sets the activity's `ConditionKey`
and `ConditionType`), and `LeftForNextSync` = actions - succeeded - failed,
so a pass that ends at its first dispatch counts its work as every other
pass does
(`TestExecutePreparedPlan_APassThatEndsAtItsFirstDispatchLeavesItsWork`,
`TestFailureKeptForRetry_TheFeedAndThePassCountAgree`,
`TestFailureAwaitsUser_TheFeedAndThePassCountAgree`). The condition is in
the decision `classifyResult` makes, so the first refusal is reported like
every retry of it; a failure the permission probes own is not counted
there, because the condition and scope the probe records are known only
after it ran, nor is a transfer OneDrive answered with other bytes than its
own facts describe (`upload_verification_failed`, `download_integrity`),
which nothing the user does clears and a retry may. The activity also says
whether the condition starts with the failure (`ConditionStarts`,
`conditionStartsWith`: the action's retry work did not hold the condition
yet, read before the failure is recorded). When the activity feed says that
the condition starts (`activitySaysConditionStarts`), sync's output says it
in `status`'s words, so the engine's "Not syncing <path>" line for it is
logged at INFO; otherwise it warns (R-2.10.71). A pass that only holds the
action until its retry row is due counts it in `LeftForNextSync`, as every
held action. `withPass` adds the
work done up over the passes and keeps the last pass's state:
`LastPassFailed`, `LastPassKeptForRetry`, `LastPassAwaitingUser`,
`LeftForNextSync`, the held deletes
and `DeferredByMode` (the `Report` comment says which is which). What the run
left is `Report.LeftWork`, read from that state alone: `Failed` is the last
pass's failures neither kept for retry nor awaiting the user, `WillRetry` its
failures kept for retry plus `LeftForNextSync`, `StillOpen` its failures
awaiting the user plus the issues below
(`TestRunOnce_ARefusalOnlyTheUserCanClearIsLeftAsItsCondition`). Each file is counted
once, and a file an earlier pass failed and a later pass of the same run
finished, or no longer needed, is in none of them: after a pause the run
waited out, a pass that superseded actions, or a failed cleanup a later pass
redid (`TestRunOnce_APauseThatRefusesItsTrialAgainLeavesEachFileOnce`,
`TestRunOnce_APauseWaitedOutLeavesNothing`,
`TestRunOnce_AFailureTheNextPassNoLongerNeedsIsNotLeft`,
`TestRunOnce_AFailureALaterPassFinishesIsNotLeft`,
`TestRunOnce_AFailedCleanupCountsOnlyWhenTheLastPassFailedIt`). No other code
adds those fields up (`TestReport_ProductCodeOutsideTheEngineReadsWhatARunLeftOnlyThroughItsMethods`).

When the run ends, `RunOnce` adds two things to the report beside the
last pass's own counts:

- the follow-up work of the plan the last pass ran
  (`PlanFollowUp.LeftWhenTheRunEnds`) goes into `LeftForNextSync`. Deferred
  and dropped work is in no action list, so nothing else counts it; only its
  `Unfinished` part counts, the deferred and dropped work the run's sync mode
  runs, because work a one-way mode holds back is not left (R-6.6.19).
  Renames are actions, already succeeded, failed or left, and the work they
  leave for the pass after them counts only when the pass bound ended the
  run (`TestRunOnce_FollowUpWorkTheRunEndsOnIsLeftForTheNextSync`,
  `TestRunOnce_UploadOnlyLeavesNoFollowUpForMovesTheModeHoldsBack`,
  `TestPassWithoutActions_KeepsThePlansFollowUp`)
- `Report.UnsyncedIssues` (`readIssuesTheRunLeft`), the observation issues
  that keep a file unsynced, read after the housekeeping from the snapshot
  `status` reads (`ReadDriveStatusSnapshot`) and counted by
  `DriveStatusSnapshot.UnsyncedIssueCount` with `status`'s own filter
  (sync-store.md, Unresolved work), and beside it `Report.InterruptedRemovals`,
  the files an interrupted removal set aside, which are not work left but
  keep a local tree from being removed
  (`TestRunOnce_ReportsTheFilesAnInterruptedRemovalSetAside`)

Retry work is not read from the store: every live pass prunes the retry rows
no action of its plan needs (`PruneRetryWorkToCurrentActions`) and the scopes
no row is blocked under, so each row left is an action of the last pass,
already counted as failed, still open or left
(`TestRunOnce_ReportCountsUnresolvedWork`,
`TestRunOnce_RetryRowsThePlanDoesNotActOnAreGone`,
`TestRunOnce_LeavesWorkBehindAPauseLongerThanTenMinutes`). An observation
issue and a plan action never share a path in one pass: the issue blocks the
path's truth, and the planner plans nothing for a path whose truth is
blocked. The CLI's one-shot exit status is the sum of the three (cli.md, Exit
Status), so a run cannot exit 0 while `status` lists a file it left unsynced,
including the runs after a write into a read-only shared folder, which hold
the upload under the write block (R-6.6.28). A store that cannot be read then fails the run,
with the report of the passes beside the error: nothing would prove it left
nothing (`TestRunOnce_ALastStoreReadThatFailsReturnsTheReportAndTheError`). A
dry run attempts nothing and leaves both zero
(`TestRunOnce_DryRunLeavesUnresolvedZero`). A final-drain child in watch mode
runs `RunOnce` too; watch mode does not read the counts for its exit status,
but a removed shared folder's final drain is clean only when
`Report.LocalTreeHolds` holds nothing (sync-control-plane.md).

### Post-Sync Housekeeping

The engine's `housekeeper` (`engine_housekeeping.go`) owns this cleanup, the
trash purge time and every step's failure streak. Its `afterSync` runs once when a one-shot
run that executed something ends, once when a final drain that releases its
tree ends, executed or not, so a partial an earlier run left never keeps the
tree (`TestRunOnce_FinalDrainRemovesALeftoverDownloadPartialFirst`), and once
when a watch's bootstrap sync settles: the transfer-artifact cleanup
(`driveops.CleanTransferArtifacts`, owned partials and expired upload
sessions) and the local-trash purge. Watch maintenance then repeats only the
purge. All of it is best effort, and an engine can run a step many times, so a
failure that stays would warn each time. Each step therefore reports a
persistent failure once per streak (R-6.6.30) through one helper,
`reportStreakOutcome`, which the release of a removed shared folder's
local copy uses too: one Warn when the streak starts, Debug on
repeats, Info once when the step works again. What a step did remove is a
separate Info with the count, failure or not:

- the artifact cleanup removes only owned partials: another program's
  `*.partial` is junk to sync under `ignore_junk_files` but never the
  cleanup's to delete
  (`TestPostSyncHousekeeping_KeepsOtherProgramsPartialsWithJunkFilterOn`)
- the artifact cleanup keeps the partials of downloads still due
  (drive-transfers.md, Cleanup) and removes every other owned one outside the
  protected roots, whatever its age; before a removed shared folder's tree is
  released it removes them all. It runs only when the protected-root refresh succeeded for this pass. A refresh failure
  skips the cleanup for the pass instead of walking with a stale list, which
  could delete a child mount's in-flight partials
  (`housekeeper.rootRefreshFailing`)
- the partial cleanup and the session cleanup each go on past what they cannot
  remove and hand every failure back, joined, beside the count they did
  remove; `driveops` logs no failure itself, because only the engine knows
  whether one is new (`housekeeper.partialCleanupFailing`,
  `housekeeper.sessionCleanupFailing`). The partial cleanup used to warn once per
  stuck file and return nothing; each cleanup is now one line with every
  failure joined. A partial that is gone by the time the cleanup reaches it is
  neither a failure nor counted
  (`TestPostSyncHousekeeping_WarnsOncePerStreakWhenLeftoversCannotBeRemoved`,
  `TestCleanStalePartials_ReturnsEveryPartialItCannotRemove`)
- `purgeExpiredTrash` names the trash directory on each of its lines
  (`housekeeper.trashPurgeFailing`); the trash would otherwise grow without bound
  with nothing saying so. Watch maintenance purges at most once per
  `trashPurgeInterval`
- a watch's bootstrap runs `afterSync` before it arms its first full remote
  refresh timer (`TestRunWatch_HousekeepingRunsBeforeTheFirstRefreshTimerIsArmed`)

`Engine.Close` removes expired upload sessions too. A session it cannot
remove does not stop the close, but it is one Warn with the count removed: an
engine closes once, so there is no streak to keep quiet. At Debug, as it once
was, a session file that can never be removed went unseen. A clean run is an
Info with the count
(`TestEngineClose_ReportsStaleSessionCleanupWithTheCount`).

### Absence Must Be Confirmed

A full remote refresh deletes what a complete enumeration did not return, so
"did not return" has to mean exactly that:

- the drive-root refresh builds its seen set from the raw ID of every live
  item the enumeration returned (`FullEnumerationWithShortcutTopology`), not
  from converted events; an item the converter skipped (a package facet, an
  orphan whose parent it could not fetch) was still enumerated; every
  orphan it still synthesizes is then confirmed by `GetItem`, and only a 404
  or a deleted facet becomes a delete; an unconfirmed orphan keeps its local
  copy and is judged again by the next full refresh;
- a mount-root enumeration (`/children` walk or folder delta) is rejected as
  incomplete when an item hangs off a folder the same listing did not return,
  and every synthesized orphan is confirmed by `GetItem`: only a 404, a
  deleted facet, or ancestors that provably lead outside the mount (the parent
  walk reaches a drive root without passing the mount) is absence; a live item
  still inside, one with an empty or unresolvable parent, or a lookup that
  failed is left for the next listing;
- a complete observation that omits an active shortcut placeholder no longer
  drains it on that evidence alone: `confirmShortcutCompleteOmissions` looks
  the binding up and re-adds it when it is still a live shortcut to the same
  target, marks it target-unavailable (local data kept) when the lookup fails,
  and lets it drain only on a 404, a deleted facet, or a changed target.

### An Expired Token Is A Full Refresh

A 410 means a stretch of changes will never be reported, deletes included. So
every recovery is the full refresh above, not a bare token-less enumeration
(which re-listed the drive but synthesized no orphans, so a delete made while
the token aged out was missed until the next scheduled refresh, up to a day
later): one-shot drive-root observation falls through to
`executeDriveRootFullObservation`, watch mode's remote observer calls the same
function through `RemoteObserverInputs.DeltaExpiredRecovery` and continues from its token, and
mount-root delta re-lists with orphan detection. The recovery is marked as a
full refresh, so the cadence restarts from it (R-2.15.3). In watch mode a recovery
that fails backs off like any failed poll and keeps the expired token, and
recoveries are at least `expiredDeltaRecoveryMinInterval` (15 min) apart, so
one that fails the same way every time cannot re-enumerate the drive in a hot
loop (`TestWatch_RepeatedlyFailingRecoveryBacksOff`). One-shot runs never
reset a token on sustained 5xx; only watch mode measures that.

The 410's inner code (`syncobserve.ResyncKindOfGone`, carried by `NewDeltaExpiredError`) decides what a confirmed orphan
means:

- `resyncChangesApplyDifferences`: OneDrive's view is current, an orphan was
  deleted, and the local delete goes through the delete-safety hold
  like any other;
- `resyncChangesUploadDifferences`, or no recognized code: OneDrive asks for
  the items it did not return to be uploaded again. The orphan's remote row
  goes and so do its baseline rows (`ReuploadLocal`), so a surviving local copy
  plans as an upload. It is never a local delete.

A full refresh this client starts on its own schedule is apply-differences.

| Behavior | Evidence |
| --- | --- |
| An expired delta token (410) recovers through the full refresh with orphan detection in one-shot and watch runs, and the resync flavor decides what an orphan means: apply-differences deletes it, upload-differences or an unknown flavor forgets its synced agreement so the local copy is uploaded again (R-2.15.3). | `TestRunOnce_DeltaExpiredRecoverySynthesizesMissedDeletes`, `TestRunOnce_DeltaExpiredUploadDifferencesKeepsAndReuploadsLocal`, `TestWatch_DeltaExpiredRecoversThroughTheFullRefresh`, `TestMountRootEvents_ResyncFlavorDecidesWhatAnOrphanMeans`, `TestNewDeltaExpiredError_ParsesTheResyncFlavor` |
| A full refresh never treats an enumerated item as gone, shared-folder orphans need a live 404/deleted/moved-out answer, a listing with an unlisted parent is incomplete, and an omitted shortcut drains only on a confirmed removal. | `TestFullRefresh_ItemTheConverterSkipsIsNotSynthesizedAsDelete`, `TestConfirmMountRootOrphans_ListingThatSkippedALiveItemDeletesNothing`, `TestValidateMountRootListingParents_ChildUnderUnlistedFolderAbortsListing`, `TestApplyShortcutRootCompleteOmission_ConfirmedLiveBindingStaysActive`, `TestFullRefresh_OrphanStillLiveOnOneDriveIsNotDeleted` |

If watch mode shortens `observation_state.next_full_remote_refresh_at` after
startup, it must rearm the in-memory timer in that same control path.
Mount-root enumerate fallback therefore clamps the persisted deadline and
immediately rebuilds the active timer instead of waiting for a later full
refresh commit.

In this increment, "degraded" means exactly "running without delta." The main
drive-root watch path remains delta-based. Mount-root watch chooses its
mode from the config-resolved capability surface:

- business/sharepoint mount roots skip folder delta and use recursive
  enumeration
- personal mount roots try folder delta first and retry it on later passes
  after any temporary enumerate fallback

## Watch Mode

`RunWatch()` is the long-lived runtime. It owns:

- observer startup and shutdown
- dirty-signal intake and debounce
- snapshot refresh and SQLite reconciliation
- action admission and dispatch
- action completion drain
- retry and trial timer scheduling
- periodic maintenance ticks and full remote refresh
- shutdown: the loop cancels in-flight actions, not waited for to complete,
  and the drain phase consumes their completions until every worker has
  stopped

`RunWatch` starts with the same shared startup boundary one-shot uses.
That startup boundary owns persisted-scope normalization, account-auth
normalization, and the single startup baseline load. `bootstrapSync`
consumes that startup baseline; it is not allowed to lazily reload or
recreate startup state.

The watch loop is the single owner of mutable scheduling/runtime state:
bootstrap/running/drain phase, outbox, dispatch admission, held-work timing,
refresh coordination, and drain behavior. Remote observation commits now
follow the same single-owner rule:
watch observers and full-refresh goroutines emit one loop-applied
`RemoteObservationBatch` value, and the loop itself owns projected remote
observation commits, cursor commits, observation-finding reconciliation, dirty
marking, and refresh-timer re-arm.
Observer lifecycle follows that same runtime-owned model. `startObservers`
populates the watch runtime's observer error stream, local-observation stream,
remote-batch stream, refresh channels, and active-observer
count directly. `watchPipeline` keeps only loop inputs that are not already
runtime-owned: baseline, replan-ready debounce output, worker completions,
maintenance ticks, worker pool, and cleanup.
That owner boundary stays concrete in code too: `runWatchLoop` is the shared
outer owner for bootstrap, steady-state, and drain; `runNonDrainingWatchStep`
is the one gated non-draining `select`; and `runDrainStep` remains the only
distinct shutdown shell instead of routing bootstrap, idle, and outbox cases
through overlapping wrappers.
After bootstrap succeeds, `RunWatch` enters observer-backed running through a
named runtime phase boundary before starting observers. Bootstrap may use loop
termination to mean "bootstrap quiesced"; the observer-backed loop may only
terminate through drain completion or a fatal runtime error. Starting observers
while draining or while another observer set is still active is an engine
invariant violation and fails before new goroutines are admitted. Every step
of the observer start that can fail (the local hash cache and the mount
boundaries read from the store) runs before the first observer starts, so a
start that fails leaves nothing running.
The goroutines the watch starts beside its loop that can write the store or
the engine's state -- the remote and local observers, the full remote refresh
and the socket.io wake source -- are owned by one `watchGoroutines` value:
each runs under a context of its own, and the pipeline's cleanup cancels them
and waits for each before `RunWatch` returns (R-6.3.4). The wait, and the
drain's wait for the observers' exits and a refresh's result once every
completion is in, share one bound on the engine clock,
`watchGoroutineStopTimeout` (5 s): when it passes, one Warn names the kinds
still running and the watch returns (R-6.3.9). An observer's exit debug
event is sent by the tracker once the goroutine's function has returned
(`watchGoroutine.returned`, which the Warn reads, so a goroutine whose exit
was reported is never named), and the goroutine is done
(`watchGoroutine.done`, which stop waits for) only once that report is over:
a watch never returns while a goroutine it counted stopped is still running
(`TestRunWatchGoroutine_ReportsItsExitBetweenReturnedAndDone`). Closing done
before the report let the watch return while the report still read the
debug hook a returning test then reset, a race the push run of #1018 caught. The bound plus the drain's one
detached store write (`OutcomeCommitTimeout`, 30 s) stays under the multisync
runner stop bound (45 s), so the engine names its own slow goroutine first.
Cancellation wins over non-draining intake, including a dirty-buffer
`replanReady` channel that closes because its context was canceled. The watch
loop must enter drain and emit `shutdown_started` before it accepts any
closed-input shortcut as terminal, otherwise retry/trial timers can outlive the
observable shutdown boundary. If the dirty scheduler closes without
cancellation, the watch loop reports it as an unexpected scheduler stop rather
than treating the closed channel as a clean watch-mode exit.
Engine debug events expose those lifecycle points for tests and diagnostics
only; they do not own or redirect control flow. The watch runtime hands its
sink (`runtimeDeps.emit`) to the watch observers it starts, which report the
inputs they drop by decision into the same stream (sync-observation.md); the
stream's shared vocabulary (the event, its type, the observers' kinds and the
remote observer's name) is therefore in the domain family
(`domain_debug_events.go`), while `engine_debug_events.go` keeps the sink,
the engine's own event kinds and the local observer's name, unexported since
only the engine and its tests name them.
Watch replan debug events include timestamped pending-replan, old-outbox
retirement, running-drain, local-observation, planning, new-plan, and
first-post-replan-dispatch stages. Each event carries outbox, running, and idle
worker counts so production/debug traces can distinguish workers waiting on
legitimate replanning from coordinator stalls.
Refresh timer callbacks and full-refresh goroutines signal through stable
runtime-owned channels for the lifetime of the watch session. The watch loop
disables select cases by phase instead of mutating those channel pointers
mid-shutdown, so asynchronous senders never race the single-owner runtime over
which signal channel is authoritative.

The full scan a replan runs is local truth. What a watch observes updates the
rows in its scope and wakes the replan: the local observer re-observes the
affected file, directory, or safety-scan snapshot and sends a
`LocalObservation`, the only output it has; the watch loop applies it to
`local_state`/`observation_state` before marking the dirty scheduler. Remote
delta batches and full remote refresh results similarly arrive as loop-applied
durable observation batches. Websocket wakes remain scheduler hints only. After
debounce or wake, watch mode refreshes local truth as a recovery/full-snapshot
step, loads already-committed remote/current state, runs SQL
comparison/reconciliation, rebuilds the current actionable set in Go,
reconciles durable retry/blocker state, and then admits runnable actions. There
is one steady-state replan entry for that work: refresh local truth, load the
already-committed remote/current state, build the current plan, reconcile
runtime state, then append the resulting concrete worker frontier through the
watch-owned frontier helpers. DirtyBuffer emits only a coarse
signal that carries nothing, and that signal feeds only this
steady-state replan path; it does not define a second planning model.

A steady-state replan observed the local tree only (`PassRefreshedLocalOnly`),
so its runtime-state step drops expired create intents but no fresh intent
whose file is gone. A create whose answer was lost may have landed without a
change batch showing it yet; the fresh intent stays for the batch that does,
which claims the empty file, and the next replan deletes the placeholder.
The loop goroutine, which owns dispatch and completions, keeps in memory
when each create it ran that did not succeed ended, by path
(`watchCreateAttempts`). Every batch of the primary watch carries the time
its poll began (`pollStartedAt`, read from the observer's clock before the
first page is asked for), and a poll that returned no items sends a batch
that carries only that time (`PollOnly`: no items and no token, so it
commits nothing and replans nothing; [sync-observation.md](sync-observation.md)).
A mount-root engine's poll goroutine stamps its batches the same way, from
the run's clock (`watchMountRootRemote`); a mount-root poll that saw no
events already hands over a whole batch, since its findings manage the
read-denied issue type it clears, so it needs no poll-only batch.
Once such a batch is applied, an intent at a path whose last attempt ended
before the poll began, with no create in flight there, is judged as after a
pass that observed OneDrive first and is dropped when its file is gone
(`DropGoneCreateIntentsAt`); a path whose intent stays (its file is still
there) is judged again after the next poll. The store is touched only when
such a path exists. An intent of an earlier process waits for the next
start, whose bootstrap observes OneDrive first, or until it expires
([sync-store.md](sync-store.md), Pending creates;
`TestWatchRuntime_ReplanKeepsAFreshCreateIntentForTheBatchThatShowsItsFile`,
`TestWatch_FreshIntentOfAGoneFileIsDroppedAfterTheNextRemotePoll`,
`TestWatch_PollThatMayHaveMissedTheCreateKeepsTheIntent`,
`TestWatch_PollKeepsTheIntentOfAFileThatIsStillThere`,
`TestWatch_MountRootPollDropsTheFreshIntentOfAGoneFile`).

A steady-state replan, and with it the prune of pending creates, runs only
when no action is running (`canPrepareNow`), so the prune never sees an
upload by ID into a placeholder still on its way
(`TestWatch_ReplanWaitsWhileAnUploadRunsBeforeItPrunesPendingCreates`).

Bootstrap uses that same outer owner after the initial
observe/build/reconcile/start-runtime handoff. The only bootstrap-specific semantics
that remain are the bootstrap quiescence rule, bootstrap wait logging, and the
fact that observers do not start until that bootstrap-owned quiescent boundary
has been reached.

Watch runtime replacement is linear: one current runtime graph at a time.
Dirty observation while work is still queued or running sets a pending replan
flag instead of appending a second graph into the current runtime. Setting that
flag retires not-yet-dispatched old outbox actions as superseded runtime work:
the engine removes them from queued state, does not mark them successful, does
not admit their dependents, and does not create ordinary retry rows for them. A
replan signal that is already ready is consumed before the watch loop enables
old-outbox dispatch for that step, so ready replacement pressure wins over
handing more old work to idle workers. That pressure exists only when committed
truth changed: a safety or recovery scan whose snapshot changes no
`local_state` row and whose findings change nothing persisted marks nothing
dirty, so the admitted plan keeps dispatching (R-2.8.21). The scan's events are
counted against the baseline, so during a backlog it re-reports every change
the plan already covers; treating that as dirty retired every plan at every
safety scan, and once a replan took longer than the safety interval (ten
minutes on 11,000 entries, 2026-11-01) nothing was ever dispatched while
`status` read up to date.
Already-running or already-submitted worker actions are not automatically
invalidated by the old plan becoming replaceable; they continue through normal
completion and executor-side precondition policy. If such a completion releases
new dependents while a pending replan exists, that newly-ready frontier is also
retired instead of appended to the old outbox. Once running work settles, the
loop rebuilds from current committed truth plus durable `retry_work` /
`block_scopes`. If local observation fails before that replacement runtime is
installed, the retired work stays retired and the same replan
is rescheduled through `DirtyBuffer` instead of being dropped. The same
reschedule rule applies when an idle runtime consumes a ready dirty signal
directly and local observation fails before a replacement runtime is installed.
The idle watch-step owner still receives debounced coarse dirty hints directly;
an empty outbox does not mean steady-state replans can be deferred until some
other watch event arrives.

Watch replans on observed changes, but the work a plan leaves for the next
pass (`ActionPlan.FollowUp`) often follows from the engine's own commits, which
nothing observes: a baseline re-key whose OneDrive edit is downloaded next
pass, a move made on OneDrive, a bootstrap rename made before the observers
started. The loop therefore records the installed plan's follow-up
(`watchLoopState.followUp`, set before the runtime starts so publication-only
successes count) and, once that plan's actions have settled (empty outbox,
nothing running: checked after each completion, after a replan installs, and
when bootstrap quiesces), marks the dirty buffer itself when the plan made
progress and failed nothing (R-2.1.7). Consecutive self-scheduled replans are
bounded by the same `oneShotMaxPasses`; a replan from an observed change
starts a new streak.

The watch runtime records perf counters at the same single-owner boundaries:
admission counts actions superseded before worker dispatch, pending replan
retirement counts old outbox/frontier actions retired without success
semantics, and steady-state replan records worker-idle duration for waiting on
old running actions, local refresh, planning, and runtime installation. These
counters are aggregates only and do not include paths, item IDs, drive IDs, or
account details.

Retry/trial is not an alternate planner. Timer-driven follow-up only
re-releases exact held actions that are already part of the current runtime.
The engine holds dependency-ready exact work in memory, keyed by exact
`RetryWorkKey` and grouped by `ScopeKey` for blocked scopes. Timer ticks do
not rebuild subset plans, do not compute dependency closure, and do not
revalidate stale rows. Stale-row cleanup belongs only to normal
current-plan build/runtime-state reconcile. Dependency tracking stays inside `DepGraph`, but runtime
completion does not: the engine owns quiescence and no longer waits on a
graph-owned completion signal.

Released held work always re-enters the engine-owned publication-drain stage
before any worker dispatch. Timer-released `ActionBaselineUpdate` and
`ActionCleanup` actions stay engine-side, commit through the store, and unlock
dependents without ever crossing into the worker pool.

Action completion drain stays inside the engine boundary. When a completion
unlocks publication-only dependents, watch mode commits those mutations
synchronously and keeps draining them on the engine/store side until concrete
worker actions are the only dispatchable work left. That publication drain is
an effectful engine/store stage, not a pure transform: it durably applies
publication mutations, routes publication failures through normal completion
classification, and returns only the remaining concrete worker frontier.
Successful worker actions and successful publication-only actions still reuse
the same exact-action success bookkeeping: mark finished, increment success
counts, clear exact retry state, optionally feed scope-success detection, then
admit newly-ready dependents.
One-shot and watch coordinators still own their outbox state explicitly.

Runtime completion handling follows the same boundary shape everywhere:
classify the finished exact action, apply the resulting durable/runtime
mutation, then reduce the ready frontier through publication drain plus due-
held release. It does not mix that decision step with worker-queue ownership.
In code, the top-level effectful boundary is `applyRuntimeCompletionStage`,
while `reduceReadyFrontierStage` owns the frontier reduction and
`runPublicationDrainStage` remains the publication-only substage. If an action
completion is classified as `superseded`, that boundary retires the exact action
and its old dependent subtree without incrementing success or failure counts,
clears any exact `retry_work` row for the stale action, avoids blocker mutation,
and marks watch mode dirty so replacement work is produced only by a later plan
from current truth. Because a superseded action leaves no retry row and no
user-facing line, the flow counts consecutive supersedes per action (type, old
path, path): each is logged at Debug with its reason, the third in a row warns
once, and a success resets the streak. A precondition that can never hold is
therefore visible instead of a silent stall.

Admission uses the same action-freshness predicate as worker-start validation
before a ready action enters the worker outbox. Retry-held or scope-held work is
validated when it later becomes a dispatch candidate, not while it is already
known to be held. If committed current truth proves the planned action stale,
admission applies the superseded completion path directly: exact retry state is
cleared, the action and its old dependents are retired without success
semantics, and watch mode is dirtied for a fresh plan.
Local truth only participates when `observation_state.local_truth_complete` is
true; suspect local truth cannot reject a planned action from `local_state`.
Remote truth participates once the state store has an established remote truth
authority, and can reject path or item identity changes that prove the planned
remote assumption false. The shared predicate fails closed if an executable
runtime action is missing planner view truth once committed truth is
authoritative. A dependent upload after a planned remote move tolerates eTag
churn caused by that planned move, but still rejects when current remote truth
proves the target item identity or content changed.
Move actions validate both endpoints: the main planned view path and the
opposite source/destination peer needed for the mutation.

Watch replan failure policy is also explicit. Pre-authority local observation
failure is recoverable and reports that no replacement runtime was applied; the
pending-replan and direct-idle callers reschedule the same replan
through `DirtyBuffer` rather than restoring retired work or dropping the
trigger. Once the engine starts depending on authoritative current-truth writes
or runtime state, failure is fatal to the current watch session: remote
observation apply, observation findings reconciliation, local snapshot commit,
current-plan build from committed truth, and runtime startup/admission all fail
closed. Shutdown cancellation is the
one exception: if context cancellation lands during that steady-state replan
handoff, the loop clears the best-effort sync-status batch and exits cleanly
into shutdown instead of surfacing a fatal watch error.

Once shutdown drain has sealed new admission, a late action completion is the
result of work that already happened, and the drain records it as a live run
does, on a context detached from the run's cancellation (`stopDrain`). One
`OutcomeCommitTimeout` bounds the records of the whole drain whatever the
number of completions. It is measured from the cancel, the instant the run's context
ended (`noteRunCancel`), or from the moment the run first sees a stop no
cancel caused, so a store wait the run's goroutine was in when the cancel
landed leaves the drain what remains of the bound instead of adding one. A
detached store access nested in the drain, such as a success's retry-work
clear, keeps that bound instead of starting its own (`DetachedStoreContext`).
A record that fails for another reason is logged; the loop keeps draining the
already-owned completion sources and returns clean shutdown rather than
converting cancellation timing into a fatal watch error. A record the bound
cuts short, because the store did not answer within it or because its
completion reached the drain after it, is counted: when the drain ends the
count is said once ("The stop's time ran out before N results were
recorded"), and the engine's run ends with that store failure, which
`isWatchShutdownError` never reads as a clean stop. A one-shot `sync` then
fails as for a store failure; `sync --watch`, whose orchestrator drops the
error of a runner it stopped, says the loss in that one warning and stops as
asked. That shutdown-completion
boundary lives in `engine_runtime_shutdown.go` and is shared by watch drain
plus one-shot late-completion handling after fatal shutdown or cancellation; a
one-shot pass that stops also seals its outbox and then waits for completions
only (`TestOneShotEngineLoop_ACanceledPassRecordsTheCompletionsItDrains`,
`TestWatchRuntime_ADrainRecordsTheCompletionsItReceives`,
`TestWatchRuntime_AStoreThatDoesNotAnswerEndsTheDrainAtItsBound`,
`TestWatchRuntime_EveryRecordOfAStopSharesItsOneBound`,
`TestWatchRuntime_AStopsBoundStartsAtItsCancel`,
`TestRunWatch_RecordsTheCancelOfItsRun`,
`TestOneShotEngineLoop_ACanceledPassSealsItsOutbox`,
`TestEngineFlow_ACommitThatOutlastsItsBoundWhileStoppingIsSaid`).

### Maintenance And Refresh

Watch mode still owns periodic maintenance ticks for summary logging and full
remote refresh cadence, but it no longer polls SQLite for mysterious external
runtime-state changes. Live scope/runtime state changes must arrive through the
engine's own control paths; there is no generic external DB reconciliation
loop.

The summary tick runs every 10 seconds, so it reads the conditions alone
(`SyncStore.ReadDriveConditions`: issues, block scopes, retry work and held
deletes, as many rows as the drive has problems) and never the counts of a
status snapshot, which each go through every item of the drive
(`TestWatchConditionSummary_ReadsNoneOfTheDrivesItems`). A one-shot run reads
what it left the same way.

Watch summary grouping is engine-owned. `watch_summary.go` builds only raw
watch-condition aggregates: condition-key counts, total condition count,
retrying count, and raw remote-write-block groups keyed by `ScopeKey`. Those
remote-write groups come only from active remote-write
`block_scopes`, not from every projected condition group that happens to share
the same condition key. The watch runtime owns log phrasing and churn
suppression separately. Signature/fingerprint helpers belong in that watch-log
boundary too, but the fingerprint itself must stay raw-only and must not
depend on the current human-readable breakdown wording. The store does not own
grouped watch-condition projections or watch-specific presentation.

### Confirming Held Deletes in a Running Watch

A user confirms held deletes (R-6.2.5) without stopping the watch (R-6.2.17).
A confirmation names the held set the user was shown: its count and a token
derived from exactly those deletes (`syncdomain.ConfirmationOf`, a digest of
each delete's side, path, item ID, type and reason, independent of order),
written `<count>-<token>`. `Engine.ConfirmHeldDeletes` carries it, from any
goroutine, over the engine's unbuffered `heldDeleteConfirms` channel to the
running watch loop, which reads that channel only while running
(`watchInputHeldDeleteConfirm`): before the watch runs steadily, or once it
drains, nobody takes it and the caller's deadline answers
`ErrConfirmationNotTaken`, never a confirmation kept for later.

The loop checks the confirmation against the held set the store records now
(`acceptHeldDeleteConfirmation`). Only exactly that set is taken: a set that
changed since it was shown (a delete held or released after the user looked)
is `ErrHeldDeletesChanged`, and a drive holding none is `ErrNoHeldDeletes`;
neither keeps anything. A taken set is kept on the flow
(`confirmedHeldDeletes`, owned by the loop goroutine) and a replan is asked
for; the next plan takes it once (`approvedHeldDeletes`) as the approved set
of the delete-safety hold, exactly as a one-shot `--confirm-deletes` approves
the recorded set, so deletes held after the confirmation are judged by the
hold again. A replan that fails before planning leaves the confirmation for
the next one; a plan that fails after taking it has released nothing, and
the deletes stay held until the user confirms again.

| Behavior | Evidence |
| --- | --- |
| The next plan releases exactly the confirmed set; deletes made after the user looked are held again; a confirmation of a set no longer held is refused and releases nothing. | `TestHeldDeleteConfirmation_ReleasesOnlyTheSetItNames` |
| The watch loop takes only the held set recorded now, asks for a replan only then, and the plan after the one that released it releases nothing. | `TestWatchHeldDeleteConfirm_AcceptsOnlyTheHeldSet` |
| A confirmation no running watch takes is refused. | `TestEngine_ConfirmHeldDeletes_WithoutARunningWatchIsNotTaken` |
| A confirmation names exactly one held set, whatever the order of its deletes, and its written form reads back as itself. | `TestConfirmationOf_NamesExactlyTheHeldSet` |

## Drive-Root And Mount-Root Runtime Shapes

The engine supports two runtime shapes:

- drive-root sessions rooted at the remote drive root
- mount-root sessions rooted below the remote drive root

The constructor chooses the runtime shape from `EngineMountConfig.RemoteRootItemID`.
A blank `RemoteRootItemID` means drive-root observation and execution. A non-blank
`RemoteRootItemID` means the engine must stay scoped below that remote boundary for
observation, planning, and execution.

Separately configured shared folders and managed shortcut child mounts use the
mount-root path when their content root is below the backing drive root, but
those product surfaces should not be confused with the engine's internal
runtime model.

Embedded shared-folder links discovered inside another synced drive are still
suppressed by ordinary drive-root content observation and never become nested
engine-owned sub-sessions. For parent namespace mounts, the same observer emits
those placeholders as shortcut snapshot facts before remote cursor commit. The
parent engine also persists parent-owned `shortcut_roots` state in its sync
store: binding item ID, alias path, target identity, protected parent-local
paths, lifecycle state, and same-path replacement waiting state. The
multi-mount control plane consumes the parent-declared child work commands only to
start, final-drain, stop, or purge child runners. The child command shape owns
validation, equality, and lowering into `EngineMountConfig`, so multisync can
pass execution data through without inspecting shortcut lifecycle, protected
paths, or status facts.

Managed shortcut child work snapshots also carry the parent-observed local root
identity when the parent has materialized the alias directory. Child engines
verify that identity at construction and before full local scans. If the local
root disappeared, moved away, or was deleted and recreated at the same path, the
engine reports `ErrMountRootUnavailable` instead of producing an empty local
snapshot that could plan remote deletes.

The alias directory sits in the parent's sync tree and mirrors a shortcut the
user added to their OneDrive, so the parent creates it, any parent it is
missing, and any parent a moved alias needs, as folders in the user's tree:
`synctree.Root.MkdirExact` (the alias and its parents) and
`MkdirAllNoFollow` (a moved alias's parents) take no mode and give each
`localpath.UserTreeDirPerm`, 0777 minus the umask (R-5.10.2). They were 0700
whatever the umask, though the folders the child engine creates inside the
alias were 0755. A moved alias keeps its own mode
(`TestEngine_ShortcutRootFoldersFollowTheUmask`).

The alias folder adopts no entry it did not make (R-2.12.10), as a synced
folder's create does (`sync-execution.md`, local folder creates). Its
observation asks `synctree.Root.HoldsName` whether the alias's folder holds
the alias's own name, because on a volume that folds case the lstat of
`Shared/X2` finds a user's `Shared/x2`, which is another folder: a name not
held is no alias folder, so the materialize runs, its `MkdirExact` fails with
`ErrTargetExists`, and the record is `blocked_path` until the name is free;
the user's folder is untouched. A folder spelled exactly as the alias is
adopted when it is empty (a crashed materialize's) or the store is new
(R-2.4.23, `sync-shortcut.md`)
(`TestEngine_ShortcutAliasCreateDoesNotAdoptACaseVariantFolder`,
`TestEngine_ShortcutAliasCreateAdoptsItsExactlySpelledFolder`,
`TestEngine_ShortcutAliasCreateMakesItsFolder`,
`TestRoot_HoldsName_TellsTheNameFromACaseVariant`).

Shortcut placeholder rename/delete mutations are parent-engine operations by
binding item ID. The parent engine observes the need for local alias
rename/delete from its protected-root scan/watch path, applies the Graph
mutation itself, records the outcome in `shortcut_roots` (a stop in between
repeats the mutation, which is harmless:
`TestEngine_AnAliasDeleteThatWasNotRecordedIsFinishedNextTime`), and then
publishes the resulting child work commands. Multisync must not rediscover parent
remote state, call parent-drive alias mutation APIs, or decide parent alias
lifecycle.

Shortcut-root lifecycle decisions are expressed as deterministic planner
helpers before the engine shell performs I/O. The planner chooses remote
shortcut-observation transitions, alias delete/rename, historical projection move,
ambiguous-rename, cleanup-blocked, waiting-replacement, duplicate-target, and
local-root-unavailable state transitions from stored shortcut-root records plus
observed value outcomes. Local shortcut lifecycle planning uses explicit
observation values and local actions (`noop`, `keepRecord`, `dropRecord`,
`materializeRoot`, `mutateAlias`, and `moveProjection`) so the shell performs
Graph, filesystem, and SQLite effects only, then feeds those outcomes back
through the same transition table.

A shortcut whose local path the parent's content filter excludes
(`ignored_dirs`, `ignored_paths`, or outside `included_dirs`) is not touched
(R-2.4.18). One rule decides it, `syncshortcut.ShortcutRootExcludedByContentFilter`,
and both sides ask it: the child work publication publishes no run command for
the shortcut and projects the parent's filter below it for every other, and
the local lifecycle skips the record, so no folder is made at its path, a
folder already there is left as it is, and a materialized root whose folder
is gone is not read as the user deleting the alias on OneDrive. Every
publication path hands the engine's filter to the snapshot, the store's
`ShortcutChildWorkSnapshot` included: until 2026-11-23 that one passed an
empty filter, so the snapshot published after a child acknowledgement started
a child for a shortcut the user excluded, with nothing below it hidden
(`TestEngine_ShortcutTheFiltersExcludeLeavesNoFolderAndNoWork`, `TestEngine_ShortcutTheFiltersExcludeLeavesAFolderAlreadyThereAlone`, `TestEngine_ShortcutTheFiltersExcludeIsNotReadAsTheAliasDeleted`,
`TestSyncStore_ShortcutChildWorkSnapshotProjectsTheParentsFilter`). The
record itself stays as the remote observation keeps it, so removing the
filter picks the shortcut up on the next pass.

A child final drain ends by releasing its local tree (below), and when it
completes, multisync acknowledges that completion to
the already-running parent engine through the concrete sync-owned
`shortcutChildAckHandle` obtained from that live engine. A zero handle is an
error, not a no-op, so multisync cannot synthesize an acknowledgement path
outside a live parent runner. The parent engine first persists
`removed_release_pending`, then removes the alias root, which the child has
emptied, only as an empty directory (`RemoveEmptyDirNoFollow`; it never walks
a tree it does not sync), or promotes a waiting same-path replacement to
`active`. A root that is not empty at that moment (something arrived after
the child's release) goes back to `removed_final_drain`, or to
`same_path_replacement_waiting` when a replacement waits, so the child runs
again (`TestEngine_AcknowledgeChildFinalDrainSendsANonEmptyRootBackToTheFinalDrain`,
`TestPlanShortcutRootReleaseCleanupSendsANonEmptyRootBackToTheFinalDrain`);
`removed_cleanup_blocked` is left for a root no drain can fix: the path is not
a directory, or removing the empty directory fails. After parent release, the
old binding remains in `removed_child_cleanup_pending` without protected paths
and publishes a child artifact cleanup request carrying an opaque
acknowledgement reference, child mount ID, child local root, and cleanup
reason. Multisync purges the
child-owned artifacts through its injected cleanup executor and acknowledges
cleanup; it does not derive cleanup scope from the parent namespace. Only then
does the parent delete the cleanup-pending row. If cleanup is interrupted or
blocked, startup and later parent shortcut refresh retry the release from
`removed_release_pending` or `removed_cleanup_blocked`; a later complete remote
observation batch is not required to release that parent protected-root.

### Releasing a removed shared folder's local copy

A final drain runs with `RunOptions.ReleaseLocalTree`. Its passes create
nothing new locally: the plan leaves out the download or local folder create
of a remote item with no baseline row and no local entry, unless an admitted
action below that folder needs it (`leaveOutNewLocalItems`,
sync-planning.md), and what it leaves out is neither follow-up work nor work
left, so the drain makes no extra pass for it and it does not hold the tree
(`TestRunOnce_FinalDrainCreatesNothingNewLocally`). After its last pass, the
post-sync housekeeping (which runs for a release even when no pass executed
anything, so a leftover partial does not keep the tree) and the read of what
the run left, the child engine releases the tree it synced
(`engine_shortcut_release.go`, R-2.4.8). The release obeys the rule of a
folder deleted on OneDrive and nothing else:

- every baseline row below the sync folder, deepest first, goes through the
  executor's ordinary `ExecuteLocalDelete`: a file leaves only when its
  content still matches the baseline, verified through the descriptor that is
  removed, and goes to the trash; a folder leaves only once empty, bundled
  junk disposable under `ignore_junk_files`; a symbolic link, followed or not,
  is never acted on;
- each row leaves the baseline in the commit a local delete makes, exempt
  from the delete-safety hold (it is not the user's delete and deletes nothing
  on OneDrive), and it leaves *before* its entry is touched: a batch of rows
  is committed and the store checkpointed, then their entries are removed,
  and an entry the delete refused gets its row back, without its stored
  change time when the delete's content check proved the file changed
  (`LocalContentChangedError`), so the next scan reads that file instead of
  trusting the row and uploads the change
  (`TestRunOnce_AReleaseRefusedForAnUnseenChangeUploadsItOnTheNextDrain`). A
  crash or a lost write-ahead log can then leave an entry without its row,
  which the next run adopts or keeps as a conflict copy, but never a row
  without its entry, which it
  would read as a local delete and delete in the shared folder; an entry the
  crashed release already took is not downloaded back
  (`TestRunOnce_ACrashDuringTheReleaseResumesWithNoRemoteDelete`, both crash
  models);
- while the shared folder can be read, a survey of the tree comes first and
  what it can see blocks the whole release: it files everything the rule
  would not remove (by kind, and a synced file by the stat facts the scan's
  fast path compares: size, modification time, change time and identity),
  and every folder it walks, the sync folder and each synced folder, that
  cannot be written to (`isDirWritable`, `isOnReadOnlyFilesystem`). If
  anything would stay, nothing is removed, and a second drain with nothing
  changed does the same nothing
  (`TestRunOnce_FinalDrainKeepsTheWholeTreeForWhatTheDeleteRuleDoesNotRemove`,
  `TestRunOnce_FinalDrainKeepsATreeWithAFolderThatCannotBeWrittenTo`). A
  refusal only the delete can find (content that changed where no stat fact
  shows it, a trash that takes nothing, an immutable file) stops the release
  at that entry: the rest of its batch gets its rows back in the same restore
  as the refused row, and no later batch starts
  (`TestReleaseLocalTree_AReadableFolderStopsAtTheFirstRefusal`,
  `TestReleaseLocalTree_ARestoreThatFailsStillPutsBackTheRestOfTheBatch`).
  What left before it stays gone: the next drain creates nothing new locally,
  so a refusal that persists makes no download and no trash move on any later
  drain (`TestRunOnce_ARefusalThatPersistsNeverDownloadsWhatTheReleaseTook`).
  Each refusal carries its cause (`releaseRefusal`): one the delete's content
  check proved (`LocalContentChangedError`) is work left for the next drain,
  which uploads the change; any other (the trash took nothing, the file is
  immutable, a folder would not go) is an entry the release could not remove,
  which no drain cures by itself;
- content sync does not sync (a symbolic link, a FIFO or other special file,
  an entry the content filter hides, a name sync reserves) is kept, counted in
  `Report.KeptNotOnOneDrive` with at most three paths, and recorded as
  `removed_folder_kept` issues, which `status` shows under the shared folder
  and every full local scan clears; the drain is blocked with the
  folder-not-empty sentence of an ordinary folder delete. A folder that cannot
  be written to is counted in `Report.KeptNotWritable` and recorded the same
  way, except the sync folder itself, which holds no issue and which the
  drain's detail names. A synced entry the delete could not remove is counted
  in `Report.KeptNotRemoved`, recorded the same way whether or not the shared
  folder can be read, and named with what to do (remove it by hand or fix what
  keeps it); the first cause is warned once per streak, repeats at Debug
  (`reportReleaseRefusals`, R-6.6.30). Junk left in the emptied sync folder
  that cannot be removed is kept and named too, and its cause is warned once
  per streak, repeats at Debug;
- a new or changed visible file the drain's last scan did not see is ordinary
  work left (`LeftForNextSync`): the next drain uploads it and releases the
  tree (`TestReleaseLocalTree_ANewOrChangedFileIsLeftForTheNextDrain`); so is
  a synced row that lacks a stat fact the next scan records
  (`TestReleaseLocalTree_ARowWithoutAModificationTimeWaitsForTheNextDrain`);
- a file an interrupted removal set aside, or a held delete of a local file,
  holds the tree before the release runs (`Report.LocalTreeHolds`); a synced
  file already gone (deleted after the last scan, or the local copy of a delete
  the hold kept from OneDrive) has nothing to remove, and its row leaves with
  the release (`TestReleaseLocalTree_ASyncedFileAlreadyGoneLeavesWithItsRow`);
- when the shared folder can no longer be read (the root's
  `remote_read_denied` or `remote_root_not_found` issue,
  `TestSharedFolderUnreadable_EitherRootAnswerMakesTheFolderUnreadable`),
  no drain can sync that work, and the release
  runs anyway over that work: what matches the baseline leaves, a change that
  cannot be uploaded stays, counted in `Report.KeptNotUploaded` and named "could
  not be uploaded". A folder shared again at the same path plans no delete in
  it: released files lost their rows with them, so the ordinary sync of the
  folder downloads them, and kept changes are uploaded
  (`TestRunOnce_UnreadableSharedFolderReleasesWhatMatchesAndTheReAddPlansNoDelete`).
  The folder's own read issue leaves the store after the release
  (`forgetSharedFolderReadFailure`) and is not work the run left: a drain
  that keeps nothing finishes, and one that keeps changes is held by them
  alone, so `status` names the kept changes and not the shared folder whose
  shortcut is gone
  (`TestRunOnce_FinalDrainOfAnUnreadableSharedFolderThatKeepsNothingFinishes`,
  `TestRunOnce_FinalDrainOfAnUnreadableSharedFolderIsHeldOnlyByWhatItKept`).
  A kept change that could not be uploaded is work the run left
  (`LeftWork.NotUploaded`, read from `Report.KeptNotUploaded`): a one-shot
  sync that keeps one exits 1 and counts it as still not synced, every run,
  until the change is moved away or deleted. What a release keeps for the
  other reasons holds the local copy and does not fail the run
  (`TestReport_LeftWorkCountsAChangeTheReleaseCouldNotUpload`,
  `TestSyncConsole_AChangeThatCouldNotBeUploadedFailsTheRun`).

A released tree leaves the sync folder empty, for the parent to remove
(`TestRunOnce_FinalDrainReleasesASyncedTreeToTheTrash`,
`TestRunOnce_FinalDrainRemovesBundledJunkUnderTheConfiguredRule`). No product
code removes a tree but the junk removal of the ordinary folder delete
(`TestProductCode_RemovesATreeOnlyByTheVerifiedLocalDelete`).

If the parent later observes that a retiring or cleanup-blocked shortcut alias
directory is gone, it treats that as user-directed manual discard of the local
projection. The parent removes the shortcut root, or promotes a same-path
waiting replacement, without calling the shortcut delete/rename Graph mutation
path and without interpreting the missing directory as child content deletion.
Multisync receives the release through a parent cleanup request publication and
purges child-owned state.

If a mounted sync root disappears, the engine treats that as mount lifecycle
(`ErrMountRootUnavailable`) rather than as content deletion below the root.
Startup and watch root-loss checks stop or fail the mount before planner input
can be built from a missing root.

## Conflict Handling

Conflicts remain engine-owned and immediate:

- edit/edit and create/create preserve both versions by renaming local to a
  conflict copy and downloading remote to the canonical path
- edit/delete is planner-expanded into a create-by-parent upload that recreates
  the remote item from the edited local file
- executor-time local-delete hash mismatch reports a superseded stale
  precondition so the next replan can emit the correct upload from current truth

The engine stores only the baseline and current-truth facts needed for the next
plan; conflict handling is visible as those concrete actions and executor
outcomes.

### Observer Panics Fail One Mount, Not The Process

This section and `MountRunner`'s recovery in multisync implement R-6.3.8: a
watch mount fails rather than runs blind. Watch observers run for the lifetime of a mount, in goroutines the runtime
owns. A panic in one of them used to terminate the whole process, so a bug
reachable from one account's data took down every other mount with it --
including mounts that shared nothing with the failing one.

Each observer goroutine now recovers at its boundary and delivers the panic as
an observer error. That is deliberately classified as a *fatal* observer error
rather than an ordinary exit. The runtime tolerates a single observer stopping
because the conditions it was built for -- watch-limit exhaustion, transient
remote failure -- leave the mount degraded but coherent, and the local observer
has a documented periodic-full-scan fallback. A panic leaves undefined state
instead, with no fallback: continuing would run the mount half-blind while its
status still read healthy. Failing the mount is recoverable, and multisync's
`MountRunner` already isolates a mount failure. Silently observing nothing is
not recoverable, because the component that would report the gap is the one
that stopped.

The recovery is registered as the goroutine's last defer so it runs first while
unwinding, delivering the error before the observer's channels close rather
than racing a closed-channel exit. Every recovery logs through
`panicguard.Recovered` (system.md, R-6.3.10): one Error record with the
panic stack, because the recovered value names what failed but not where, and
the goroutine that could answer that is gone by the time anyone reads the
report.

The other goroutines the watch runtime starts have the same boundary, and
each delivers the panic through the error path it already had:

- The full-refresh goroutine (`runFullRemoteRefreshAsync`) recovers in
  `recoverFullRemoteRefreshPanic` and sends a refresh result carrying
  `fatalErr` over `refreshResults`, the channel a finished refresh uses, so
  the loop learns of it in order. `applyRemoteRefreshResult` marks the refresh
  finished and returns that error, which fails the mount: the same reasoning
  as the observer case, since the ordinary retry-when-idle path would repeat
  the bug at every refresh interval while the mount's status read healthy.
- The socket.io wake-source goroutine recovers in `runSocketIOWakeSource` and
  takes the Info "notifications stopped; still checking on the poll interval"
  path its errors already take. The wake source is an accelerator, so losing
  it changes nothing but latency; the panic itself is still logged at Error
  with its stack. A panic of its connection's reader (`readPackets`) ends the
  connection like a failed read and the wake source with it, since a
  reconnect would only repeat the bug. The runtime's cleanup cancels the wake
  source's context directly and waits for its goroutine. Each connection ends
  in order: the close frame first, so the server sees a normal closure, then
  the reader's cancel and a wait for the reader, so no reader outlives its
  connection (`TestSocketIOWakeSource_ConnectionClosesNormallyAndLeavesNoReader`).
- The debounce loop (`DirtyBuffer.debounceLoop`) ends like any early exit:
  its batch channel closes outside shutdown, and the loop fails the mount
  ("dirty scheduler stopped unexpectedly")
  (`TestDirtyBuffer_DebounceLoopPanicClosesTheBatchChannel`).
- A worker recovers per action (`safeExecuteAction`): the action fails with
  the panic as its error and the engine decides, as for any failed action
  (`TestWorkerPool_PanicRecovery`). A hash worker of a scan records the file
  as a `hash_error` skipped item and the scan completes
  (`TestHashPhase_PanicRecovery`).
- A timer callback runs on a goroutine of its own, on the engine's one real
  clock (`wallClock`, built in `newEngine` and handed to every observer the
  engine builds), whose boundary (`RealClock.RecoverTimerPanic`) logs the
  panic and cancels the run that `RunOnce` or `RunWatch` bound (`beginRun`)
  without a cause, so the actions in flight end as at a stop and the next run
  redoes them, while the run returns the panic's error and a panic with no run
  bound is only logged
  (`TestRunOnce_ATimerPanicEndsTheRunAndTheActionInFlightIsAShutdown`,
  `TestRealClock_ATimerPanicWithNoRunBoundIsOnlyLogged`).

The one remaining boundary is outside this package: the per-mount runner
goroutine multisync starts around `RunWatch` recovers too, so a panic that
escapes the engine fails that mount and restarts it with the usual backoff
(see sync-control-plane.md, `RunWatch`).

### Loop Completion Is Phase-Checked, Not Assumed

Bootstrap and steady state share `runWatchLoop`, but they may not end for the
same reasons. Bootstrap ends at quiescence; steady state may only end by
draining. The phase boundary in `beginObserverBackedRunning` is what keeps a
stale bootstrap phase from ending steady-state watch early, and the loop now
also checks the rule it depends on: a steady-state loop that reports
completion in any phase other than draining returns an error naming the phase
and the context state.

The phases themselves (starting, bootstrap, ready, running, draining,
stopped) change only through one total transition table, `transition` in
`engine_watch_phase.go`: a phase and event pair the table does not list is an
error naming both. A call in the wrong place therefore cannot leave draining
and reopen admission during a stop.

The distinction matters because the two outcomes are indistinguishable to the
caller. Returning `nil` says "the shutdown you asked for finished"; but a loop
that stops while its context is still live has stopped observing a mount the
caller still believes is synced. That is silent staleness, and it is the one
failure mode watch mode cannot report through its own health output, because
the runtime that would report it is the one that stopped.

Observer startup is classified the same way. Cancellation can land between
bootstrap draining and observer startup, and the runtime then refuses to start
observers into a drain. That refusal is not a context error, so it is matched
by sentinel through `isWatchObserverStartupStopped` rather than by string, and
only a refusal that coincides with a done context reads as a clean stop.

## Outcome And Scope Lifecycle

The engine classifies results into:

- success cleanup
- retryable transient work
- actionable current-truth/content problems
- shared blocker activation / re-arm / release-or-discard decisions

### Durable persistence rules

- observation-time invalid or unsyncable truth -> `observation_issues`
- exhausted transient exact work -> `retry_work`
- shared blockers -> `block_scopes` plus blocked `retry_work`
- normal worker-result handling and retry/trial never write
  `observation_issues`; only observation-owned reconciliation does
- execution may still persist `retry_work` for a failed exact action even when
  a later observation pass may record the corresponding durable current-truth
  issue; planning suppression plus retry pruning collapses that overlap on the
  next normal current-plan cycle
- durable `retry_work` / `block_scopes` mutations are fail-closed runtime
  control writes; if the engine cannot persist or transition them, it stops
  the current runtime instead of logging and continuing

### Runtime admission model

`DepGraph` remains dependency-only. The engine still performs final scope
admission after dependency readiness:

- build the graph from current actions
- ask the graph for ready work
- gate that ready work against active scopes
- pace the dispatch of admitted work: the slow start of a fresh plan and
  the admission instants of a released ramp batch (see "Cold start and
  batch jitter" below)
- dispatch allowed work
- keep exact failed/blocked roots represented durably in `retry_work`

Held work stays unresolved in the dependency graph. Dependents are not
persisted as cascade retry rows; they remain blocked naturally until the exact
parent action succeeds, is released for retry, or the whole runtime is
replaced by a fresh current-plan cycle.

The benchmark target is earlier durable reconciliation, not removal of the
post-graph admission gate.

### Scope taxonomy

The target scope families are:

- `service`
- `throttle:target:drive:<driveID>`
- `quota:own`
- `disk:local`
- `perm:dir:write:<path>`
- `local:read-only:<path>`
- `perm:remote:write:<boundary>`

`service` is OneDrive not answering. Its evidence is an outage 5xx (never a
501, 505 or `notSupported` refusal) and a request OneDrive, or the Microsoft
sign-in its token comes from, never answered while its run goes on, which
the server-answer table reads as the same answer: five paths in 30 s
activate it, a 503 with Retry-After at once, and a trial that fails either
way keeps it. A shutdown, a timeout that lands once the run has ended, a
cancel, a local file read that timed out and an expired detached store bound
are no evidence (R-2.10.3, Verified By).

Write-side shared permission blockers are first-class persisted
`block_scopes`. Read-side subtree blockers are observation-owned boundary facts
carried on `observation_issues` via `ScopeKey`, not a second persisted scope
table.

### Sync root and store ownership

Before it opens the state store, `newEngine` takes two exclusive,
non-blocking `flock`s in the data dir's `locks` folder (`engine_locks.go`)
and holds both until `Close` has closed the store; on a startup failure the
store's close also runs first. The order is fixed, for engines and offline
changes alike: the sync-root lock, then the store lock, then the store
opens; release is in reverse (store lock, then root lock), after the store
has closed. No attempt waits (`LOCK_NB`), so no order can deadlock; the one
order means whoever comes second is refused on the same lock.

- The **root lock**, `root-<st_dev>-<st_ino>.lock`, keys on the sync folder's
  device and inode, so a symlink, bind mount or second configuration sharing
  the data dir that reaches the same folder contends for it
  (`ErrSyncRootInUse`): two engines never sync one folder.
- The **store lock**, `store-<digest>.lock`, keys on the state DB's path (its
  absolute path with the symlinks of its existing folders resolved), so every
  engine that names one store contends for it whatever folder it syncs
  (`ErrSyncStoreInUse`): two configurations sharing a data dir with different
  `sync_dir`s for one drive open one store, which the root lock alone let
  both write. The name does not depend on the store existing, so a store that
  is deleted and recreated keeps its lock.

A refused engine never touches its store; a store lock refused after the
root lock was taken releases the root lock. The locks are regular files in
the data dir rather than locks on the folder itself because `flock` on a
directory descriptor fails on Linux NFS (`EBADF`) and some FUSE filesystems
(`ENOSYS`). Lock files are never removed. Errnos that mean "cannot lock
here" (`ENOTSUP`, `EOPNOTSUPP`, `ENOLCK`, `EINVAL`, `EBADF`, `ENOSYS`) are a
warning per lock, not a failure. Startup also warns when the root carries
another sync client's marker or sits under macOS `~/Library/CloudStorage`
(R-2.9.5, R-2.9.6, `TestEngine_SecondEngineOnSameRootRefused`,
`TestEngine_SecondEngineOnSameStoreRefused`,
`TestSyncRootLock_IsADataDirFileKeyedByDeviceAndInode`,
`TestSyncStoreLock_NamesOneFilePerStore`,
`TestEngineLocks_UnsupportedFilesystemWarnsAndContinues`,
`TestEngineLocks_ReleasedInReverseOnlyAfterTheStoreCloses`,
`TestEngineLocks_ReleasedWhenStartupFailsAfterTakingThem`,
`TestWarnAboutForeignSyncClients`).

`LockDriveForOfflineChange` takes, outside any engine and in the same order,
the locks an engine using a given store holds, for every offline change to
that store, so the change and such an engine exclude each other in both
directions: the lock of the folder now at the sync path, then the store
lock. The store lock is what finds an engine still draining or closing after
its owner stopped answering, one of another configuration sharing the data
dir, and one started before its folder was moved or replaced (the case
`drive rebind-root` is for), with nothing recorded about that folder; the
folder lock keeps a new engine of this configuration from starting
mid-change. An empty or missing sync path adds no folder lock; the store
lock needs no store. Its callers, each the only code path that opens,
deletes, resets or replaces a state DB family outside an engine:

| Change | Caller | Folder locked |
| --- | --- | --- |
| reset, rebind | `drive reset-sync-state`, `drive rebind-root` (`changeDriveStateUnderLock`) | the drive's sync folder |
| purge | `drive remove --purge`, `logout --purge` (`deleteStateDB`), after the config section is removed and the watch told | the drive's sync folder, none for orphaned state |
| shortcut child cleanup | multisync `shortcutChildArtifactCleanupExecutor.purge` | none: a replacement child may sync the folder |
| email rename | `MoveStateDBs` (`engine_state_db_moves.go`) via `config.ReconcileAccountEmail` and `config.CompleteEmailChange` | none; every source and target store first, all or nothing |

Read-only inspectors (`status`, the rebind's file count) take no lock: they
open the store `mode=ro` and `query_only`, which SQLite runs beside a live
writer (R-2.9.5, R-6.3.9,
`TestLockDriveForOfflineChange_ContendsWithAnEngineOnTheFolderAtItsPath`,
`TestLockDriveForOfflineChange_ContendsWithAnEngineWhoseFolderMoved`,
`TestLockDriveForOfflineChange_WithoutAFolderTakesTheStoreLock`,
`TestMoveStateDBs_RefusesEveryMoveWhileOneStoreIsInUse`).

An account email change is journaled (config.md, Email Reconciliation).
`MoveStateDBs` records a new change through its `begin` callback while it
holds the store lock of every source and target, after its checks and
before its first rename; a change it is asked to finish (no `begin`) keeps
everything at a new name (`TestMoveStateDBs_RecordsTheChangeOnceBeforeTheFirstRename`,
`TestMoveStateDBs_AChangeThatCannotBeRecordedRenamesNothing`,
`TestMoveStateDBs_RefusesATargetThatExists`). While a journal is on disk,
`newEngine` refuses with `ErrEmailChangeUnfinished` when the journal moves
its store from or to its path, compared by store lock identity; a journal
that cannot be read refuses every engine of the data dir. The check runs in
`acquireEngineLocks`, holding both locks and before the store opens, and the
refusal lets both locks go. The mover records the change under the store
locks and the engine checks under its own, so one of them always sees the
other. An engine neither waits for the change nor finishes it: the next CLI
command does, at its entry, and `sync --watch` passes through that entry, so
a watch started after an interruption finishes the change before it starts a
drive; a running watch that starts a runner on such a drive while another
process's change is unfinished gets this error, as any start failure (R-3.7.3,
`TestEngine_RefusesToStartWhileAnEmailChangeIsUnfinished`,
`TestEngine_RefusesToStartWhileTheEmailChangeJournalCannotBeRead`).

### Detached store writes

A few store accesses run on a context detached from the engine's
cancellation, because a shutdown must not drop the record of work that
already happened or skip a cleanup. Every one of them goes through the one
helper, `syncexec.RunDetachedStoreAccess` (a bound from now) or
`RunDetachedStoreAccessUntil` (a deadline the caller holds), both on
`DetachedStoreContext`; only that helper, `DetachedAtStopContext` (below) and
`SyncStore.Close` detach by hand
(`TestDetachedContexts_TheSyncTreeDetachesOnlyThroughTheOneHelper`,
`TestHandMadeDetaches_NamesTheFunctionOfEachDetach`). Once the run's context
ended, every one of them ends at the stop's one deadline when that comes
before its own bound: the run marks its context (`withRunStop`,
`syncexec.WithRunStop`, on the watch's context and on a one-shot pass's, which
the workers run under), and `RunDetachedStoreAccess` reads the stop's deadline
from it (`stopDrainBound` after the cancel, `canceledAt`, which any goroutine may
read). A worker's outcome commit or an executor write that starts after the
cancel therefore takes what remains of the stop's bound, not a whole bound of
its own; one that started before the cancel ends within its own bound, which
is the stop's bound and so ends no later
(`TestRunDetachedStoreAccess_AfterTheRunEndedSharesTheStopsDeadline`):

| Access | Where | Bound |
| --- | --- | --- |
| commit of a completed action's outcome | `worker.go` `commitOutcome` | `OutcomeCommitTimeout` (30 s) |
| record of an item a create made | `executor_transfer.go` `recordPendingCreate` | `OutcomeCommitTimeout` |
| clearing the intent of a create that succeeded | `executor_transfer.go` `clearPendingCreateIntent` | `OutcomeCommitTimeout`, or the outer deadline inside a detached caller |
| dropping the record of a placeholder the cleanup removed | `executor_transfer.go` `forgetRemovedPlaceholder` | `OutcomeCommitTimeout`, or the outer deadline inside a detached caller |
| restoring the baseline rows a failed release forgot | `engine_shortcut_release.go` `restoreForgottenRows` | one `OutcomeCommitTimeout` for every row, or the outer deadline inside a detached caller |
| clearing a succeeded action's retry work | `engine_retry_trial.go` `clearRetryWorkOnActionSuccess` | `OutcomeCommitTimeout` |
| a local snapshot observed before a shutdown | `engine_watch_local_observation.go` `applyLocalSnapshot` | the stop's one deadline (`runStoppedStoreAccess`, `stopDeadline`) |
| persisted-invariant checks (tests and debug only) | `engine_runtime_invariants.go` | `OutcomeCommitTimeout` |
| the records of the completions a stopping run drains | `engine_runtime_shutdown.go` `processShutdownCompletion` | one `OutcomeCommitTimeout` for the whole drain, measured from the cancel (`stopDrain`) |
| the WAL checkpoint in `SyncStore.Close` | `store.go` | `StoreCloseCheckpointTimeout` (10 s) |

An access detached inside a context that is already detached
(`DetachedStoreContext`) keeps the outer bound instead of starting its own
(`TestRunDetachedStoreAccess_ANestedAccessKeepsTheOuterBound`), so the
records of a stop, a success's retry-work clear among them, add up to one
bound.

Callers of `SyncStore.Close` (engine close, startup failure, reset, rebind,
the dry-run scratch store) pass their context as it is: Close detaches the
checkpoint itself. A healthy transaction takes milliseconds and waits at most
SQLite's 5 s busy timeout for a lock; the bounds only keep a store whose disk
stopped answering from holding a shutdown forever, and the watch control
plane's stop and close bounds are derived from them
(`sync-control-plane.md`, Stopping a runner).
`TestDetachedContexts_AlwaysCarryADeadline` fails on any
`context.WithoutCancel` in `internal/sync` or `internal/multisync` production
code that is not the first argument of `context.WithTimeout`,
`context.WithDeadline` or their `Cause` forms, except `DetachedAtStopContext`,
whose deadline is armed at the run's end (R-6.3.9).

The commit of an outcome and the record of a created item fail the action
they belong to, so both run through `RunDetachedStoreAccess`: its bound
expires with the cause `ErrStoreAccessTimedOut`, which it joins after the
store's error, since `database/sql` returns the context's error and not its
cause; joined last, its sentence is the reason the console prints. An
expired bound is then a store failure, classified as any failed commit is,
also once the run has ended, and never a request that timed out
(`TestWorkerPool_ACommitThatOutlastsItsBoundIsAStoreFailure`,
`TestUploadNewFile_ARecordThatOutlastsItsBoundIsAStoreFailure`). A stopping
run whose write of that failure fails on the ended run's context says it could
not record the result, since the record of done work is lost
(`TestEngineFlow_ACommitThatOutlastsItsBoundWhileStoppingIsSaid`).

A local scan that reaches the watch after its context ended is committed
under the stop's one deadline (`stopDeadline`: the running drain's, or
`stopDrainBound` after the cancel), never a bound of its own, so it cannot hold a
stop past that deadline. When the deadline cuts the commit short the lost scan
is said once at Warn and the watch ends as the stop asked, with no new error:
a scan is observation, not the record of work done, and the next sync scans
the tree again. Until 2026-11-23 the commit took its own 30 s bound and a
timeout there was read as the stop's echo and dropped without a word
(`TestWatchRuntime_AScanCommitTheStopsDeadlineCutsIsSaidNotAnError`,
`TestWatchRuntime_AScanAfterTheStopIsStillCommitted`).

A completion the run applies while it goes on (`applyLiveCompletion`, in the
watch loop and in a one-shot pass's results loop) runs on
`syncexec.DetachedAtStopContext`: a context the run's cancel does not cut,
with no deadline while the run goes on, which from the cancel ends at the
stop's one deadline with `ErrStoreAccessTimedOut` as its cause. A cancel that
lands while the completion is being applied lets it finish its records, as a
completion that reaches the drain after the cancel does, and from that moment
it starts nothing (`isStoppingRun` reads `syncexec.RunHasEnded`: no probe, no
admission, no release of held work). A record the deadline cuts short is
counted in the stop's one warning (`endStopDrain`), not returned as the run's
failure. A probe of OneDrive already under way at the cancel runs to its end
or to the stop's deadline, whichever comes first. Its deadline is armed when
the run's context ends, not in the same expression, so
`TestDetachedContexts_AlwaysCarryADeadline` names it as its one exception
(`TestWatchRuntime_ACompletionAppliedAtTheCancelIsRecorded`,
`TestWatchRuntime_ACompletionAppliedAtTheCancelIsCountedWhenTheStopsTimeRunsOut`,
`TestEngineFlow_ALiveCompletionAppliedAtTheCancelIsRecorded`,
`TestDetachedAtStopContext_EndsAtTheStopsDeadlineOnceTheRunEnded`). Before
2026-11-23 such a completion ran on the live context and the cancel cut its
records.

### Permission recovery

Permission blockers are revalidated automatically; there is no manual retry or
manual maintenance CLI for them. Observation may create or clear read-boundary
facts directly when current truth proves the blocker or its recovery. Probe and
execution may create or clear persisted write scopes when write access is
affirmatively denied or restored. A raw `403` or `os.ErrPermission` is only a
trigger to probe; the probe returns evidence only, and only the engine-owned
permission handlers may activate or release a write-side scope. The probe's
Graph failures are evidence (none) and Debug; a failure to read the persisted
block scopes (`ActiveRemoteBlockedBoundaries`) is a store error that
`handle403` returns, never "no blocked boundaries", which would re-admit
writes under a read-only subtree.

Ownership splits by access kind:

- read boundaries (`perm:dir:read`, `perm:remote:read`) are observation-owned
  boundary tags on `observation_issues`
- write scopes (`perm:dir:write`, `perm:remote:write`) are
  probe/execution-owned persisted `block_scopes`
- file-level local permission failures remain exact `retry_work` rows with the
  normal reconcile backoff; they are not promoted into `block_scopes` unless a
  later probe proves a subtree-wide boundary

Permission handling may still tag blocked `retry_work` with a read-boundary
`ScopeKey` for derived truth and reporting, but only
`ScopeKey.PersistsInBlockScopes()` outcomes may materialize `block_scopes`
rows.

Read boundaries clear only when a later observation batch no longer proves the
corresponding issue-boundary fact.
Remote write block scopes clear through normal timed trials, successful write work, or
cleanup that leaves no blocked work. They do not have a separate global
maintenance cadence.

A local `EROFS` is handled by the same local probe as `os.ErrPermission`
(`shouldHandleLocalPermission`). The probe walks up from the failing path's
parent while each directory is still on a read-only mount (statfs mount
flags `ST_RDONLY`/`MNT_RDONLY`, which cover `bind,ro`; `faccessat(W_OK)`
answering `EROFS` when statfs cannot) and stops at the sync root, so the boundary
is the inner read-only mount point or the root itself. It records a
`local:read-only:<path>` write scope with condition `local_read_only`: the
same family, blocking and trial behavior as `perm:dir:write`, but its own
condition, because no permission change fixes it. A writable parent keeps the
failure per file (`TestPermHandler_HandleLocalPermission_ReadOnlyMountIsOneBoundary`,
`TestPermHandler_HandleLocalPermission_ReadOnlySyncRootBlocksWholeTree`,
`TestPermHandler_HandleLocalPermission_ReadOnlyWithWritableParentStaysPerFile`).

Remote `403` handling is intentionally narrow:

- raw `403` never creates a permission block scope by itself
- only remote-write actions may invoke remote write-denial probing
- probe-confirmed write denial may activate `perm:remote:write`
- observation-owned `remote_read_denied` and `remote_root_not_found`
  findings come only from remote observation/probe at the observation
  orchestration seam

### Retry and trial release

Retry and trial release is retry-owned, but it is no longer timer-time
replanning. Current-plan preparation prunes stale `retry_work` against the
latest actionable set, loads the surviving `retry_work` / `block_scopes`, and
initializes the current runtime's held-work indexes. Admission then decides,
for each dependency-ready exact action, whether it dispatches now, stays held
behind `next_retry_at`, or stays held behind an active `scope_key`.

Held retry release and held trial release operate only on that current
runtime state:

- held retry release emits exact held actions whose `next_retry_at` is due
- held trial release emits one deterministic held blocked candidate for each
  due scope
- neither held-release path rebuilds an `ActionPlan`, refreshes current
  truth, or walks a second dependency closure

Scope lifecycle is owned only by `block_scopes` plus blocked/unblocked
`retry_work`. Timed transient scopes are discarded when no blocked
`retry_work` remains for their `scope_key`. Remote write block scopes follow
that same rule; recovery happens through normal timed trials or successful
writes, not through a separate maintenance loop. A scope row may still share a
`scope_key` with observation or ready retry rows for reporting/history, but
the engine keeps a blocker active only while blocked `retry_work` still
exists. Scope release changes the one authority and its cache together: the store
makes the batch's blocked rows ready and returns them, the run's retry cache
takes exactly those rows, and the current runtime flips the matching held
entries into due retry-held work so one-shot and watch can
continue without waiting for a replan. Trial-driven reclassification from one
blocked scope to another follows that same ownership rule: the newly
reclassified exact work moves to the new scope immediately, but the old scope is
discarded only after its prior `scope_key` no longer owns any blocked
`retry_work`. If blocked work remains under the old scope, the engine rearms that
retained scope's next trial interval in the same transition so it does not stay
immediately due after the just-finished trial.

### Release ramps and activation retires admitted work

Measured on a live account on 2026-11-01 (R-6.8.24): with 10,000 small
uploads planned against a rate-limited drive, a successful trial released the
whole backlog at once, the workers drained it through one 429 after another,
each failure re-held its action and re-activated the scope, and the next trial
repeated the flood. The client made 22-28 requests a second, of which 3,167
and then 5,416 per five-minute window were 429s, while about ten files were
uploaded, and `throttle:target:drive:<id>` was "released" 191 times in 15
minutes against one announced activation. Two rules fix both halves:

- **Release ramps.** A successful trial puts the scope on probation instead of
  removing it: `releaseScopeBatch` releases the first `NextReleaseAllowance`
  held entries of the scope in held order (the transfer worker count, at
  least `releaseRampMinimumBatch`), the store marks exactly those rows ready
  (`ReleaseScopeWork`), and the scope stays in the ledger with that allowance
  (`ActiveScope.ReleaseAllowance`) and a trial re-armed one interval out, so
  a probation that stalls (every member superseded, a replan rebuilt the
  runtime) recovers by an ordinary trial. The batch's members are dispatched
  as trials of the scope, which is what lets admission pass them while the
  scope still blocks everything else, and what routes their outcomes back:
  the batch's last member to finish (`BatchOutstanding` reaches zero)
  doubles the allowance and releases the next batch. The ramp advances per
  batch, not per success: releasing a doubled batch on every member success
  cascaded 4+8+16+32+64 admissions off five successes, so the whole backlog
  was "released" (and the scope removed) long before it had run, and the
  next 429 began a new announced episode on every pass. A batch whose last
  member failed releases nothing; the trial that is due one interval later
  resets the count and its success continues the ramp. The scope is
  removed, the `scope_released` event emitted and "Resumed syncing" said
  once, by the batch that releases the last blocked row (the store deletes
  the row in that transaction). A 429 by a member re-blocks:
  `extendScopeTrial` takes the new `Retry-After`, resets the allowance, and
  the next trial starts from the first batch again. The 429 also leaves the
  ramp a memory, `SlowStartThreshold` (`SlowStartThresholdAfterThrottle`).
  Whatever re-blocks a blocking scope keeps the later of its current
  deadline and the new one (`latestTrialDeadline`; a scope on probation
  holds only its stall-recovery re-arm, so the 429 that ends a probation
  sets the deadline outright): the transfers in flight when a
  throttle hits each answer with their own `Retry-After`, later ones longer
  because Microsoft extends the penalty for every request made inside it,
  and their completions reach the loop in scheduler order; a shorter one
  applied last would put the trial inside the penalty, where it costs a
  429 and another extension
  (`TestEngineFlow_LaterShorterRetryAfterNeverPullsTheTrialEarlier`). The
  threshold is
  half the batch that drew it, at least the first batch. The next ramp
  doubles only up to that threshold and then grows by one per batch
  (`NextReleaseAllowance`; TCP's slow start to ssthresh, then additive
  increase, RFC 5681 §3.1), because pure doubling overshoots the limit by up
  to 2x on every cycle and each overshoot costs a full `Retry-After` plus
  Microsoft's penalty for requests made while throttled. The threshold is
  persisted in `block_scopes.slow_start_threshold`: a one-shot pass builds a
  fresh runtime from the store, and a watch restart does too, so a memory
  kept only in the ledger would be lost exactly when it is needed. The
  allowance and the outstanding count stay runtime-only; a restart starts a
  fresh trial, and since persisted scopes are loaded before any admission, a
  run started inside the `Retry-After` holds everything the scope blocks and
  sends nothing to the drive before `next_trial_at`.
- **Activation retires admitted work.** Each block activation
  (`applyBlockActivation`, `extendScopeTrial`,
  `transitionTrialScopeToPersistedBlock`) bumps the scope's `Generation` and
  then takes the admitted, not yet dispatched work the scope blocks out of the
  outbox (`retireAdmittedWorkBlockedBy`); the flow holds it under the scope
  and persists it blocked through the ordinary `holdActionUnderScope` path.
  Work a worker already took finishes and is classified normally. A member's
  completion carries the generation it was released under
  (`TrialScopeGeneration`): a success from before a re-block is an ordinary
  success and releases nothing, and a member whose scope was removed while
  it ran is handled as an ordinary completion (its 429 starts a new episode).
  One-shot's dispatch channel is unbuffered like watch's, so admitted work
  stays engine-owned until a worker takes it; with a plan-sized buffer there
  was nothing to take back. Both loops apply finished outcomes before handing
  out the next action, so a 429 is seen before more work reaches the workers
  and an episode costs at most the transfers already in flight.

The announcement rules (R-6.6.30) are unchanged: one Info per throttling
episode, repeats and batch releases at Debug, "Resumed syncing" once when the
scope is actually removed.

### Cold start and batch jitter

Two follow-ups measured on the same live account after the ramp landed.

- **A fresh plan slow-starts** (R-6.8.25, `syncsched/cold_start.go`).
  The ramp above paces re-admission once a scope exists; a plan with no
  scope opened at full `transfer_workers` concurrency, and eight workers of
  small uploads on a personal drive made 19 requests a second and drew the
  first 429 within a minute. The scheduler, the single owner of dispatch
  state, keeps one `coldStartRamp` per throttle target
  (`Action.ThrottleTargetKey`, the drive Microsoft meters and a throttle
  scope blocks): an in-flight allowance that starts at
  `ColdStartInitialAllowance` (2) and doubles after each round of that many
  successful worker-run completions, up to the worker pool size
  (`workerPoolSize`, the pool's floor included). Handing an action to a worker and its
  completion keep the per-target in-flight count, so an action whose
  dependents are waiting counts as one in flight and nothing more, and
  dependency order is never starved: the dispatch picker takes the first
  admissible outbox entry, not necessarily the head. A block activation
  (`applyBlockActivation`, `extendScopeTrial`,
  `transitionTrialScopeToPersistedBlock`) hands the target over
  (`handOverColdStart`): a throttle scope takes its drive, a service scope
  every target, and from then on the scope's ramp paces admission and the
  allowance no longer gates. A plan that starts under a persisted throttle
  scope (a run inside the `Retry-After`, a restart on probation) is handed
  over in `initializeRuntimeState`, so the two ramps never stack. The
  allowance is runtime state of one plan: `initializeRuntimeState` resets it
  on every one-shot pass, the watch bootstrap and each replan, which is also
  when a changed worker count takes effect. Publication-only actions never
  reach a worker and do not count. Both loops and the reverse-dispatch test
  order go through the same picker. While every worker is busy the picker
  looks for nothing (`Scheduler.WorkersBusy`): the completion that frees a
  worker asks again. Looking read the whole outbox and found nothing, since
  all of a one-drive plan has one target and that target is full, so a first
  sync's dispatch cost grew with the square of its files; taking the head
  moves nothing behind it (`markDispatched`). At 100k files the first sync
  took 18% less time and half the user CPU
  ([dispatch without scanning](../research/2026-12-21-dispatch-without-scanning.md),
  `TestNextDispatchable_LooksForNothingWhileEveryWorkerIsBusy`,
  `TestMarkDispatched_KeepsTheOrderOfTheRest`).
- **A released batch is spread over a window** (R-6.8.24). `releaseScopeBatch`
  gives each member an admission instant, `TrackedAction.AdmitAt`, uniformly
  within `ReleaseBatchAdmissionWindow` (1 s) of the release through the
  engine clock's `Jitter`, so a batch of 32 does not reach the drive as one
  spike and tests stay deterministic on the manual clock. The trial itself,
  released by `drainDueHeldWorkNow` at the server-given `Retry-After`, has no
  jitter: it is the one request that deadline allows. The watch loop's
  picker arms an admit timer for the earliest parked member and wakes on
  it; a one-shot pass has no runtime signals by design, so its results loop
  waits in-loop on the same clock, bounded by the window and interrupted by
  any completion, rather than ending the pass with members parked. A
  queued action held back with nothing in flight to make room is a broken
  invariant and ends the pass with an error rather than a hang.

The shared picker is `nextDispatchable`: the first outbox entry, in order,
that is due and whose target has room; -1 and the earliest admission instant
when none is. `markDispatched` is the one place an action leaves the outbox
for a worker, and it emits `action_dispatched` for diagnostics.

A successful completion clears the action's `retry_work` row
(`clearRetryWorkOnSuccess`). A store failure there is returned like any other
store write failure in the completion path, not logged and dropped: the row
left behind keeps `status` listing a file that just synced as retrying and
schedules a redundant retry.

Fatal authentication failures are not retry-owned. A `401` action completion
marks the account auth requirement and stops the runtime; it must not create
`retry_work`, activate `block_scopes`, or leave a timed trial path behind. The
catalog auth requirement is the durable restart fact for that class of failure.
It is the requirement of the engine's own account, its token owner
(`EngineMountConfig.AccountCanonicalID`), found by canonical ID: another
account at the same address is neither marked by this engine's 401 nor
revalidated or cleared by its startup proof
(`TestRunOnce_TheSignInRequirementIsTheSyncedAccountsAloneOfTwoAtOneAddress`).
The account is marked once per run, and the failure is returned, not logged:
the CLI prints it once as a sign-in message, and the same 401 on other
in-flight transfers adds nothing (`fatalCompletionError`).

## Console Reporting

A console WARN is shown to every user at default verbosity and ERROR even
with `--quiet`, so the engine keeps both for things a user must notice and
reports each fact once (R-6.6.21, R-6.6.22, R-6.6.30):

- Per-file failures belong to the sync console's activity line. The executor
  logs a failed action at Debug, and the end-of-pass retry summary is INFO
  (R-6.6.12).
- Errors the engine returns (fatal sign-in, all observers stopped, worker
  baseline/commit failures, scanner root checks) are not also logged at
  WARN/ERROR.
- A persistent condition is reported when it starts or changes: skipped
  files only when newly found (diffed against the persisted observation
  issues), block scopes once on activation (throttling and outages at Info),
  poll failures once per outage via `PollOutageLog` with an Info on recovery,
  socket.io retries once at Info, the watch condition summary only when a new
  kind of condition appears (a moved count at Debug, and an unchanged
  breakdown not at all, `TestWatchConditionSummary_DebugLineOnlyWhenTheBreakdownChanges`;
  a failing read of the conditions for it warns once per failure streak,
  repeats at Debug and notes its recovery at Info,
  `TestWatchConditionSummary_AFailedReadIsLoggedOnce`),
  and the inotify limit once with its fix. A
  blocked shared-folder cleanup is persisted and warned once when it first
  blocks (or its reason changes), retried quietly after that, and never
  returned as a pass error. A failing rescan after dropped watch events warns
  once per distinct error, and the initial pass's periodic "waiting for the
  remaining changes" line repeats only when its counts move.
- A worker commits a finished action's outcome on a context detached from
  shutdown (bounded by `OutcomeCommitTimeout`), so Ctrl-C between the
  transfer and its commit cannot drop the record of work already done. That
  bound is the longest a canceled engine waits on its store, and the watch
  control plane derives its bound on a drive's stop from it
  (`sync-control-plane.md`, Stopping a runner). The
  record of a new file's created item is written the same way (R-5.6.15,
  `TestUploadNewFile_CreatedItemIsRecordedWhenTheActionIsCanceled`).
- Shutdown is quiet: cancellation and repeat-fatal errors in shutdown
  bookkeeping, a canceled safety scan or full-refresh commit, the final
  dirty-buffer drain, the post-sync housekeeping of a pass whose context was
  canceled (it skips the transfer-leftover cleanup without starting a failure
  streak, `TestPostSyncHousekeeping_CanceledContextIsQuiet`), and a canceled
  create attempt that did not succeed, which keeps its pending-create intent
  instead of failing to clear it
  (`TestUploadNewFile_CanceledCreateKeepsItsIntentQuietly`), are Debug. One
  that succeeded clears its intent on a detached, bounded context. A stop
  whose one bound cut records short is not quiet: it warns once, with their
  count.

## Logging

The JSON log file is on by default at Debug, so the engine logs enough there to
reconstruct a run without repeating it (R-6.6.42):

- A planned action is followed by its `run_id` and `action_id`: `action planned`
  carries the facts of each side the plan decided it from, then `action
  admitted` or the scheduler's `holding action` with the reason, then `action
  dispatched`, the worker's own records, and `action completed` with its class
  and error; a failure's `retry_work
  recorded` says when it is due. An action that never runs is named with what
  stopped it: a new plan, the shutdown, or the action it waited for
  (`TestEngineLog_FollowsEachActionFromThePlanToItsResult`,
  `TestEngineLog_SaysWhatAFailedActionBecame`,
  `TestEngineLog_NamesEachActionANewPlanRetires`).
- Each phase of a pass (the OneDrive and local observations, the plan, its
  execution, housekeeping) leaves a record with its counts and duration, and a
  choice between two ways to do it leaves its reason, such as a full OneDrive
  check rather than the change list
  (`TestEngineLog_RecordsEachPhaseOfAPassAndNoChangeListPosition`).
- Items are Debug, and Info holds what happens at most once per pass. A watch
  records its lifecycle, each phase change included, and a poll that changed
  nothing adds no item records (`TestEngineLog_FollowsTheWatchLifecycle`).
- The saved change-list position is a pre-authenticated link and is never
  logged; a record says only whether one is saved.
- Pure code (planning helpers, classification) does not log; the engine code
  that calls it logs what it answered.

## Activity Listener

`Listeners.Activity` reports each finished user-visible file action as an
`Activity` (kind, path, old path, size, success, will-retry, error), so the CLI
can name files instead of printing counts (R-6.6.18). It is emitted from
`applyRuntimeCompletionStage`, the one completion seam shared by one-shot and
watch mode, right after classification: successes and failures are reported,
shutdown and superseded completions are not (the work stopped on request or
was replaced by newer truth), and bookkeeping actions (baseline updates,
cleanups) are never activity. A dry run reports each planned action with
`Planned` set. `internal/multisync` tags activity with its mount
(`MountActivity`) so multi-drive output can say where it happened. The listener
runs on the completion path and must not block.

## Progress Listener

`Listeners.Progress` reports what a running pass is doing now, for display
only (R-6.6.39); what a run did stays with the activity listener and the report.
The loop reports the steps before the first transfer (`ProgressCheckingRemote`,
`ProgressCheckingLocal`, `ProgressPlanning`) for a one-shot pass and a watch's
first one, not for the watch's later passes, which are frequent and short, and
`ProgressPlanned` with what each new plan transfers, once the plan is ready: a
plan with nothing to do ends the planning step too. `ProgressEnded` says a run is
over, however it ended, so a drive that failed is not shown at a step while the
others go on (`TestRunWatch_ProgressEndsPlanningWhenThereIsNothingToDo`,
`TestRunOnce_ProgressEndsWithTheRun`). The transfer workers report
each upload's and download's start, bytes and end, which the executor hands the
engine (`syncexec.TransferProgress`, `sync-execution.md`). The hook runs for
every buffer moved, on several goroutines at once
(`TestRunOnce_ProgressFollowsThePassAndEachTransfer`,
`TestRunOnce_ProgressEndsATransferThatFailsOrPanics`).

## What The Engine Does Not Own

The engine does not own:

- multi-drive orchestration
- a durable action queue
- a mixed failure-reporting/control table

Those concepts do not belong in the target architecture.
