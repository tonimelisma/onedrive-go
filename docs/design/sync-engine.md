# Sync Engine

GOVERNS: internal/cli/sync_flow.go, internal/cli/sync_runtime.go, internal/sync/api_types.go, internal/sync/debug_event_sink.go, internal/sync/doc.go, internal/sync/engine*.go, internal/sync/engine_config.go, internal/sync/engine_debug_events.go, internal/sync/engine_runtime*.go, internal/sync/engine_watch*.go, internal/sync/observation_findings.go, internal/sync/permission_evidence.go, internal/sync/permission_handler.go, internal/sync/permission_probe_local.go, internal/sync/permission_probe_remote.go, internal/sync/permissions.go, internal/sync/permissions_rdonly_bsd.go, internal/sync/permissions_rdonly_linux.go, internal/sync/report_left_work.go, internal/sync/syncshortcut/shortcut_root_publication.go, internal/sync/watch_condition_log.go, internal/sync/watch_summary.go, internal/sync/unfinished_creates.go

Implements: R-6.2.17, R-2.1, R-2.1.7, R-2.8.21, R-2.15.3, R-2.15.6, R-2.8.3, R-2.8.5, R-2.8.6, R-2.8.7, R-2.8.8, R-2.8.10, R-2.8.11, R-2.10, R-2.14, R-2.16.2, R-2.16.3, R-6.3.4, R-6.3.5, R-6.6.17, R-6.6.30, R-6.8.24, R-6.8.25, R-6.3.8, R-6.3.9, R-6.3.10, R-6.10.29, R-2.4.18, R-6.10.31, R-2.8.20, R-2.8.23

## Overview

The engine is the single mounted content-root runtime owner. It coordinates:

- observation
- decisions, and the order in which their steps run
- execution
- durable outcome writes
- retry and trial scheduling
- scope lifecycle
- watch-mode refresh and maintenance work

The engine persists durable content-sync status through three authorities:

- `observation_issues`
- `retry_work`
- `block_scopes`

It does not use a mixed failure table as durable control state.
Parent namespace engines also persist where their shared folders are, and their
lifecycle, in a file beside the store ([sync-shortcut.md](sync-shortcut.md)). It keeps the shared folders' folders out of
ordinary parent content planning, records what each waits for, and declares child
runner/cleanup publications for the control plane. It is not child content retry state: child
engines still own `observation_issues`, `retry_work`, and `block_scopes` for the
shared folder's content.

`retry_work` and `block_scopes` are engine-owned control state, not
best-effort diagnostics. If the runtime cannot durably record or transition
required retry/scope state after an exact step result or admission decision,
it fails closed and terminates the current runtime. Product-facing last-sync
history is not a durable engine authority.

`observation_findings.go` is the engine-owned constructor boundary for
observation batches. Engine orchestration chooses when to reconcile those
batches durably or into a scratch store, but callers should not
assemble overlapping observation-managed batch shapes ad hoc. A batch's
managed types are the conditions it replaces: the local batch manages every
issue type a local scan reports (`LocalObservationManagedIssueTypes`, listed
in `sync-observation.md` under "Unavailable Is Not Absent"), so the full scan
that no longer reports a finding clears it, and the remote batch manages the
two root read issue types, `remote_read_denied` and `remote_root_not_found`
(`RootObservationManagedIssueTypes`),
so the next root observation replaces whichever one an earlier answer left
and a read that succeeds clears either
(`TestRootObservation_AnswerDecidesTheStoredRootIssue`); the release of a
removed shared folder that cannot be read reconciles the same batch empty.

## Ownership Contract

- Owns: single-mount runtime orchestration, watch-mode mutable state,
  worker-result classification, retry/trial scheduling, and scope lifecycle.
- Does Not Own: SQLite schema, Graph normalization, config parsing, or
  multi-mount daemon lifecycle. It holds no SQL text, table name or store
  transaction: every pass decides from a look the store reads
  (`SyncStore.ReadLook`, sync-store.md), in a one-shot pass, a dry run's
  scratch store and every watch replan (`TestEngineSources_CarryNoSQL`).
- Source of Truth: durable sync state in `SyncStore`, plus engine-owned
  in-memory runtime state for the currently running session.
- Allowed Side Effects: coordinating observers, decisions, executor, and store
  writes through injected boundaries.
- Mutable Runtime Owner: `engineFlow` is the single per-run mutable owner.
  One-shot and watch both execute through that same runtime state and the same
  loop; watch keeps it alive across waits and observation batches. The `Engine` itself is
  fixed after construction apart from the owners it holds: the protected
  roots are a `protectedRootSet` (`engine_protected_roots.go`) that guards
  itself, read through `current` (a copy: by every observer build, which the
  loop and the watch of OneDrive each do, and
  by housekeeping), because its `refresh` runs on the
  loop goroutine before every observation and off it on two goroutines: the
  watch of OneDrive's, and the multisync orchestrator's, whose final-drain acknowledgement
  (`Engine.AcknowledgeChildFinalDrain`) reconciles the shortcut roots (R-6.3.4).
- Error Boundary: the engine translates observer, decision, executor,
  permission, and store outcomes into engine-owned reports, retries, scope
  transitions, and durable authority writes.

## Verified By

| Behavior | Evidence |
| --- | --- |
| A one-shot sync runs further passes while the previous one left work another pass can finish (a look that was not whole, a superseded step, a shared folder in the way, a pause that ends soon), up to four and never in dry-run; its report adds up every pass. Watch replans by itself once an unfinished plan settles (R-2.1.7). | `TestRunOnce_OneShotUploadsLocalEditInsideFolderRenamedOnline`, `TestRunOnce_OneShotDryRunPlansOnePass`, `TestRunOnce_RemoteMoveWithLocalEditMovesThenUploads`, `TestRunOnce_SwapOfTwoNamesConverges`, `TestRunOnce_BothSidesRenamedIdenticallyKeepsTheRemoteEditPending`, `TestRunWatch_FinishesWorkTheBootstrapMovesLeaveForTheNextPass`, `TestRunWatch_FinishesTheRemoteEditBehindARekey`, `TestReport_WithPassAddsWorkAndKeepsTheLastHeldState`, `TestRunOnce_ReplansASupersededMoveInTheSameRun`, `TestRunOnce_WaitsOutAShortPauseBeforeTheNextPass`, `TestRunOnce_ASwapFinishesInOnePass` |
| One-shot sync remains a bounded observe-plan-execute run without a live user-intent mailbox. | `TestBootstrapSync_NoChanges`, `TestBootstrapSync_WithChanges`, `TestOneShotEngineLoop_ClosedResultsStillProcessBufferedRetryWork`, `TestOneShotEngineLoop_UnauthorizedTerminatesAndDrainsQueuedReady` |
| Dry-run one-shot sync builds a preview without executor, durable cursor commits, or durable observation-findings writes, while normal engine startup/store/close housekeeping still runs. The shared folders are placed on the copy only, and published for dry runs of their own. | `TestRunOnce_APreviewSaysOfTheSharedFoldersWhatTheSyncDoes`, `TestRunOnce_APreviewSaysWhatLeavesWithARemovedSharedFolder`, `TestRunOnce_APreviewSaysWhatItLeavesOut`, `TestRunOnce_APreviewSaysHowMuchCannotSync`, `TestRunOnce_APreviewChangesNothingInRandomHistories`, `TestRunOnce_DryRun_NoExecution`, `TestLoadDryRunCurrentObservation_ObservationFindingsStayScratchOnly`, `TestLoadDryRunCurrentObservation_LocalObservationFindingsStayScratchOnly`, `TestRunOnce_DryRun_MountRootDoesNotSaveScopedDeltaToken` |
| A step sync has no operation for (an unknown kind, side or item type, or a folder to be written as a file) stops that drive's pass before anything runs, naming the path (R-6.2.16, `syncexec.CheckStep`, which asks whether the worker has an operation for it); a watch replan ends with it and the drive's runner restarts with backoff (R-2.8.11). A worker refuses such a step too. | `TestCheckStep_RefusesWhatNoOperationCarriesOut`, `TestForecast_RefusesAnItemOfAnUnknownType`, `TestSteps_ADecisionThatCannotBeMadeEndsTheRun` |
| A failure that names a scope whose detection window is not crossed yet, and whose scope is not active, is persisted as timed retry work, and waits for no scope that does not exist; the activating failure alone waits for the scope it opened. The schema refuses work that waits for a scope without its row (R-2.10.33). | `TestRunOnce_AQuotaRefusalBelowTheWindowIsTimedRetryWorkNotABlock`, `TestRunOnce_ThreeQuotaRefusalsActivateTheScopeAndBlockTheRows`, `TestWaitingWorkSchema_RowsReferenceTheirScopeRow` |
| A one-shot sync whose pass left work under a pause OneDrive asked for (a drive throttle or the service scope with work held under it, `EarliestPauseTrialAt`) waits for that scope's trial when it is within `oneShotScopeWaitLimit` (ten minutes) and passes again within the four-pass bound (`waitOutPause`, through the `engineHooks.wait` seam: tests on a manual clock skip the wait unless they advance their clock in it); a longer pause is logged and left to the next sync (R-2.1.7). | `TestRunOnce_WaitsOutAShortPauseBeforeTheNextPass`, `TestRunOnce_LeavesWorkBehindAPauseLongerThanTenMinutes` |
| A one-shot sync whose pass gave up on a step as superseded (`applySupersededCompletion`, counted in `runResults.superseded` and reported as `Report.Superseded`) passes again within the pass bound even when nothing succeeded (`whatNext`), since the next plan sees the fresh truth; a 412 on a folder move while a file inside changed online leaves neither for the next sync (R-2.1.7). | `TestRunOnce_ReplansASupersededMoveInTheSameRun` |
| One page of the change list is fetched through `fetchDeltaPageWithRetry` (`retry.DeltaPagePolicy`, four attempts, 2 s doubling to 8 s on the observer's clock): a 5xx, a transport failure (a request that timed out among them, R-6.8.29) or a 429 is tried again before `fetchPage` returns the error, after the Retry-After it names when that is within `deltaPageRetryAfterLimit` (two minutes, waited as given); other 4xx, an expired cursor and a longer Retry-After surface at once, a watch then asks nothing before that time is over, whoever was told so and whatever is due or wakes it (`RootWatch.notBefore`, kept by `observeFrom` alone, through which every listing goes), and the loop stops only when its run has ended (`RunEnded`). The sync client set dispatches once by design, which is right for steps the engine retries itself; a listing has no such retry, so one 504 on one of its pages would fail a whole one-shot run (R-2.15.5). | `TestFullDelta_RetriesAServerErrorOnAPage`, `TestFullDelta_WaitsAShortRetryAfterOnAPage`, `TestFullDelta_ALongRetryAfterOnAPageIsLeftToTheCaller`, `TestRootWatch_VirtualTime_AWaitThatOneDriveAskedForIsWaitedOut`, `TestRootWatch_VirtualTime_AFullCheckThatIsToldToWaitIsFollowedByTheChanges`, `TestRootWatch_VirtualTime_ANotificationEndsTheWatchsOwnWait`, `TestFullDelta_AClientErrorOnAPageIsNotRetried`, `TestFullDelta_GivesUpAPageAfterItsAttempts`, `TestFullDelta_RetriesATimedOutPageUpToItsPolicy` |
| The local permission probe makes a folder that can be listed but not written (mode 0555, an ACL) the boundary of a write denial into it (`isDirWritable`), so the directory gets one scope with a timed write trial instead of each file its own retry; a per-file denial is recorded with its condition, on the durable curve, and said once (R-2.10.13, R-2.10.71). | `TestPermHandler_HandleLocalPermission_UnwritableParentIsAWriteBoundary` |
| Three things the engine does follow the issue type alone and come from its row (`issueTable`, sync-domain.md): the retry curve (`retryDelayForCondition`: a name collision waits on the durable curve whatever its class, every other member keeps the reconcile curve or is made durable by `ClassActionable`, and a value outside the enum waits on the durable curve), the boundary scope permission evidence names (`PermissionBoundaryScope`: the two local permission denials, a read-only filesystem and a remote write denial; every other member and a non-member name none, which the store refuses for blocked work), and the wording a block scope starts with (`BlockScopeLine`: throttling, an outage, a full drive, a full disk and a read-only filesystem in their own words, every other condition in words after the scope). Whether a condition clears without the user is decided by its key (`ConditionClearsAutomatically`: throttling and an outage), which sets the block-scope line's level (Info, else Warn; `blockScopeActivationLine` derives it from the issue type's family) and keeps the watch condition summary below a warning (`watchConditionSummaryAddsActionable`); every condition key is labeled in user words by its row (`conditionLabel`), and only a key outside the set is worded by its name. A failure kept as retry work with no condition is summarized under `transient_failure` (`noConditionSummaryGroup`), a log value and not an issue type (R-2.10.71, R-2.10.13, R-6.6.30, R-6.6.12). | `TestIssueKinds_WhatSyncDoesAndSaysForEachKind`, `TestConditionLabel_AKeyOutsideTheSetIsLabeledByItsName`, `TestEngineFlow_LogFailureSummary_GroupsFailuresWithNoConditionApart` |
| One-shot and watch share the same admission/runtime contract, while watch alone keeps the runtime alive until held work is due. | `TestLoop_VirtualTime_EverythingIsDoneAtItsTime`, `TestReleaseDueHeldRetriesNow_ReleasesHeldRetryEntriesOnly`, `TestReleaseDueHeldTrialsNow_ReleasesFirstHeldScopeCandidateAsTrial`, `TestPhase0_OneShotEngineLoop_TrialSuccessMakesFailuresRetryableAndReinjectableWithoutExternalObservation` |
| After a throttle, what waits goes out in held order at the pace of its drive, one step first; a further 429 closes the scope again and slows the drive down, admitted work a scope activation blocks is taken back from the outbox, and a one-shot pass that ends with such work still held reports it as left for the next sync (`Report.LeftForNextSync`, the planned work neither completed nor failed; the summary counts it as "will be retried"), the scope row is deleted once nothing waits for it, and the 429s an episode costs stay bounded by the transfers in flight (R-6.8.24). | `TestRunOnce_AThrottledBacklogGoesOutAtThePaceOfTheDrive`, `TestEngineFlow_TrialSuccess_LetsTheBacklogOutAtTheDrivesPace`, `TestEngineFlow_A429InAnOpenedScopeClosesItAgainAndSlowsTheDrive`, `TestEngineFlow_AnOpenedScopeGoesOnBesideLongTransfers`, `TestPace_APauseSlowsItsDriveDown`, `TestLoop_ScopeActivationRetiresAdmittedWorkItBlocks`, `TestOneShotRunner_ScopeActivationRetiresPendingOutbox`, `TestSyncStore_SaveScopes`, `TestSyncStore_BlockScope_Roundtrip`, `TestEngineFlow_OpenScope_AnEmptyScopeIsRemovedAndNotWaitedFor` |
| A drive begins with two steps waiting for an answer, and a round of answers doubles that up to the worker pool size; a transfer whose bytes move has its answer and holds back nothing; a 429 slows the drive down for the next pass too, and a later one-shot pass begins as the first did; replans leave the pace as it is, and what is older than five minutes is forgotten (R-6.8.25). | `TestPace_ADriveBeginsWithTwoInFlight`, `TestPace_VirtualTime_TheFirstBytesOfALongTransferWakeTheLoop`, `TestPace_RisesAlikeInEveryOrderOfThePlan`, `TestWatch_VirtualTime_PlansThatFollowEachOtherDoNotHoldThePaceDown`, `TestPace_KnowsNothingOfPlans`, `TestPace_WhatIsOldIsForgotten`, `TestInstall_AnOpenedScopeStaysOpen`, `TestPace_LongFirstTransfersDoNotHoldUpTheRest`, `TestPace_A429SlowsTheNextPassAndAFreshPlanBeginsLow`, `TestLoop_DispatchWaitsForThePaceOfTheDrive`, `TestPace_ARoundOfAnswersRaisesTheAllowance`, `TestPace_EachDriveHasItsOwn` |
| Superseded step completions end the step without success, ordinary retry or blocker mutation, and what waited for its step stays for the next look. | `TestClassifyResult_LocalPersistenceAndScopeRouting`, `TestEngineFlow_ProcessNormalDecision_SupersededIsNoSuccessAndNoFailure`, `TestEngineFlow_ProcessTrialDecision_SupersededDiscardsTheEmptyScope`, `TestOneShotEngineLoop_SupersededCompletionIsNoSuccessAndNoFailure` |
| A stopping run's completion, a scope trial's included, makes no permission probe and takes up nothing (`syncexec.RunHasEnded`): the steps that could run next stay for the next sync, and its due held work stays held. | `TestHandleCompletion_AfterCancelReleasesNothing`, `TestEngineFlow_AStoppingRunAsksOneDriveNothing`, `TestEngineFlow_AStoppingRunAsksOneDriveNothingForATrial`, `TestEngineFlow_AStoppingRunReleasesNoHeldWork` |
| Post-sync housekeeping skips the transfer-artifact cleanup for a pass whose protected-root refresh failed, warns once per failure streak and resumes when the store reads again (R-6.6.30). | `TestPostSyncHousekeeping_SkipsTransferCleanupWhenProtectedRootsCannotBeRead`, `TestPostSyncHousekeeping_SkipsProtectedShortcutRoots`, `TestPostSyncHousekeeping_SkipsConfiguredChildRoots`, `TestPostSyncHousekeeping_RespectsIncludedDirs` |
| A store failure while clearing `retry_work` after a successful step is returned from the completion path, and a store failure reading the persisted remote block scopes is returned from the 403 probe, and fails the completion, a scope trial's included, instead of answering "no blocked boundaries" or recording the 403 as ordinary retry work. | `TestClearRetryWorkOnSuccess_StoreFailureIsReturned`, `TestClearRetryWorkOnSuccess_RemovesResolvedRetryRow`, `TestPermHandler_Handle403_BlockScopeReadFailureIsReturned`, `TestEngineFlow_ProcessCompletion_BoundaryReadFailureFailsTheCompletion`, `TestEngineFlow_ProcessTrialDecision_BoundaryReadFailureFailsTheCompletion` |
| A step that keeps being superseded waits and is visible (R-2.8.10). A supersede is one more try in vain in the step's `retry_work` row, as a failure is, so there is one count, a later run goes on with it, a success resolves it and a plan without the step prunes it. The first two tries are due again at once; from the third on a supersede has the step wait on the durable curve (30 s doubling to 1 h, `staleRetryDelay`), so a wedge is a slow retry that status lists instead of a hot replan loop in a watch. The count belongs to what holds the step up: a condition only the user can clear that starts or ends starts another count (`RecordRetryWorkFailure`), so a stale try after it is due at once. Each supersede is logged at Debug, and the first of a run that has the step wait is warned about (`startsToWaitAsStale`), whether failures or stale tries came before. A run that leaves the step says so in its summary and exit status. A condition is said when it starts (`startsCondition`), whatever the count. | `TestApplySupersededCompletion_WarnsOnceWhenTheSameStepKeepsGoingStale`, `TestApplySupersededCompletion_TheThirdTimeTheStepWaits`, `TestRecordRetryWork_AnotherConditionStartsAnotherCount`, `TestApplySupersededCompletion_WarnsWhenFailuresCameBefore`, `TestReconcileRuntimeState_APlanWithoutTheStepForgetsItsStaleTries`, `TestRunOnce_AStepThatStaysStaleIsLeftWorkAndShownAsRetrying`, `TestRunOnce_AStepThatIsStaleAndFailsInTurnIsShownAsRetrying`, `TestStaleRetryDelay_IsNoneAndThenDoublesToACap`, `TestRecordRetryWork_AConditionAfterAStaleTryIsSaid`, `TestRunOnce_RandomizedBidirectionalEditsConverge` |
| Every batch of ready steps leaves through one engine-owned dispatch order (`engineHooks.dispatchOrder`, nil in production), and a test can serialize the worker pool to one worker (`engineHooks.serializeWorkers`), so a test pins the execution order forward, reversed or seeded-shuffled (R-6.10.31). A second hook (`engineHooks.recordDispatch`, nil in production) is told every step a batch dispatches, after the dispatch order and also for a batch of one step; it receives copies, so it records without being able to reorder, and the model test keeps it in its transcript. Every TestRunOnce_ scenario also passes with the batch reversed, and one model-test seed replays the same steps and trees, as twenty runs of each of the chaos seeds 1, 2, 50 and 79 do (`TestModel_ChaosSameSeedReplaysIdentically`, R-6.10.34). `ONEDRIVE_GO_DISPATCH_ORDER=forward|reverse|shuffle:<seed>` runs the package's test engines under one order. The reversed re-run and the replay are exhaustive tests: `go test -short` (the per-PR `verify quick` lane) skips them (`SkipInShort`), and the full profiles and nightly CI run them. | `TestReverseDispatch_RunOnceScenariosPass`, `TestRunOnceScenarios_AreThePackagesOwnTests`, `TestModel_SameSeedReplaysIdentically`, `TestRecordDispatch_OneStepPassLeavesItsRecord`, `TestRecordDispatch_RecordsTheOrderTheBatchLeavesIn` |
| Timing-dependent watch behavior is tested on a virtual clock (`InVirtualTime`, a `testing/synctest` bubble): the real timers run and the tests state exact durations -- a plan one quiet time after the last change and at its latest time while changes keep coming, the safety scan at its interval -- without real waiting. | `TestLoop_VirtualTime_ChangesArePlannedOnceItIsQuietAndAtTheLatestInTime`, `TestWatch_VirtualTime_SafetyScanFindsAMissedFileAtItsInterval` |
| One invariant assertion (`assertSyncInvariants`) checks a converged sync for the model test and key scenarios: a further pass changes nothing; the trees agree; every content either side held is still on a side, or in the fake OneDrive's recycle bin or versions; integrity and foreign-key checks pass; the synced state agrees with remote_state and local_state; retry_work and held deletes are empty, no step is begun and no item has a temporary name; no partials or upload sessions remain, and no empty file on either side outside an explicit allowance: the paths a scenario that syncs zero-byte files on purpose declares (`syncHarness.emptyFilesAllowed`) and the lost-WAL crash variant's placeholders, by item, with the hard links and renamed copies the user makes of them, by the file's identity (`syncHarness.allowCopiedPlaceholders`), so a lost claim's empty file at an ordinary name fails as one at a conflict-copy name does. | `TestStrayEmptyFiles_EveryEmptyFileNeedsAnAllowance`, `TestRunOnce_RandomizedBidirectionalEditsConverge`, `TestRunOnce_ItemMovedIntoRemotelyDeletedFolderIsDeletedLocally`, `TestRunOnce_RemoteMoveChainIntoVacatedPathConverges`, `TestRunOnce_RemoteFileReplacedByNonEmptyFolderWithLocalEditKeepsBoth` |
| The model test's operations cover the shapes that found most sync bugs: beyond create, edit, delete, move, mkdir and type change, a remote swap, a remote delete and re-create at the same path, the same rename on both sides, divergent renames, a local move with a remote edit and the reverse, a hard link, a move then re-create, a folder rebuilt with new inodes, case-only renames (on a case-sensitive filesystem), cross-side case-variant creates, percent and plus names, and wiping a side, whose first pass must hold the deletes. The model plays the user who renames a name collision the engine reports, and advances the engine clock past retry backoff between passes. The model test, its replay, chaos and crash variants and the reconcile matrix are the exhaustive tier: skipped under `go test -short` (the per-PR lane), run by `verify public` and nightly CI; the named TestRunOnce_ scenarios they generalize stay in the short lane. | `TestRunOnce_RandomizedBidirectionalEditsConverge` |
| A process killed at a commit boundary recovers: crash points after OneDrive moved an item, after a local rename, after a new file's empty item exists but before its record (only the intent knows it is ours), after an upload reached OneDrive, after a download was renamed into place, after a local delete removed the file, after OneDrive deleted an item, after a replacing local move deleted the file at its destination and before it renamed, and before an observation window or a step outcome commits (`crash_points.go`; the `CrashAt` hook of `syncexec.Hooks` and of `syncstore.Hooks`, nil in production). A fresh engine on a snapshot taken at each point (committed database, local tree with its file identities, OneDrive as it is) converges with nothing lost, and so does one whose database lost every commit since the last checkpoint. At the replacing move's point a test of its own also holds the state the crash leaves: with the database as committed, the next plan finishes the move and deletes nothing on OneDrive (`TestCrashRecovery_ReplacingMoveBetweenItsTwoStepsFinishesTheMove`). At the two delete boundaries the file deleted on OneDrive is gone here and in OneDrive's recycle bin, the file deleted locally is deleted on OneDrive exactly once and neither re-uploaded nor downloaded again, and both synced rows are gone. The model test also crashes every batch of a few seeds at a seeded point and continues on the recovered engine. The per-crash-point test runs in every lane; the seeded model variant is exhaustive and skipped under `-short`. | `TestCrashRecovery_EveryCrashPointConverges`, `TestCrashRecovery_DeleteBoundariesDeleteOnce`, `TestModel_CrashAtSeededPointsRecovers` |
| Executor live preconditions use the same superseded completion path as worker-start and admission stale-work checks. | `TestExecuteRemoteDelete_NotFoundPreflightReturnsStalePreconditionAndDoesNotDelete`, `TestExecutor_RemoteDelete_ConditionalMismatchReturnsStalePrecondition`, `TestExecutor_RemoteMove_ConditionalMismatchReturnsStalePrecondition`, `TestExecutor_LocalDelete_FolderIdentityChangedReturnsStalePrecondition`, `TestExecutor_Upload_SourceHashChangedBeforeTransferReturnsStalePrecondition`, `TestExecutor_Download_TargetAppearsBeforeRenameReturnsStalePrecondition` |
| Shutdown is a fact about the run, never the shape of an error (R-6.8.29). The worker records on each completion whether the context it was started under had ended when the step returned (`Completion.RunEnded`, through `RunEnded`), and the classifier reads that field and no context: a completion is a shutdown only when its run had ended and its error is the cancellation's own echo (`isCancellationEcho`); a separate failure that landed during the stop keeps its class. With the run going on, a request that timed out (`IsRequestTimeout`: a transport timeout carries `context.DeadlineExceeded` or says it timed out; a transfer the stall watchdog abandoned carries `graph.ErrTransferStalled`) is retry work with `request_timeout` and outage evidence (the next row), so its dependents wait for its retry instead of being dropped and a one-shot run counts it as left work it will retry; a cancel with a live run is retried too and said at Warn with the step's path and kind (`isLiveRunCancel`), since no cancel the engine makes reaches a step while its run goes on (syncexec's `ErrStepReturned` and `ErrWorkerPoolStopped`, the engine's `errRunFailed`, each a `syncdomain.CancelCauseError`, which answers to `context.Canceled`: a request that carries one in place of `context.Canceled` still reads as canceled, so what a cancel interrupts once its run has ended is a shutdown). Only `isCancellationEcho`, `IsRequestTimeout`, `isLiveRunCancel` and `CancelCauseError.Is` read the two context errors off an error, and only `isWatchShutdownError`, `classifyResult`, `logSuppressedShutdownCompletionError` and `withTimerPanic` call `isCancellationEcho`, each where its run has ended; a source-reading test holds both lists by file and function for the engine and the watch control plane. | `TestClassifyResult_TransportTimeoutIsARequestTimeoutUntilTheRunEnds`, `TestClassifyResult_SuccessAndShutdown`, `TestRunEnded_AsksTheRunNotTheError`, `TestRunOnce_TimedOutRequestIsKeptForRetryAndLeftWork`, `TestRunWatch_TimedOutRequestIsRetriedAndItsDependentRuns`, `TestRunOnce_ACancelWhileTheRunGoesOnIsRetriedAndSaid`, `TestContextErrorChecks_OnlyNamedReadersReadTheShape`, `TestContextErrorChecks_FindsEachFormInItsFunction`, `TestClassifyResult_StalledTransferIsRetryableNotShutdown`, `TestRunOnce_AFatalFailureEndsTheTransferItInterruptsAsAShutdown`, `TestCancelCauses_AnswerToCanceledAndNameTheirCancel`, `TestIsWatchShutdownError_OnlyTheEndedRunsOwnCancellation`, `TestContextErrorChecks_RefusesAnUnnamedSite`, `TestWatch_MountRootPollThatTimedOutBacksOffAndPollsAgain` |
| A request OneDrive never answered while its run goes on is outage evidence as a 5xx is (R-2.10.3): the server-answer table reads it as `ServerAnswerServiceOutage` (`classifyServerAnswer`: no status and `IsRequestTimeout`, which also takes a TLS handshake timeout and a read whose connection's keepalive found the server gone, network errors that say they timed out, an answer whose body brought nothing for the stall window (`graph.ErrResponseStalled`), a request or a body read on an HTTP/2 connection closed because its ping went unanswered (`graph.ErrConnectionLost`: graph types the library's untyped failure, and sync reads only the type), and a token Microsoft sign-in never answered for, without which no request reaches OneDrive), so the request-timeout branch of `classifyResult` takes its evidence from `deriveScopeKey`, the function a 504 uses: `SKService`, counted in the service window (five paths in 30 s), and a trial that times out keeps the scope as a trial a 504 answers does. Its own issue stays `request_timeout`. The outage is then said as a 5xx outage is: one activation line, one `service_outage` condition in status, one line in the watch condition log. Only the service's silence counts: a timeout the end of the run landed on is a shutdown, any other timeout that lands once the run has ended is retry work with no evidence, a cancel of the run or of something narrower is no evidence, a read of the local file an upload sends that timed out is the disk's failure (a chain that holds `*fs.PathError` is no network timeout), and an outcome commit or created-item record that outlasted its bound carries `ErrStoreAccessTimedOut`, which `IsRequestTimeout` refuses and the shutdown test does not take for the stop's echo, so it is classified as any failed store access is (actionable), and a stopping run that cannot write that failure down says it could not record the result. | `TestClassifyResult_EveryTimedOutRequestIsOutageEvidenceLikeA504`, `TestRunOnce_TimeoutsAgainstOneSilentServiceOpenOneOutageScope`, `TestRunOnce_OneTimedOutRequestOpensNoOutageScope`, `TestRunOnce_AnOutageOfTimeoutsIsOneConditionNotOnePerFile`, `TestEngineFlow_ProcessTrialDecision_ATimedOutTrialKeepsTheOutageScope`, `TestEngineFlow_OnlyTheServicesSilenceIsOutageEvidence`, `TestWorkerPool_ACommitThatOutlastsItsBoundIsAStoreFailure`, `TestUploadNewFile_ARecordThatOutlastsItsBoundIsAStoreFailure`, `TestEngineFlow_ACommitThatOutlastsItsBoundWhileStoppingIsSaid` |
| Every request that did not reach OneDrive is one family with the timeouts (R-2.10.3): `syncexec.IsServiceUnreached` is `IsRequestTimeout` and `retry.IsUnreached` (a name the resolver does not find, a connection refused, a host or network that cannot be reached, a connection reset, each read off the `*net.OpError` or `*net.DNSError` net/http returns, never off a chain that holds a local `*fs.PathError`). The server-answer table reads every member as `ServerAnswerServiceOutage`, and `classifyResult` makes each retry work with `SKService` evidence in the service window while the run goes on, and retry work with no evidence once it has ended. A timeout's condition stays `request_timeout`; the others carry `service_outage`, so none is an issue that names the file. A cause that is plainly local (no route, network unreachable) gets the same scope and the same line, "OneDrive is temporarily unavailable": the remedy is the same and the scope's trial finds the network back either way. As one family, a dead link or a laptop waking from sleep is one outage, and no list of files that have nothing wrong and that the user is asked to act on. | `TestIsUnreached_Table`, `TestClassifyResult_EveryUnreachedRequestIsOutageEvidenceLikeA504`, `TestRunOnce_RefusedConnectionsOpenOneOutageScopeAndNoFileIssue`, `TestRunOnce_OneRefusedConnectionOpensNoOutageScope` |
| A stale precondition is classified before any server answer its error chain also carries (only shutdown, a request that timed out, a durable name collision and a cancel with a live run come first), so a create's 409 resolved as stale, a conditional overwrite's 412 or any other status is superseded and replanned in the same run, not held as retry work; and a superseded completion never reaches the permission probes. (R-2.8.7, R-5.6.2). | `TestClassifyResult_StalePreconditionIsSupersededWhateverStatusItCarries`, `TestEngineFlow_ProcessNormalDecision_StaleCompletionIsNeverProbedForPermissions`, `TestRunOnce_AnOverwriteThatMeetsAnEditIsReplannedInTheSameRun` |
| The run records aggregate stale-work perf counters without exposing paths or IDs. | `TestLoop_QueuePendingReplanRetiresOldOutbox`, `TestSnapshotAttrs_IncludesStaleWorkAndObservationCounters` |
| Watch shutdown enters drain before it takes in anything else, a due plan and closed intake channels included, so the loop's timer stops at the observable shutdown boundary. | `TestLoop_RunLoopStep_ACancelComesBeforeADuePlan`, `TestLoop_RunWatchLoop_CanceledWithADuePlanDrainsBeforeReturn`, `TestLoop_RunWatchLoop_CanceledWithADuePlanDrainsFromBootstrapPhase`, `TestRunWatch_ShutdownStopsRetryAndTrialTimers` |
| The observer-backed watch loop starts through an explicit phase boundary after the start has settled, so a stale syncing phase cannot make a running watch exit cleanly without observer intake. | `TestLoop_ObserversStartFromASettledBootstrap`, `TestLoop_ObserversStartNeitherInADrainNorTwice`, `TestLoop_RunWatchLoop_BootstrapPhaseQuiescesToReady`, `TestRunWatchLoop_SteadyStateCompletionWithoutDrainingIsAnError`, `TestRunUntilSettled_BootstrapCompletionStaysClean`, `TestRunWatch_CancelBeforeTheObserversStartIsACleanStop` |
| A panic inside a watch observer, in a full check of OneDrive too, fails its mount instead of terminating the process, a panic in the socket.io wake source leaves watch polling on its interval, a worker's panic fails that step, and each is logged once at Error with its stack (`panicguard.Recovered`) so the failure stays diagnosable after the goroutine is gone (R-6.3.8, R-6.3.10). | `TestRecoverObserverPanic_DeliversPanicAsObserverError`, `TestRecoverObserverPanic_CleanExitReportsNothing`, `TestRecoverObserverPanic_FullChannelDoesNotBlock`, `TestRunWatch_LocalObserverPanicFailsMountInsteadOfCrashing`, `TestFullCheck_APanicFailsTheMountInsteadOfCrashing`, `TestRunWatch_SocketIOWakeSourcePanicKeepsWatchRunning`, `TestWorkerPool_PanicRecovery`, `TestEveryGoroutineHasAPanicBoundary` |
| A timer callback's panic ends the run `RunOnce` or `RunWatch` bound with an error wrapping `panicguard.ErrPanic`, its steps in flight ending as at a stop; a panic while no run is bound is only logged; every observer the engine builds runs on its one real clock (R-6.3.10). | `TestRunOnce_ATimerPanicEndsTheRunAndTheStepInFlightIsAShutdown`, `TestRunWatch_ATimerPanicEndsTheRunAndTheStepInFlightIsAShutdown`, `TestRealClock_ATimerPanicWithNoRunBoundIsOnlyLogged`, `TestEngineBuildsOneRealClockAndEveryObserverRunsOnIt` |
| The protected roots are the one `Engine` field rewritten while a run is live; the lock keeps the loop's observer construction and the off-loop refreshes race-free (R-6.3.4). | `TestRefreshProtectedRootsFromStore_ConcurrentReadersAreRaceFree` (run under `-race`), `TestNewMountEngine_LoadsPersistedShortcutProtectedRoots` |
| Housekeeping's transfer-artifact cleanup reads the protected roots through the lock, so a parent's final-drain acknowledgement, which rederives them on the multisync orchestrator's goroutine, cannot race it (R-6.3.4). | `TestPostSyncHousekeeping_ReadsProtectedRootsUnderTheLock` (run under `-race`) |
| Parent engines persist shortcut-root state, merge that state into protected-root observation filters on startup, route protected-root lifecycle signals through the parent engine, and suppress/report protected roots without turning them into parent content. | `TestNewMountEngine_LoadsPersistedShortcutProtectedRoots`, `TestNewMountEngine_DoesNotProtectCleanupPendingShortcutRoot`, `TestSyncStore_applyShortcutTopologyPersistsParentShortcutRoots`, `TestShortcutTopology_PersistsParentStateBeforeHandler`, `TestFullScan_SeesWhereASharedFoldersFolderIs`, `TestFullScan_ExpectedSyncRootIdentityMismatchReturnsMountRootUnavailable`, `TestEngine_AFolderDeletedHereDuringItsFinalSyncIsCleanedUp` |
| State changes of a shared folder are checked against a table, and only child work snapshots reach multisync. An acknowledgement goes to the live parent engine. | `TestShortcutRootStates_EachHasItsChangesItsWordsAndItsRunMode`, `TestValidateShortcutRootChange_RefusesWhatTheTableDoesNotHave`, `TestWatchRuntime_AShortcutFollowsItsFolderRenamedHere` |
| Console reporting states each fact once: sign-in and observer-exit failures are returned, not logged; persistent conditions (skipped files, block scopes, poll outages, socket.io retries, condition summaries, blocked shortcut cleanup) are reported when they start; shutdown bookkeeping stays below WARN. | `TestEngineFlow_FatalAuth_ReturnedOnceNotLogged`, `TestEngineFlow_SuppressedShutdownCompletionError_QuietForCancellationAndRepeatFatal`, `TestPollOutageLog_WarnsOncePerOutage`, `TestEngineFlow_SkippedFindings_WarnOnlyWhenNew`, `TestEngineFlow_BlockScope_ReportedOnceWhenItStarts`, `TestSocketIOWakeSource_RetriesNeverWarn`, `TestLoop_AnObserverThatEndsEndsTheRun`, `TestWatchConditionSummary_WarnsOnlyForNewActionableKinds`, `TestEngineFlow_LogFailureSummary_AggregatesRetryWorkBelowWarn`, `TestEngine_AFolderThatCannotBeRemovedIsSaidOnceAndTriedAgain`, `TestLoop_BootstrapWaitLogsOnlyWhenCountsChange`, `TestWorkerPool_RecordsAStepThatEndedAsTheRunWasCanceled`, `TestFullScan_UnreadableFileIsSkippedItemNotWarning` |
| The local findings batch manages every issue type a local scan reports, held to the scanner's source by a test, so a full scan clears a finding it no longer reports (an interrupted removal's leftover the user deleted) and keeps one it reports again; while watching is unavailable the scan that stands in (`LocalObserver.ScanInstead`) hands its finding set over like a safety scan, the empty set included (R-6.4.9, R-2.8.22). | `TestLocalObservationManagedIssueTypes_ManageEveryTypeALocalScanReports`, `TestSyncStore_ReconcileObservationFindings_InterruptedRemovalLastsAsLongAsTheLeftover`, `TestRunOnce_InterruptedRemovalReportClearsOnceTheLeftoverIsGone`, `TestLoop_FallbackScanRecordsAndClearsFindings` |
| A rescan that changes no committed truth schedules no replan and leaves the admitted plan dispatchable. | `TestLoop_SafetyScanWithoutNewTruthKeepsAdmittedPlan`, `TestLoop_SkippedFindingsReplanOnlyWhenTheyChange` |
| Pending watch replans retire old-runtime work that has not started yet, held work that comes due as a running step ends included, and leave replacement work to a fresh plan from current truth. | `TestLoop_RunNonDrainingWatchStepPrioritizesADuePlanOverDispatch`, `TestLoop_QueuePendingReplanRetiresOldOutbox`, `TestLoop_PendingReplanRetiresWorkThatComesDueAsAStepEnds`, `TestLoop_PendingReplanLocalObservationFailureAsksForALaterPlan` |
| `RunOnce`, `RunWatch` and `Close` put the engine's own perf collector on their context (`withOwnCollector`), so what the transports, the store and the transfers record counts on the mount's collector without its owner wrapping the context; a context that already carries it is left as it is (R-6.6.15). | `TestRunOnce_CountsOnTheEngineCollectorWithoutAnOwnerWrap`, `TestRunWatch_CountsOnTheEngineCollectorWithoutAnOwnerWrap`, `TestEngine_WithOwnCollectorWrapsOnceAndReplacesAnother` |
| A start syncs nothing, one-shot or watch, unless OneDrive answers for the drive the folder is set up for: there is no engine without the check, and a stored sign-in requirement stands until it passes (R-2.10.46). | `TestEngineStartup_SyncsNothingUnlessTheDriveIsTheOneItIsSetUpFor` |
| A startup proof that cannot clear a stored sign-in requirement because another process holds the catalog (by flock, or by the lock file a filesystem without flock uses), logs one Warn, keeps the requirement and starts; nothing is written without the lock, since the clear is a best-effort mark; the next start that can lock clears it (R-2.10.46). | `TestEngineStartup_LockedCatalogWarnsAndStarts` |
| A planning-state load error reads the same in a one-shot pass, the watch bootstrap and a watch replan, and names the failed query once (R-6.2.16). | `TestPlanningLoadError_SameTextInOneShotAndWatch` |
| A watch starts no observer before its fallible set-up has succeeded, returns only after the goroutines it started beside its loop have exited, and names, after one bound on the engine clock, a goroutine that ignores its context (R-6.3.4, R-6.3.9). | `TestStartObservers_LocalSetupFailureStartsNoObserver`, `TestRunWatch_ReturnsOnlyAfterObserversHaveExited`, `TestRunWatch_ObserverThatIgnoresItsContextIsNamedAfterTheBound`, `TestAckHandle_ConcurrentWithFullRefresh_IsRaceFree` |
| The scheduler's scopes and steps and the loop's timer are owned by the run's goroutine without a lock; each accessor runs a test-installed owner check, and the timer's callback touches only its channel (R-6.3.4). | `TestScheduler_OwnerCheckRunsOnScopesAndSteps`, `TestOwnerCheck_SchedulerScopesCatchASecondGoroutine`, `TestOwnerCheck_TheLoopsTimerCatchesASecondGoroutine`, `TestLoop_TheTimersCallbackTouchesOnlyItsChannel`, `TestRunOnce_UsesRunStateOnlyFromItsGoroutine`, `TestRunWatch_UsesRunStateOnlyFromItsGoroutine` |
| The run's retry cache is written only from store results, in `engine_retry_work.go`: it equals the store after every completion, a scope's end or a part of its work let out changes no row, and a resolve clears the cached row and the hold whether or not the store had a row (R-2.10.33). | `TestEngineFlow_RetryCacheMatchesStoreAfterEveryCompletion`, `TestEngineFlow_OpenScope_KeepsWhatFailedBefore`, `TestEngineFlow_ResolveWithoutStoreRow_ClearsTheCachedRow`, `TestRetryWork_IsTheOnlyEngineWriterOfRetryWork` |

## The Engine Clock Is One Capability

Every time-dependent decision in the runtime -- `Now`, delayed callbacks,
tickers, sleeps, and retry jitter -- goes through a single `SyncClock` value on
the engine. The local and remote observers the engine builds run on its real
clock (`wallClock`, which is that value unless a test replaced it through `engineHooks.clock`) for their
safety-scan ticks, retry sleeps, and write-coalesce timers. A pass's full local
scan, which runs no timer, measures its racily-clean window (R-2.2.4) on the
run's clock (`TestObserveLocal_MeasuresTheRacilyCleanWindowOnTheRunsClock`).
A poll of the watch is dated on it too (`RemoteObserverInputs.Now`): the
listing's date is compared with the dates of what sync did itself, and with
those from a clock ahead of the poll's an item missing from OneDrive would read
as not shown yet for good (`TestWatch_APollIsDatedByTheRunsClock`).
The observers stay on the real clock even when a test replaces the run's: a
timer callback's panic ends the run only on the clock that reports to the
engine's timer panics (below), and a test clock has none. Only the waits between
the scans that stand in for a watcher are on the run's clock (`ScanInstead`). A test that needs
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
starts (the watch's observers and socket.io wake source, the
worker pool, the socket.io reader) is started by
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

The Graph calls an engine is given (`engineInputs`) are the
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
the store as its pending-create and local-move-intent record, the
transfer manager it built and the run clock (`nowFunc`), all required, and every worker pool from
`syncexec.WorkerPoolInputs`; neither has a setter. Each zero value is production
behavior (`TestEngineHooks_ZeroValueIsProduction`, and a
`TestHooks_ZeroValueIsProduction` in each package). Production code passes a
hooks value through and reads its fields but never sets one (R-6.10.29). A
test that arms a crash after its engine has synced arms the crash switch its
test engine was built with. The callbacks a run reports to
(`Listeners`: debug events, activity, progress) are not test seams and stay
apart: they are part of `EngineMountConfig`, set when the engine is built, and
no setter exists, so a run's goroutines read them without a lock
(`TestNewMountEngine_ReportsToTheListenersOfItsConfig`).

Production code calls `NewMountEngine()` with:

- the authenticated session capabilities for the target mount
- `EngineMountConfig`, the sync-owned constructor input carrying the non-client
  runtime facts for that mount
- logger and perf collector

`NewMountEngine()` is the only exported engine constructor. Config-shaped
inputs such as `ResolvedDrive` are compiled into `EngineMountConfig` above the
engine boundary; there is no extra exported builder layer above
`EngineMountConfig`. `engineInputs` holds that configuration as it is, beside the
clients, the logger, the perf collector and the test seams; the engine's own tests build one
with other clients.

For mount-root runtimes, the engine also carries the configured
`remoteRootItemID`. That root item defines the remote boundary for scoped
observation, decisions, and execution. They consume that
engine-owned root context directly; a step does not carry a
target root of its own. Mount-root delta capability is
resolved in config and passed into the engine as construction input; the
engine does not reopen catalog state just to decide whether a mount root
should try folder delta. Separately configured shared folders and managed
shortcut child mounts both use this mount-root engine path when their remote
root is below the backing drive root.

Permission handling is intentionally split three ways:

- probe/evidence (`permission_probe_*.go`, `permission_evidence.go`) gathers
  filesystem or Graph facts only
- runtime classification (`engine_result_classify.go`) owns the condition
  family and ordinary retry/scope class for the finished step
- direct engine runtime permission handlers (`engine_runtime_permissions.go`
  and `engine_runtime_lifecycle.go`) gather probe evidence when needed,
  persist exact retry work, hold work under a scope, activate or release timed
  write scopes, and emit engine-owned logs without an intermediate policy DTO

Ordinary steps and trials go through the same engine-owned permission-evidence
handlers (`maybeHandlePermissionFailure`). The probe still returns facts only;
the engine decides directly whether to persist delayed retry work, activate a
timed scope and hold the work under it, or fall back to generic result
handling.

The remote permission probe walks boundaries directly from the engine-owned
`driveID` and `remoteRootItemID`. There is no separate remote-root carrier object;
the root item ID is the only special case, and all ancestor walking uses the
same boundary-path helpers the probe already owns.

Permission timing follows the engine-owned runtime decision, not the probe:

- file-scoped permission failures persist delayed `retry_work` and are tried
  again at its time
- boundary-scoped permission failures activate the timed write scope they own
  and wait for it; they have no retry time of their own
- a failure under a boundary that is active already waits for that scope
- unmatched permission evidence falls back to the generic classified result
  path, for a trial too

What an open scope blocks is worked out, not stored: `Scheduler.BlockingScope`
answers it for a step from the open scopes. OneDrive can answer 429 and 503 at
once, each with its own `Retry-After`, and a step that several scopes block waits
for the one whose time is the last to come, whatever their ranks
(`findBlockingScope`). So a due trial, or a step that an open scope lets out, does not go
out while another scope that blocks it has its time to come, and a one-shot sync
sleeps until the last of them
(`TestEngineFlow_NothingGoesOutBeforeTheLatestTimeOneDriveGave`,
`TestFindBlockingScope_TheLastTimeToComeWins`). The time an open scope goes on at if
it stalls is none OneDrive gave and holds back no other scope's trial. What waits for a scope is the
steps held under it and its trial (`syncsched/waiting.go`), and work that waits
did not fail: it has no attempt and no retry time for it. After every
completion, plan and timer, before anything new goes to a worker,
`saveScopes` ends the scopes that have no time to come (it has passed, or a trial
of theirs succeeded) and that nothing waits for, and writes the others with what changed of the work that waits for them, in one
transaction; a write that fails ends the run
(`TestEngineFlow_WhateverHoldsAStepUnderAScope_TheStoreSaysItWaits`,
`TestTakeUpReady_FailsClosedWhenWhatWaitsCannotBeSaved`).

- scope detection runs before a failure is persisted, so the failure that
  activates a scope (a 429, a 503 with Retry-After, or the failure that
  crosses the service window) waits for that scope as its first trial
  candidate. `closeScope` opens or renews the scope, takes back the admitted
  work it blocks and arms its trial. It has two callers, each for ordinary
  steps and trials alike: a failure that is evidence of the scope
  (`applyFailure`), and a permission write boundary a probe found
  (`maybeHandlePermissionFailure`)
  (`TestEngineFlow_ProcessNormalDecision_ServiceRetryAfterBlocksTheTriggeringWork`,
  `TestEngineFlow_ProcessNormalDecision_ServiceWindowBlocksTheCrossingWork`)
- a trial's result takes the path of any other step's (`applyCompletion`),
  with two things added: a failure that is evidence of the trial's own scope
  closes it again by itself, without the count of files detection asks for, and
  a result that says nothing about the scope re-arms it while something waits
  for it (`rearmAfterTrial`). A trial waits for its scope until it has an answer
  (`Scheduler.EndWait`), so one that a stop cuts short is still there for the
  next run (`TestEngineFlow_ProcessTrialDecision_ShutdownCompletesWithoutTerminating`). A scope that was closed again
  since the trial left, which its `Generation` tells, keeps its deadline. A
  failure that activates another scope moves the trial's work there
  (`TestEngineFlow_ProcessTrialDecision_ServiceRetryAfterMovesTheTrialsOnlyWork`)
- a trial that a higher-priority scope blocks too is held under that one, and
  the scope it left ends when nothing else waits for it and its time has passed
  (`TestEngineFlow_AdmitReady_RehomedWorkDoesNotStrandItsOldScope`)

## Run State Is Split By Authority

`engineFlow`'s mutable state lives in two owners, each answering one
question about a run:

- `syncsched.Scheduler` -- the run's scheduling state behind one API: the
  steps it was handed, which are queued and
  running, the pace of each drive, the work held for a retry or a block scope
  and the order it releases in, what waits for a scope, the active shared blockers and the windows
  that detect new ones. It is pure decisions and bookkeeping: no store, no timers, no
  channels, no goroutines, no locks; of the executor it takes only the step and
  its completion (ADR 0015). The
  loop applies the effects: every store write, every timer, the dispatch
  channel. `Install` starts every per-plan structure over
  (`TestScheduler_InstallReplacesEveryPerPlanStructure`); the windows, the
  pace of each drive and the step ID counter outlive a plan, and a watch's start resets the graph and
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
(`TestRetryWork_IsTheOnlyEngineWriterOfRetryWork`). A failure's step is
held until the time in the row the store returned for it.

One goroutine, the one running `RunOnce` or `RunWatch`, owns all of them, and
none has a lock -- the scheduler's scopes and the loop's timer included -- so
the race detector reports the first access from a second
goroutine (R-6.3.4). Each carries an `ownerCheck` hook, nil in
production; a test sets `engineHooks.ownerCheckFactory`, which `beginRun` calls on
the run's goroutine, and the run's scheduler and timer carry the check it
returns, which counts a call from another
goroutine. The
engine's housekeeping streak flags (owned by its
`housekeeper`) and its run counter are plain fields for the same reason; the release streak flags stay atomic
because the orchestrator's final-drain acknowledgement writes them too, and
the `protectedRootSet` keeps its mutex for the goroutines its comment names.
Since each owner is a type of its own, the compiler shows which one a method
touches: that a decision is about scheduling, or about retry timing, is visible
in the code.

What only reads and writes scheduling state is the scheduler's: holding a
step takes it out of the running set and into the held work, and the due
trials are read against the active scopes, inside one type. What also
touches the store, a timer or the dispatch channel stays on `engineFlow`,
which calls the scheduler for the decision and applies the effect.

## The Loop's State Is Grouped And Qualified

`engineFlow` holds what the loop alone changes in three named fields: `loop`
(phase, pending replan, what the last look left open), `resources` (observer
streams, the goroutines a watch starts beside its loop), and
`wake` (the one timer: What The Loop Waits For, below). They are not embedded,
so each method's reach is visible at its call sites. A one-shot sync has the same three; it starts no observers, so its
`resources` stay empty.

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

The flow holds no pointer to the whole `Engine`
(`TestRuntimeArchitecture_NoRunStateHoldsTheEngine`).
`flowInputs` names each collaborator a run consults: the
executor configuration, the permission handler and the housekeeper, which
only the loop uses, and on the `observation` the off-loop goroutines hold, the
engine's `protectedRootSet`, a `remoteSource` (the Graph clients one by one,
the mount root and the conversion of what a shared folder lists), a `localSource` (the sync tree, the folder identity,
the local observer builder and the one commit of a full local scan) and
`shortcutRoots`, the owner of the shortcut roots' rows, their folders and
child-work publication. The activity feed and the engine's real clock (whose
timer panics end a run) arrive with `runtimeDeps`. Start-up is the engine's:
`Engine.runStartup` proves the drive identity and settles the account's
sign-in requirement itself, and hands the flow only the scope normalization
and the synced-state load in between.

`remoteSource`, `localSource` and `shortcutRoots` are built from the engine's
fields when a run starts, so a test that sets a field before the run sees it
in the run. The multisync orchestrator's ack handle takes a fresh
`shortcutRoots` per acknowledgement, on its own goroutine; that is why the
type touches only the store, the protected-root set (which guards itself), the
sync tree and values fixed at construction. The loop and the acknowledgements
change the record of the shared folders at the same time, so every change of it is
planned under the lock that writes it (`syncstore.changeShortcutRoots`), and a
reconciliation, whose requests to OneDrive and work on disk cannot sit under a
lock, stores each root's outcome by itself and only over the record it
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

## One Loop

A one-shot sync, a watch's start and a running watch are one loop
(`runLoop`): one outbox, one worker pool, one way a completion is taken,
one stop and one drain. What differs is when it ends. `runPasses`
(`engine_passes.go`) is a one-shot sync and a watch's first sync alike: it
makes a pass over both sides, runs the loop until the plan has settled, and
makes another while `whatNext` says that one made now would help. A one-shot
sync then ends, after it waited out a pause that ends soon; a watch starts its
observers and runs the loop until it is stopped.

Each pass:

1. shared startup prep and durable startup checks (first pass only)
2. observe and commit current remote and local truth once, OneDrive first
3. read a look from the store, ask OneDrive directly about what the look needs,
   and decide what each item should be (Carrying Out A Decision, below)
4. reconcile durable retry/blocker state to the plan of that decision
5. run its steps; the end of each frees the steps that waited for it
6. each step is recorded as it ends

There is no mid-pass mailbox for user intent. New external DB writes during a
one-shot run are durable state for a later run.

The loop, not its caller, owns these rules:

- a plan has settled when nothing is queued or running and no held work is due.
  Work held for a time still ahead does not keep it: a one-shot sync leaves it
  to the next one, and a watch waits for its time;
- what is due is done before the loop waits for anything;
- finished steps are taken in before more are handed out;
- the run's own context ends with the caller's or with the run's first failure
  (`endAfter`). Either starts the drain: what is queued stays for the next
  sync, nothing held is released, and the loop ends when every worker has
  left and what they finished is recorded, on the run's store context
  (Detached store writes). A failure is then what the run returns;
- when work is queued, none of it may start and nothing runs that could change
  that, the run fails ("dispatch stalled") instead of waiting forever
  (`TestRunLoop_WorkThatNothingCanLetBeginEndsTheRun`).

### A One-Shot Sync Runs Another Pass When One Can Help

A decision normally settles everything in one pass: moves, swaps, conflict
copies and what lies in moved folders are steps of one decision, each run as
soon as what it waits for has ended. `RunOnce`, and a watch before it starts
its observers (`TestRunWatch_ItsStartPassesUntilNothingIsLeftToDoNow`), runs
another pass (R-2.1.7), which observes both sides again, decides and runs
exactly like the first, on the same worker pool. One function without side effects says what follows a pass, for a
one-shot run and a watch alike (`passState.whatNext`, `TestWhatNext`): nothing,
another look at once, one when a pause ends, one later, a retry's own time, or
the user. Another pass runs in five cases:

- the look was not whole (`lookGaps.missed`): OneDrive did not answer about
  an item, or an item went missing in a scan that something changed under. The
  engine never guesses this from counts. No further pass runs when this one made
  no progress or failed a step: failures wait in retry backoff, and the
  summary already says that they will be retried;
- a file was gone when the scan was to hash it (`lookGaps.lost`), a new one too, which no item
  could tell of (`TestRunOnce_ANewFileThatMovesWhenItIsHashedIsLookedForAgain`);
- a step was superseded: truth changed between the look and the step
  (`TestRunOnce_ReplansASupersededMoveInTheSameRun`);
- a shared folder's place is taken by an ordinary folder that this pass moves
  away (`lookGaps.covered`), and after a while when it cannot, since the folder is
  another engine's (`lookGaps.blocked`);
- a throttle or service pause holds work and ends within ten minutes
  (`oneShotScopeWaitLimit`): a one-shot run waits it out first (`waitOutPause`,
  `TestRunOnce_WaitsOutAShortPauseBeforeTheNextPass`); a watch's loop
  does it.

It stops when the context is done, or after `oneShotMaxPasses` (4) passes, after
which the next sync finishes. Beyond that:

- a dry run is always one pass: it executes nothing, so a second pass would
  decide from the same truth;
- a further pass decides the full refresh again without the caller's
  request (the first pass did it) and never carries `ConfirmDeletes`: the
  first pass released the confirmed deletes, and any held since are judged
  by the hold again;
- each pass commits its own delta cursor and observation progress, publishes
  its own shortcut child snapshot and logs its own `sync pass starting` /
  `sync pass complete` lines; a Debug line names why another one runs.
  Post-sync housekeeping runs once, after the last pass, when any pass
  executed (see Post-Sync Housekeeping below);
- the returned `Report` covers the run (`Report.withPass`): step counts,
  `Succeeded`, `Failed` and `Errors` add up across passes, `Duration` runs from
  the first pass's start, and what is still held back (`DeferredByMode`, held
  deletes) is the last pass's, because a deferral every pass sees is a state,
  not work done again. The CLI's `Done in ...` line therefore covers every
  pass.

This is not a settle loop for delta lag (R-2.16.3): what sync did itself is in
the store as soon as it is done, and an item the listing contradicts about it is
read directly.

The current-plan pipeline is the handoff boundary between a decision and runtime
startup. Observation remains entrypoint-specific, but once an entrypoint has
produced observed current truth the engine runs the same named stage sequence:
observe current truth, read a look, build the current plan, then
reconcile runtime state by pruning/loading surviving `retry_work` /
`block_scopes`. In code, `engine_current_plan.go` owns that shared
observe/look/build/reconcile pipeline. Stale `retry_work` and the
`block_scopes` whose time has passed and that nothing waits for are pruned
there, not from timer held-release paths.

Scope startup cleanup follows the same rule: the store's prune
(`PruneBlockScopesWithoutWork`) keeps the scopes that their time or
`waiting_work` justifies. `saveScopes` applies it to the open scopes of a run.

Within that one-shot flow, current-plan construction is the same stage
sequence, which ends by deciding whether to reconcile runtime state
or to keep the dry-run build in memory without touching durable held-work state.
Dry-run engine construction uses the same state-store open, startup
normalization, and close housekeeping path as a live one-shot run. It then
looks and plans on a scratch store, a copy of the live one with the record of the
shared folders (`lookOnCopy`): what it sees and what it decides is saved there by the code
that saves them in a sync, so the two judge the same, the shortcuts of shared folders
deleted here included (`TestRunOnce_APreviewCountsTheShortcutsOfDeletedSharedFolders`), and the live
store stays as it is. Its look is that of a sync, the placement of the shared folders
included, which changes the copy and neither the disk nor OneDrive (`placementPreview`,
[sync-shortcut.md](sync-shortcut.md)), and it does not mark the sync folder as this
drive's.
Dry-run also suppresses all executor-owned local
sync-tree mutators and remote Graph content mutators; the allowed side effects
are operational setup/housekeeping and scratch artifacts, not local or
remote content mutation. Live, dry-run, watch bootstrap, and steady-state watch
replans all use that same current-plan pipeline; they differ only in how they
collected the observed state and whether the executor runs. A one-shot pass
and a watch's start do not differ at all (`runCurrentPlan`).
Every listing of OneDrive is saved in one way (`saveObservation`): what it says
of the shortcuts first, then its items, the position after them and the time of
the next full check in one transaction (`CommitObservationWindow`). A run that
ends before that reads the same window again; one that ends after it goes on
from the position, since what it has yet to decide is read from the store
(`TestRunOnce_ARunThatEndsAfterItsListingGoesOnFromIt`).
The top-level coordinators should stay at that stage level rather than
inlining store reads, durable prune/load logic, or runtime-start
bookkeeping. The same rule applies to the explicit runtime-start and
post-sync housekeeping stages: keep them next to their
stage so a reader can see the flow at a glance. Current-plan construction
should read from `engine_current_plan.go`; runtime-start/admission should read
from `engine_runtime_start.go`; and completion should
read from `engine_runtime_completion.go`, with the retry delays and the
stale tries a completion records in `engine_runtime_retry_delay.go`.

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

Once a stop has begun, late worker completions never re-enter
the normal outbox path: the drain records them and takes up nothing more.
Whether a run is stopping is whether its own context has ended
(`syncexec.RunHasEnded`), which the taking up of steps and the release of due held work
(`takeUpReady`), the permission probes, a scope trial's included, and the
persisted invariant checks read: a stopping run records what happened and starts nothing.
Its held work stays for the next sync
(`TestEngineFlow_AStoppingRunReleasesNoHeldWork`). A scope trial that
succeeded still releases its scope's next batch, the record of that success:
the batch completes as shutdown, its rows unblocked for the next sync.

Full-remote-refresh cadence is restart-safe even when a full remote refresh
returns no delta cursor. The engine still advances the persisted cadence in
`observation_state` so enumerate-only and mount-root sessions do not fall
into back-to-back expensive full refreshes.

`RootWatch` alone lists OneDrive while a watch runs. A poll that begins once the saved
deadline has passed lists everything, and the wait between two polls ends at the
deadline at the latest. The loop saves each listing before the watch begins the next:
of two listings that overlapped, the older could be saved last, and since the change
list goes on from past the newer one, OneDrive would never report the difference again. So
a poll waits out a full check that is running
(`TestRootWatch_VirtualTime_AListingWaitsUntilTheOneBeforeIsSaved`).

A full check that fails, or that OneDrive refuses (forbidden or not found), changes
nothing: the same poll then reads the change list instead, so that no change waits for a
check that keeps failing. It is made again on `retry.FullRefreshPolicy`, after 1 minute,
doubling to 1 hour, reset by the first listing of everything that is saved. The backoff
is needed because the saved deadline has passed, and only a success brings the daily one
back (`TestWatch_VirtualTime_AFullCheckThatFailsRunsAgainOnABackoffAndHoldsUpNoPoll`).

A listing that cannot be saved ends the watch, one of changes and one of everything alike,
and so does a deadline that cannot be read; multisync starts the drive again on its own
backoff, and tells the user. The new start reads what the store holds, makes
the full check that is still due, and places the shared folders. A watch that
went on would sync by an old state of OneDrive, with a store that also cannot record what
it does, and nothing would do again what follows the save (the placement of shared
folders), since the next listing finds that part already saved
(`TestHandleRemoteObservationBatch_AFullCheckThatCannotBeSavedIsFatal`,
`TestHandleRemoteObservationBatch_PrimaryWatchReconcileFailureIsFatal`).

That cadence is capability-driven, not websocket-driven:

- delta-based observation schedules the next full remote refresh 24 hours out;
  a deadline further away than that was set by a clock that has been set back
  since, and is due (`TestUntilFullRefresh_UsesTheSavedDeadline`)
- enumerate-only observation schedules it 1 hour out

Websocket wakeups are additive only. They wake delta polling sooner, but they
do not replace delta polling and they do not change the full-refresh cadence.

### A One-Shot Sync Reports What It Left

Every end of a one-shot pass that had work records what its steps came to
through one function (`recordPassCounts`). `Succeeded` and `Failed` count
tries. What the pass left is counted from the steps that are not done when it
ends (`leftSteps`), each item once: a step whose last try failed is a
failure kept for retry (`failureKeptForRetry` over the result class, the
predicate the activity feed's `WillRetry` reads too), one awaiting the user
(`failureAwaitsUser`: a step refused per item for a named condition,
recorded with that condition so `status` lists it, R-2.10.71; the predicate
that sets the activity's `ConditionKey` and `ConditionType`) or neither; every
other item with a step that a later look or retry can carry out is
`LeftForNextSync` (`TestLeftSteps_CountsEachItemOnce`). A step that failed and
then went through in the same pass is done
(`TestRunOnce_AFailureTheSamePassFinishesIsNotLeft`),
so a pass that ends at its first dispatch counts its work as every other
pass does
(`TestCarryOut_APassThatEndsAtItsFirstDispatchLeavesItsWork`,
`TestFailureKeptForRetry_TheFeedAndThePassCountAgree`,
`TestFailureAwaitsUser_TheFeedAndThePassCountAgree`). The condition is in
the decision `classifyResult` makes, so the first refusal is reported like
every retry of it; a failure the permission probes own is not counted
there, because the condition and scope the probe records are known only
after it ran, nor is a transfer OneDrive answered with other bytes than its
own facts describe (`upload_verification_failed`, `download_integrity`),
which nothing the user does clears and a retry may. The activity also says
whether the condition starts with the failure (`ConditionStarts`,
`conditionStartsWith`: the step's retry work did not hold the condition
yet, read before the failure is recorded). When the activity feed says that
the condition starts (`activitySaysConditionStarts`), sync's output says it
in `status`'s words, so the engine's "Not syncing <path>" line for it is
logged at INFO; otherwise it warns (R-2.10.71). A pass that only holds the
step until its retry row is due counts it in `LeftForNextSync`, as every
held step. `withPass` adds the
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
waited out or a pass that superseded steps (`TestRunOnce_APauseThatRefusesItsTrialAgainLeavesEachFileOnce`,
`TestRunOnce_APauseWaitedOutLeavesNothing`,
`TestRunOnce_AFailureTheNextPassNoLongerNeedsIsNotLeft`,
`TestRunOnce_AFailureALaterPassFinishesIsNotLeft`). No other code
adds those fields up (`TestReport_ProductCodeOutsideTheEngineReadsWhatARunLeftOnlyThroughItsMethods`).

Two things are in no step list and are counted beside it:

- one more in `LeftForNextSync` when the last pass's look was not whole
  or a shared folder's place was taken (`recordLeft`)
  (`TestSteps_ARunThatGotNoAnswerLeavesTheItemForTheNextSync`). Work a one-way
  mode holds back is not left (R-6.6.19,
  `TestRunOnce_UploadOnlyLeavesNothingOfTheMovesTheModeHoldsBack`)
- when the run ends, `Report.UnsyncedIssues` (`readIssuesTheRunLeft`), the observation issues
  that keep a file unsynced, read after the housekeeping from the snapshot
  `status` reads (`ReadDriveStatusSnapshot`) and counted by
  `DriveStatusSnapshot.UnsyncedIssueCount` with `status`'s own filter
  (sync-store.md, Unresolved work), and beside it `Report.InterruptedRemovals`,
  the files an interrupted removal set aside, which are not work left but
  keep a local tree from being removed
  (`TestRunOnce_ReportsTheFilesAnInterruptedRemovalSetAside`)

Retry work is not read from the store: every live pass prunes the retry rows
no step of its plan needs (`PruneRetryWorkToPlan`) and the scopes
no row is blocked under, so each row left is a step of the last pass,
already counted as failed, still open or left
(`TestRunOnce_ReportCountsUnresolvedWork`,
`TestRunOnce_RetryRowsThePlanDoesNotActOnAreGone`,
`TestRunOnce_LeavesWorkBehindAPauseLongerThanTenMinutes`). An observation
issue and a plan step never share a path in one pass: the issue blocks the
path's truth, and the decision leaves alone a path whose truth is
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

The engine's `housekeeper` (`engine_housekeeping.go`) owns this cleanup and
every step's failure streak. Leftover partial files go with the plan of the look
that met them (`removePartials`, drive-transfers.md, Cleanup). `afterSync`
removes expired upload sessions, once when a one-shot run that executed
something ends and once when a watch's bootstrap sync settles; and once when a
final drain that releases its tree ends, executed or not, it also removes every
partial left in the tree, so none keeps it
(`TestRunOnce_FinalDrainRemovesALeftoverDownloadPartialFirst`).
All of it is best effort, and an engine can run a step many times, so a
failure that stays would warn each time. Each step therefore reports a
persistent failure once per streak (R-6.6.30) through one helper,
`reportStreakOutcome`, which the release of a removed shared folder's
local copy uses too: one Warn when the streak starts, Debug on
repeats, Info once when the step works again. What a step did remove is a
separate Info with the count, failure or not:

- only partials of the client are removed: another program's
  `*.partial` is junk to sync under `ignore_junk_files` but never the
  cleanup's to delete
  (`TestPostSyncHousekeeping_KeepsOtherProgramsPartialsWithJunkFilterOn`)
- a look does not enter the folders of the shared folders, so a plan removes no
  partial of theirs. The walk before a release asks the owner of the protected
  roots about each folder, by identity (`protectedRootSet.holdsDirectory`), as the
  executor does before a write: what a removed shared folder holds of another one may
  be downloading (R-2.4.19). It runs only when the roots were refreshed for this pass
  (`housekeeper.rootRefreshFailing`;
  `TestRunOnce_AFinalDrainLeavesTheDownloadsOfASharedFolderInIt`)
- each cleanup goes on past what it cannot remove and reports every failure in
  one line, beside the count it did remove
  (`housekeeper.partialCleanupFailing`, `housekeeper.sessionCleanupFailing`). A
  partial that is gone by the time the cleanup reaches it is neither a failure
  nor counted
  (`TestPostSyncHousekeeping_WarnsOncePerStreakWhenLeftoversCannotBeRemoved`,
  `TestHousekeeper_RemovePartialsWarnsOncePerStreak`,
  `TestCleanStalePartials_ReturnsEveryPartialItCannotRemove`)
- a watch's bootstrap runs `afterSync` before the watch can make its
  first full check (`TestRunWatch_HousekeepingRunsBeforeTheFirstFullCheck`)

`Engine.Close` removes expired upload sessions too. A session it cannot
remove does not stop the close, but it is one Warn with the count removed: an
engine closes once, so there is no streak to keep quiet, and at Debug a session
file that can never be removed would go unseen. A clean run is an
Info with the count
(`TestEngineClose_ReportsStaleSessionCleanupWithTheCount`).

### Absence Must Be Confirmed

A listing of everything, the drive's or a shared folder's, replaces the stored
tree (`treeWindow.replace`). What it lacks is a question, and one place asks it:
the next look finds a remembered item OneDrive does not list, `Recognize` names
it, and `directReader` reads it by its ID.

- Only a 404, a deleted facet or, for a shared folder, ancestors that provably
  lead outside it (`liveItemLeftMount`: the walk reaches a drive root without
  passing the shared folder) is absence. An item OneDrive still has goes back
  into the tree. One in a folder that cannot be read is taken as still shared.
- Of a missing folder only the folder is read. What was in it went with it,
  unless the listing has it elsewhere.
- A read that fails decides nothing: the item stays on both sides, and every
  look asks again until there is an answer. That needs no other listing. A
  watch looks again on a backoff of its own (`lookAgain`), a one-shot
  sync on its next run.
- An item the listing lacks that nothing remembers is forgotten. There is
  nothing here to delete, and a later report brings it back.
- A shared-folder listing is rejected as incomplete when an item hangs off a
  folder the same listing did not return (`validateMountRootListingParents`).
- a complete observation that omits an active shortcut placeholder never
  drains it on that evidence alone: `confirmUnreportedShortcuts` looks
  the binding up, first in the listing of the folder it was in and then by its
  item ID, and re-adds it when it is still a live shortcut to the same
  target, marks it target-unavailable (local data kept) when either lookup fails,
  and lets it drain only when it is not in its folder and its ID answers with a
  404 or a deleted facet, or on a changed target.

### An Expired Token Is A Full Refresh

A 410 means a stretch of changes will never be reported, deletes included. So
every recovery is the full refresh above, not a token-less enumeration
that adds to the stored tree: what was deleted while the token aged out is only
missing from a listing. A drive and a shared folder are listed by one function,
`observeRoot`, from a position or, without one, whole. It says when it cannot go
on from the position, and who asked lists everything instead: a one-shot look at
once (`observeCurrentRoot`), the watch no sooner than `relistMinInterval`
(15 min) after the last time (`RootWatch`). The recovery is marked as a
full refresh, so the cadence restarts from it (R-2.15.3). In watch mode a recovery
that fails backs off like any failed poll and keeps the expired token, so
one that fails the same way every time cannot re-enumerate the drive in a hot
loop (`TestWatch_RepeatedlyFailingRecoveryBacksOff`). A
one-shot run's own poll never gives up a token on sustained 5xx; only watch mode
measures that. The next full check does (below).

The 410's inner code (`syncobserve.ResyncKindOfGone`, carried by `NewDeltaExpiredError`) decides what an item that is gone
means (`ResyncKind.Extent`):

- `resyncChangesApplyDifferences`: OneDrive's view is current, the item was
  deleted, and the local delete goes through the delete-safety hold
  like any other;
- `resyncChangesUploadDifferences`, or no recognized code: OneDrive asks for
  the items it did not return to be uploaded again. The store notes the
  remembered items the listing lacks (`lost_items`, `ExtentWholeAfterLoss`), in
  the listing's transaction. When a direct read then says that one is gone,
  `SaveAnswers` makes OneDrive a side that never had it, with all that was in it
  and that OneDrive does not show elsewhere
  (`TestRunOnce_WhatWasMovedOutOfALostFolderIsNotLost`), so what is here goes up.
  It is never a local delete. An item that the listing has and that is deleted
  later is not among them. An item stays noted until its own read answers or
  OneDrive shows it again, whatever other listings lack it
  (`TestRunOnce_WhatOneDriveLostStaysLostUntilItAnswers`,
  `TestRunOnce_WhatOneDriveLostStaysBesideAnotherOfItsName`).

A listing looks the same whether OneDrive lost an item or somebody deleted it.
Only what it says of the saved position tells the two apart, so every full
refresh gets its extent from one function, `wholeListingCovers`: the drive's, a
shared folder's change list read from its start, and the listing that stands in
for one (R-2.15.6). A refresh that began with a refused position has the answer
already. Any other asks for the first page after that position
(`RemoteObserver.AskPosition`) and does not use what is on it:

- it asks once everything is listed, so a loss while the listing was made shows,
  and before the listing is saved with the new position. Asked first, OneDrive
  would accept the position and the loss would read as deletes;
- missing means deleted only on OneDrive's word: it goes on from the position,
  or refuses it with `resyncChangesApplyDifferences`. Everything else leaves it
  open, and what is open comes back: a file that somebody deleted and that
  returns is a nuisance, one lost on both sides is not to be repaired. That is
  any other 410, a position refused twice, one that is no link, one whose pages
  lead back (R-2.15.2), and a server error without a `Retry-After` that outlasts the page's retries:
  OneDrive has just listed everything, so it is the position it fails on;
- without an answer (no connection, throttled, a server error that names a
  `Retry-After`, signed out, no access) the refresh fails
  (`TestFullCheck_AWaitOneDriveAsksForBringsBackNoDelete`). A watch runs it again after its backoff, a one-shot run ends
  with the error, and nothing is saved;
- a drive that was synced and has no saved position (its record of shared folders
  was missing or damaged, `KeepSharedFolders`) has nobody's word, so what is
  missing comes back. A shared folder may never have had a position, since
  OneDrive may offer no change list for it: there it was deleted.

What came back does so once: the refresh saves a new position, and while OneDrive
takes none, what was sent again is in the next listing
(`TestFullCheck_WhatCameBackStaysDeletedTheSecondTime`).

What is assumed of OneDrive here is in
[graph-api-quirks.md](../reference/graph-api-quirks.md) ("An Expired Position").

| Behavior | Evidence |
| --- | --- |
| An expired delta token (410) recovers through the full refresh in one-shot and watch runs, and the resync flavor decides what an item that is gone means: apply-differences deletes it here, upload-differences or an unknown flavor uploads it again (R-2.15.3). What a shared folder's expiry says holds too when its folders have to be listed instead. | `TestRunOnce_DeltaExpiredRecoverySynthesizesMissedDeletes`, `TestRunOnce_DeltaExpiredUploadDifferencesKeepsAndReuploadsLocal`, `TestWatch_DeltaExpiredRecoversThroughTheFullRefresh`, `TestSaveAnswers_WhatOneDriveLostGoesUpAgain`, `TestNewDeltaExpiredError_ParsesTheResyncFlavor`, `TestRunOnce_ASharedFoldersExpiryDecidesWhatIsMissing` |
| A full refresh that is the first to meet a loss on OneDrive puts back what was lost, below and above the large-delete hold; deletes made on OneDrive are carried out here when it accepts the position or says that they are deletes; what an unusable or missing position leaves open comes back; without an answer nothing is done (R-2.15.6). | `TestFullCheck_OnlyOneDriveTellsALossFromADelete`, `TestFullCheck_WhatAnUnusablePositionLeavesOpenComesBack`, `TestFullCheck_WithoutASavedPosition`, `TestFullCheck_WithoutAnAnswerAboutThePositionNothingIsGone`, `TestFullCheck_AsksAboutThePositionOnce` |
| A full refresh never treats an enumerated item as gone, only a live 404, deleted or moved-out answer is absence, a lookup that failed is made again by the next look, a listing with an unlisted parent is incomplete, and an omitted shortcut drains only on a confirmed removal. | `TestFullRefresh_ItemTheConverterSkipsIsNotSynthesizedAsDelete`, `TestDirectReader_OnlyProofOfAbsenceSaysThatASharedItemIsGone`, `TestFullRefresh_AnItemNobodyCouldAskAboutIsAskedAboutInTheNextPass`, `TestValidateMountRootListingParents_ChildUnderUnlistedFolderAbortsListing`, `TestApplyShortcutRootCompleteOmission_ConfirmedLiveBindingStaysActive`, `TestFullRefresh_AnItemTheListingOmitsIsNotDeleted` |

When a listing brings `observation_state.next_full_remote_refresh_at` forward, as
when a mount root falls back to enumeration, the running watch follows: it reads
the deadline before each wait and each poll
(`TestHandleRemoteObservationBatch_MountRootEnumerateClampBringsTheNextFullCheckForwardAtOnce`).

"Degraded" means exactly "running without delta." The main
drive-root watch path remains delta-based. Mount-root watch chooses its
mode from the config-resolved capability surface:

- business/sharepoint mount roots skip folder delta and use recursive
  enumeration
- personal mount roots try folder delta first and retry it on later passes
  after any temporary enumerate fallback

## Carrying Out A Decision

`engine_step_work.go` turns what the store holds into a decision of
`syncdecide` ([sync-decision.md](sync-decision.md)) and runs its steps, in a
one-shot pass, a dry run's scratch store and every watch replan alike.

- **A look** (`readItemLook`). Observation runs as always. The store gives the
  part of the drive that changed, `Recognize` names the items it needs OneDrive
  to answer about directly, and those are read one by one until nothing is
  open. A look with a folder that stands in front of the synced one
  (`Seen.OutOfSight`, sync-decision.md) is read again with those folders left alone, until
  none is new, and `saveOutOfSight` makes them what `status` says. What a read by name finds is the answer about that item's ID too, so an
  item has one answer in a look and is not asked for twice
  (`TestSteps_WhatWasFoundByNameIsNotAskedForByID`). `remoteBegan` is when the
  last listing in the store began, a watch's
  polls included. When OneDrive does not answer, those items and what else was asked are
  left alone for this pass, and the next look asks again.
- **The plan** (`forecastPlan`). The report, the dry run and the retry records
  need to know what will run, so the decision is played through as if every step
  succeeded, and then carried out. `OpenWork` keeps its own copy of what a step
  changes, so a decision can be opened as often as there is a use for it: for the
  forecast, for what a one-way run leaves, and for the run
  (`TestOpenWork_LeavesTheDecisionAsItIs`). A pass recognizes and decides once. The plan counts the steps (`stepPlan.Count`)
  and lists only those of a dry run, and otherwise those with a retry in the
  store: a first sync has one for every file of the
  drive. The steps that run come from the decision itself. A transfer that runs on
  from the plan before is played through first and is one of the plan's steps, as
  itself and with its file where a folder above it has moved to, so what the plan
  still needs has one answer. The retry records, the upload sessions and the partials
  that stay all follow from it
  (`TestRunWatch_ARunningUploadKeepsItsSessionWhenItsFolderIsRenamedThere`,
  `TestRunWatch_CleaningLeavesARunningDownloadItsPartial`).
- **Steps** (`stepWork`). `take` turns the steps that can run into scheduler
  steps, `mayRun` keeps back one whose item has a running step or whose path
  a running folder move or delete changes (`syncdecide.Work.Collide`), and `done` gives the result back.
  Each step's paths are worked out as it is dispatched, since a folder above it
  may have moved. Whether it still applies is the operation's own check, right
  before its side effect (sync-execution.md, Executor Live Preconditions). At most
  a thousand steps are with the scheduler at a time (`syncdecide.Work.Ready`),
  folders before what goes into them; each that ends makes room for the next. A
  step that ends without its result frees nothing: what waited for it stays for
  the next look.
- **Another look** (`lookAgain`). When OneDrive did not answer about every
  item, or does not show yet one that sync has just written, or the scan here cannot say
  what became of an item (`Seen.Lacks`), or when
  another engine's folder stands at an item's name here (`lookGaps.blocked`), a
  watch looks again by itself after a growing delay, since no event need come,
  and a one-shot run reports work left for the next sync.
- **Release** (`releaseRun`). A shared folder's last sync gets no item new to
  its tree (`newToTree`), and takes and puts back an item's whole record
  (`TakeItem`, `PutItem`).

A step names a place in a folder its side no longer has by the path the other
side has the folder at.

## Watch Mode

`RunWatch()` is the long-lived runtime. It owns:

- observer startup and shutdown
- when to plan for what changed
- snapshot refresh and decisions
- step admission and dispatch
- step completion drain
- whatever only the passing of time ends, on one timer (What The Loop Waits
  For, below)
- periodic maintenance ticks

Its stop is the loop's (One Loop, above).

### What The Loop Waits For

Three things wait for a time and nothing else: held work (a retry or a scope's
trial), a plan for what changed, and another look. Each owner keeps only when that is. Before a step blocks, the
loop asks `nextWait` for the soonest: when its time has come the step does it, and
otherwise sets the one timer to it (`doOrWait`, `setWake`). So no code that
changes such a time has to think of a timer, and the drain stops one. Stopping a timer
does not wait for a callback that has begun, so the callback only signals the loop, and
the loop, which owns the debug events, says that it woke (`woken`,
`TestRunWatch_ATimerThatFiresAsTheWatchStopsTouchesNoEngine`).

What is due but cannot be done yet is not counted, or the loop would come back
to it at once and without end: held work and what changed while a new plan is coming,
which sees both.
The event that ends each of these wakes the loop
(`TestLoop_NextWaitIsTheSoonestThingThatCanBeDone`,
`TestLoop_SetWakeKeepsOneTimer`,
`TestLoop_VirtualTime_EverythingIsDoneAtItsTime`,
`TestLoop_VirtualTime_DueWorkThatMustWaitDoesNotKeepTheLoopBusy`). The
maintenance tick and the progress line of a pass are tickers: they are not work
that waits.

`RunWatch` starts with the same shared startup boundary one-shot uses.
That startup boundary owns persisted-scope normalization, account-auth
normalization, and the single startup synced-state load. `bootstrapSync`, which
is `runPasses`, consumes that startup synced state; it is not allowed to lazily
reload or recreate startup state, though each further pass loads the state the
one before left. The loop takes note of changes once
the start has settled (`startReplans`): until then the passes themselves look
again.

The watch loop is the single owner of mutable scheduling/runtime state:
its phase, outbox, dispatch admission, held-work timing,
and drain behavior. Remote observation commits now
follow the same single-owner rule:
the watch of OneDrive emits one loop-applied
`RemoteObservationBatch` value, and the loop itself owns projected remote
observation commits, cursor commits, observation-finding reconciliation, dirty
marking, and when the next full check is due.
Observer lifecycle follows that same runtime-owned model. `startObservers`
populates the run's observer error stream, local-observation stream,
remote-batch stream, and active-observer
count directly. `runPipeline` keeps only loop inputs that are not already
runtime-owned: the synced state, replan-ready debounce output, worker completions,
maintenance ticks, worker pool, and cleanup.
That owner boundary stays concrete in code too: `runLoop` is the shared
outer owner for bootstrap, steady-state, and drain; `runLiveStep`
is the one gated non-draining `select`; and `runDrainStep` remains the only
distinct shutdown shell instead of routing bootstrap, idle, and outbox cases
through overlapping wrappers.
After bootstrap succeeds, `RunWatch` enters observer-backed running through a
named runtime phase boundary before starting observers. Bootstrap may use loop
termination to mean "bootstrap quiesced"; the observer-backed loop may only
terminate through drain completion. A step that fails drains too (`endAfter`):
it cancels the watch's own context, so the workers and observers stop as for a
cancel, the results of the steps that ran are recorded, and the watch then
returns the failure
(`TestRun_AResultThatEndsTheRunLosesNoOtherResult`,
`TestEndAfter_EveryFailedStepDrains`,
`TestRunLoopSteps_ReturnsTheFailureThatEndedTheRun`). Only a failure of the
drain itself ends the loop at once. Starting observers
while draining or while another observer set is still active is an engine
invariant violation and fails before new goroutines are admitted. Every step
of the observer start that can fail (the local hash cache and the mount
boundaries read from the store) runs before the first observer starts, so a
start that fails leaves nothing running.
The goroutines the watch starts beside its loop that can write the store or
the engine's state -- the remote and local observers and the socket.io wake
source -- are owned by one `watchGoroutines` value:
each runs under a context of its own, and the pipeline's cleanup cancels them
and waits for each before `RunWatch` returns (R-6.3.4). The wait, and the
drain's wait for the observers' exits once every
completion is in, share one bound on the engine clock,
`watchGoroutineStopTimeout` (5 s): when it passes, one Warn names the kinds
still running and the watch returns (R-6.3.9). An observer's exit debug
event is sent by the tracker once the goroutine's function has returned
(`watchGoroutine.returned`, which the Warn reads, so a goroutine whose exit
was reported is never named), and the goroutine is done
(`watchGoroutine.done`, which stop waits for) only once that report is over:
a watch never returns while a goroutine it counted stopped is still running
(`TestRunWatchGoroutine_ReportsItsExitBetweenReturnedAndDone`). Were it done
before the report, the watch could return while the report still reads the
debug hook, which a test may reset once the watch is back. The bound plus the drain's one
detached store write (`OutcomeCommitTimeout`, 30 s) stays under the multisync
runner stop bound (45 s), so the engine names its own slow goroutine first.
Cancellation wins over non-draining intake, a plan that is due included. The watch
loop must enter drain and emit `shutdown_started` before it accepts any
closed-input shortcut as terminal, otherwise its timer can outlive the
observable shutdown boundary.
Engine debug events expose those lifecycle points for tests and diagnostics
only; they do not own or redirect control flow. The run hands its
sink (`runtimeDeps.emit`) to the watch observers it starts, which report the
inputs they drop by decision into the same stream (sync-observation.md); the
stream's shared vocabulary (the event, its type, the observers' kinds and the
remote observer's name) is therefore in the domain family
(`domain_debug_events.go`), while `engine_debug_events.go` keeps the sink,
the engine's own event kinds and the local observer's name, unexported since
only the engine and its tests name them.
Watch replan debug events include timestamped pending-replan, old-outbox
retirement, waiting-for-running-steps, local-refresh and new-plan stages. Each
event carries outbox, running, and idle worker counts so production/debug traces
can distinguish workers waiting on legitimate replanning from coordinator stalls.
The timer's callback signals through a stable
runtime-owned channel for the lifetime of the watch session. The watch loop
disables select cases by phase instead of mutating those channel pointers
mid-shutdown, so asynchronous senders never race the single-owner runtime over
which signal channel is authoritative.

The full scan a replan runs is local truth. An event of the local watch only
tells the watch loop when something changed; a safety scan is sent to the loop, which
applies it to `local_state` before it takes note of a change. Remote
delta batches, full checks among them, similarly arrive as loop-applied
durable observation batches. Websocket wakes only have the next poll come sooner. Once
a plan is due, watch mode refreshes local truth as a recovery/full-snapshot
step, reads a look from the store, decides, reconciles durable retry/blocker
state, and then admits runnable steps. There
is one watch replan entry for that work: refresh local truth, build the
current plan from the committed state, reconcile runtime state, then append the
batch through the watch-owned batch helpers.

What changed is noted by two instants on the loop, of the first and of the last change
that no plan has seen (`unplannedChanges`, `engine_watch_changes.go`). A plan is due one
quiet time (5 seconds, unless configured) after the last, and at the latest 30 seconds,
or six quiet times, after the first (R-2.8.20): without that bound a log written every two
seconds would put off every plan, and with it each change on OneDrive that a poll has
saved. The local observer's goroutine and timers say so on a channel that holds one instant: the
first the loop has not taken stands for those after it. A plan sees all that
was noted before it began, so taking up the plan clears both
(`TestUnplannedChanges_AreDueOnceItIsQuietAndAtTheLatestInTime`,
`TestLoop_ALocalChangeIsNotedByTheLoop`).

Every plan begins with a full scan, so what changes all the time must not have one scan
follow the other: after a plan's scan the next plan waits at least as long as that scan
took (`scanned`, R-2.8.23). There is no difference between a change here and one on
OneDrive, nor between a change and an event that stands for none, such as a program that
writes the same bytes again. Where a scan takes less than the quiet time no change notices
it. Where it takes a minute, plans scan for half of the time at the most, and a change is
synced after the scan that runs, the wait and the next scan. The wait ends after five
minutes, the interval of the safety scans, so one scan that hashed a huge new file holds
back nothing for longer
(`TestUnplannedChanges_WaitAsLongAsTheLastScanTook`,
`TestWatch_VirtualTime_SlowScansDoNotFollowEachOther`,
`TestWatch_VirtualTime_ASingleSaveIsUploadedOnceItIsQuiet`).

A file create whose answer was lost may have landed on OneDrive without a
listing showing it yet, so its note stays until a listing that began after the
attempt ended lacks the item ([sync-store.md](sync-store.md), Files begun on
OneDrive). A watch replan observes the local tree only, so the watch
says when its last listing began (`noteListing`, `remoteBegan`): every batch of
the watch of the synced root carries the time its poll began (`PollStartedAt`,
read from the run's clock before the first page is asked for), one that returned
no items too ([sync-observation.md](sync-observation.md)). A poll counts only when no create
was under way at its start and it began after the last failed one ended
(`watchCreateAttempts`, `notePoll`), which the loop goroutine keeps in memory.
The next look then drops a note whose file is gone here, and an empty file that
did land is deleted, or filled when its file is still here
(`TestLoop_ReplanKeepsAFreshCreateIntentForTheBatchThatShowsItsFile`,
`TestWatch_FreshIntentOfAGoneFileIsDroppedAfterTheNextRemotePoll`,
`TestWatch_PollThatMayHaveMissedTheCreateKeepsTheIntent`,
`TestWatch_PollKeepsTheIntentOfAFileThatIsStillThere`,
`TestWatch_MountRootPollDropsTheFreshIntentOfAGoneFile`).

No look is made while a side is being changed, and no side is changed during a
look. A running step counts as changing its side, except while it only moves the
bytes of a file: a download until its file is ready to take its name, an upload
while it hashes the file and from the created item until its last byte. The
workers say so to the run's `syncexec.ChangeGate`, and the watch makes a plan once
nothing is queued and every running step is out there, so a file saved during a
long transfer syncs at once
(`TestRunWatch_AChangeMadeDuringALongTransferSyncsAtOnce`). What such a look meets
of a transfer is what a kill would have left: a step written down and, for a new
file on OneDrive, its empty item. The decision has no rule of its own for it.

The new plan takes the running transfers over (`resumeRunning`). One whose content
is still what belongs on that side goes on (`syncdecide.Work.Resume`), also when
the file has another name by now: the step after it moves what arrived. Any other
is ended (`ChangeGate.Drop`): the file has other content now, or is gone, or the
folder a new one goes into is, whichever try of the transfer runs
(`TestRunWatch_ATransferTriedAgainIsEndedWhenItIsNoLongerWanted`). It may
have an item on OneDrive or a partial here that it cleans up as it ends, so that
plan is dropped before anything of it is saved, and the look is made again after
the end (`errTransfersEnding`,
`TestRunWatch_WhatIsBeingTransferredChangesMeanwhile`). The transfers a new
plan took over leave it its room, since OneDrive has answered them
(`TestScheduler_WhatRunsOnLeavesTheNewPlanItsRoom`). When one that was
taken over fails, its step ends and the watch plans again: the step is one of an
earlier look, and the next try is what a new plan has for the item, at the time that
the record of the failure or its block scope gives
(`TestEngineFlow_AFailedStepOfAnEarlierPlanAsksForANewOne`).

A transfer still holds up what needs its folders or its name, and a worker: no
transfer is ended to make room for another step. A one-shot sync, the first passes
of a watch and the placing of the shared folders after a plan's steps wait for every
running step (`canPrepareNow`). The placing in a look does not: it asks the decision
which names the running transfers use ([sync-shortcut.md](sync-shortcut.md)).

The start's passes and a one-shot sync's use that same outer owner. The only
semantics of their own that remain are that the loop ends when the plan has
settled, the line that names what they wait for every 30 seconds, and the
fact that a watch's observers do not start until its start has settled.

Watch runtime replacement is linear: one current runtime graph at a time.
A due plan while work is still queued or a side is being changed sets a pending replan
flag instead of appending a second graph into the current runtime, and an idle
loop does the same: the plan is made at the head of the first step that finds
nothing queued and no side being changed (`runPendingWatchReplan`), the one place that makes
it. Setting the flag retires not-yet-dispatched old outbox steps as superseded runtime work:
the engine removes them from queued state, does not mark them successful,
takes up no step that waited for them, and does not create ordinary retry rows for them. A
plan that is due is asked for before the watch loop takes a finished step or enables
old-outbox dispatch for that step, so it wins over
handing more old work to idle workers, and steps that keep finishing do not put it
off (`TestLoop_ADuePlanComesBeforeFinishedSteps`). That pressure exists only when committed
truth changed: a safety or recovery scan whose snapshot changes no
`local_state` row and whose findings change nothing persisted is no
change, so the admitted plan keeps dispatching (R-2.8.21). Only a plan that is
owed, because its own scan could not look, is made after such a scan. During a backlog a scan
finds again every change the plan already covers; treating that as a change would
retire every plan at every
safety scan, and where a replan takes longer than the safety interval nothing
would ever be dispatched.
Already-running or already-submitted worker steps are not automatically
invalidated by the old plan becoming replaceable; they continue through normal
completion and executor-side precondition policy. Steps such a completion frees
while a pending replan exists are retired too, instead of appended to the old
outbox. Once the steps that change a side have ended, the
loop rebuilds from current committed truth plus durable `retry_work` /
`block_scopes`. If local observation fails before that replacement runtime is
installed, the retired work stays retired and the same replan
is asked for again, a quiet time later, instead of being dropped. The same
goes for the plan of an idle runtime.

Watch replans on observed changes, but no event need come for what a look
missed, nor for the move that frees a shared folder's place. The loop keeps
what the installed plan's look left open (`loopState.look`) and asks
`whatNext` what follows (`lookAgain`: when a plan is installed, after each
completion, and when the start's passes end, with or without work,
`TestRunWatch_LooksAgainAfterAnUnansweredFirstLookWithNothingToDo`). Once the plan's
steps have settled (empty outbox, nothing running) it looks again at once when
the plan made progress and failed nothing, since the end of that work may be
what the look lacked, or when a place was taken or a file was gone or another one
when it was hashed (R-2.1.7). Otherwise, and while steps still run, the next look comes after a delay (`keepLookWait`). The delay
grows when the look it asked for lacks the same again. A plan made because
something else changed neither postpones that look nor lengthens the delay, and
an item missed for the first time starts it anew
(`TestSteps_AWatchLooksAgainAtWhatOneDriveDidNotAnswer`). What
failed or is held has a time of its own. Consecutive self-scheduled replans are
bounded by the same `oneShotMaxPasses`; a replan from an observed change
starts a new streak.

The run records perf counters at the same single-owner boundaries:
worker completions count steps a live check superseded, pending replan
retirement counts old steps retired from the outbox or a batch without success
semantics, and watch replan records worker-idle duration for waiting on
old running steps, local refresh, the decision, and runtime installation. These
counters are aggregates only and do not include paths, item IDs, drive IDs, or
account details.

Retry/trial decides nothing about items. Timer-driven follow-up only
re-releases exact held steps that are already part of the current runtime.
The engine holds exact work in memory, keyed by exact
`syncdecide.Task` and grouped by `ScopeKey` for blocked scopes. Timer ticks do
not rebuild subset plans and do not revalidate stale rows. Stale-row cleanup belongs only to normal
current-plan build/runtime-state reconcile. What waits for what is the
decision's (`syncdecide.Work`); the engine owns quiescence.

Released held work re-enters the batch of ready steps like any other work before a
worker gets it. The completion of a step stays inside the engine boundary: a success
marks the step finished, counts it, clears its exact retry state, optionally
feeds scope-success detection, and gives the step's result to the decision,
which frees the steps that waited for it.

Runtime completion handling follows the same boundary shape everywhere:
classify the finished exact step, apply the resulting durable/runtime
mutation, then take up the steps that can run now and the due
held work. It does not mix that decision with worker-queue ownership.
In code, the top-level effectful boundary is `applyRuntimeCompletionStage`,
while `takeUpReadyStage` owns the taking up. If a step
completion is classified as `superseded`, that boundary ends the exact step
without incrementing success or failure counts,
counts one more try in vain in the step's `retry_work` row (`recordStaleTry`),
avoids blocker mutation, and asks for a plan so replacement work is produced
only by a later plan from current truth. That row is the only place that counts, so
a precondition that can never hold makes the step wait, and `status` lists it,
instead of stalling it silently.

A worker proves a step against the live file and item right before its side
effect (sync-execution.md, Executor Live Preconditions); admission asks nothing
about truth.

Watch replan failure policy is also explicit. Pre-authority local observation
failure is recoverable and reports that no replacement runtime was applied; the
loop asks for the same replan again rather than restoring retired work or
dropping the trigger. It is put off for one quiet time and then twice as long
each time, up to five minutes, the interval of the safety scans
(`couldNotLook`), and is warned about when that starts. The watch's next scan
that sees the folder makes it due, though it finds nothing new (`couldLook`):
the retired steps, and what a poll of OneDrive saved meanwhile, have no other
plan (`TestWatch_VirtualTime_AChangeOnOneDriveGoesOnOnceTheSyncFolderCanBeRead`).
The steps are not kept until the scan has succeeded: a change that asked for the
plan would wait all the same, and they would run against a folder that cannot be
read. A sync folder that is gone, or is another one (`ErrSyncRootGone`),
ends the run (`TestLoop_VirtualTime_APlanThatCannotLookIsMadeLater`,
`TestLoop_APlanForASyncFolderThatIsGoneEndsTheRun`). Once the engine starts
depending on authoritative current-truth writes
or runtime state, failure is fatal to the current watch session: remote
observation apply, observation findings reconciliation, local snapshot commit,
current-plan build from committed truth, and runtime startup/admission all fail
closed. Shutdown cancellation is the
one exception: if context cancellation lands during that watch replan
handoff, the loop clears the best-effort sync-status batch and exits cleanly
into shutdown instead of surfacing a fatal watch error. Any other failure that
lands during a stop is still what the watch returns.

Once shutdown drain has sealed new admission, a late step completion is the
result of work that already happened, and the drain records it as a live run
does, on the run's store context (`recordCompletion`; Detached store writes). That
ends one `OutcomeCommitTimeout` after the cancel, whatever the number of completions
and whatever the run's goroutine was waiting for when the cancel landed.
A record that fails for another reason is logged; the loop keeps draining the
already-owned completion sources and returns clean shutdown rather than
converting cancellation timing into a fatal error. A record the bound
cuts short, because the store did not answer within it or because its
completion reached the drain after it, is counted: when the drain ends the
count is said once ("The stop's time ran out before N results were
recorded"), and the engine's run ends with that store failure, which
`isWatchShutdownError` never reads as a clean stop. A one-shot `sync` then
fails as for a store failure; `sync --watch`, whose orchestrator drops the
error of a runner it stopped, says the loss in that one warning and stops as
asked. That shutdown-completion
boundary lives in `engine_runtime_shutdown.go` (`TestOneShotEngineLoop_ACanceledPassRecordsTheCompletionsItDrains`,
`TestLoop_ADrainRecordsTheCompletionsItReceives`,
`TestLoop_AStoreThatDoesNotAnswerEndsTheDrainAtItsBound`,
`TestLoop_EveryRecordOfAStopSharesItsOneBound`,
`TestLoop_AStopsBoundStartsAtItsCancel`,
`TestRun_HasAStoreContextThatOutlivesItsCancelByTheStopsBound`,
`TestOneShotEngineLoop_ACanceledPassSealsItsOutbox`,
`TestEngineFlow_ACommitThatOutlastsItsBoundWhileStoppingIsSaid`).

### Maintenance And Refresh

Watch mode still owns periodic maintenance ticks for summary logging and full
remote refresh cadence. It does not poll SQLite for runtime-state changes. Live scope/runtime state changes must arrive through the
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
the same condition key. The run owns log phrasing and churn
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
(`runInputHeldDeleteConfirm`): before the watch runs steadily, or once it
drains, nobody takes it and the caller's deadline answers
`ErrConfirmationNotTaken`, never a confirmation kept for later.

The loop checks the confirmation against the held set the store records now
(`acceptHeldDeleteConfirmation`). Only exactly that set is taken: a set that
changed since it was shown (a delete held or released after the user looked)
is `ErrHeldDeletesChanged`, and a drive holding none is `ErrNoHeldDeletes`;
neither approves anything. A taken set is approved delete by delete
(`engineFlow.approve`), by OneDrive's ID of the item and the side, exactly as a
one-shot `--confirm-deletes` approves the recorded set before its first pass, and
a replan is asked for.

An approval is a fact about one delete and not about a plan. Each decision
returns those that are still to be done (`Decision.Approved`), and the run goes on
with them. So a plan that fails, is replaced before its steps ran, or has a step that
fails leaves the rest approved for the next one
(`TestRunWatch_AConfirmationOutlivesALookThatEndsATransfer`). An approval ends when
the delete is done, when the item is back on the side it was gone from, or when it is
gone from both; another item at the same path has another ID. It ends with the
run too: files can come back and go again while nothing looks, and the hold judges
what is left at the next start. A delete that was held later is never among them.

| Behavior | Evidence |
| --- | --- |
| The next plan releases exactly the confirmed set; deletes made after the user looked are held again; a confirmation of a set no longer held is refused and releases nothing. | `TestHeldDeleteConfirmation_ReleasesOnlyTheSetItNames` |
| The watch loop takes only the held set recorded now, and asks for a replan only then. | `TestWatchHeldDeleteConfirm_AcceptsOnlyTheHeldSet` |
| A confirmed delete stays confirmed through plans that did not run it, and is held again when its item was back meanwhile. | `TestHeldDeleteConfirmation_StaysWithEachDeleteUntilItIsDoneOrNoLongerWanted` |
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
parent engine also keeps the record of the shared folders beside its sync
store: binding item ID, target, its place on OneDrive, its folder here and
lifecycle state ([sync-shortcut.md](sync-shortcut.md)). The
multi-mount control plane consumes the parent-declared child work commands only to
start, final-drain, stop, or purge child runners. The child command shape owns
validation, equality, and lowering into `EngineMountConfig`, so multisync can
pass execution data through without inspecting shortcut lifecycle, protected
paths, or status facts.

Managed shortcut child work snapshots also carry the parent-observed local root
identity once the shared folder has a folder here. Child engines
verify that identity at construction and before full local scans. If the local
root disappeared, moved away, or was deleted and recreated at the same path, the
engine reports `ErrSyncRootGone` instead of producing an empty local
snapshot that could plan remote deletes.

A child engine's store is of one folder (`resolveExpectedSyncRoot`), known by its
inode and creation time, since a copy has the marker too. When the parent gives it
another, such as a copy or one made anew, the store is rebuilt: what is
missing there is downloaded and never read as deleted, and what the user has put
there goes up (`TestEngine_ASharedFoldersStoreStartsAnewInAnotherFolder`,
`TestRunOnce_WithNoRecordTheFolderAtItsPlaceIsKnownByWhatIsInIt`). So `drive rebind-root`
changes only the drive's own store.

`placement` (`engine_shortcut_place.go`) brings each shared folder's folder here
and its shortcut to the same place: it reads the records, takes the step
`syncshortcut.NextPlaceStep` gives for each, and records what became of it. It
runs before the plan and again after the plan's steps, since those free names
and make or move the folders above. Whether an item of the drive's own leaves a
name is read from the decision and never worked out here
([sync-shortcut.md](sync-shortcut.md)). In a watch, a change of a shared folder's
folder asks for a new plan like any other change here, and the plan's scan and
its delete hold come before the placement. Only the parent engine makes, moves or
removes these folders and moves or deletes the shortcuts, by binding item ID;
multisync sees only the child work that follows. A stop between an effect and
its record repeats the effect, which is harmless
(`TestEngine_AShortcutDeleteThatWasNotRecordedIsFinishedNextTime`).

The folder is one of the user's tree: `synctree.Root.MkdirExact` gives it
`localpath.UserTreeDirPerm`, 0777 minus the umask (R-5.10.2), and a moved one
keeps its mode (`TestEngine_ShortcutRootFoldersFollowTheUmask`). The folder it is
in is the drive's own sync to make.

The create adopts no entry it did not make (R-2.12.10), as a synced folder's
create does (`sync-execution.md`, local folder creates). On a volume that folds
case the lstat of `Shared/X2` finds a user's `Shared/x2`, which is another folder,
so `synctree.Root.HoldsName` is asked whether the name itself is there: when it is
not, `MkdirExact` fails with `ErrTargetExists` and the shared folder waits until
the name is free, the user's folder untouched. A folder spelled exactly so is
taken when it is empty (a crash left it) or holds only the shared folder's own
files (R-2.4.23)
(`TestEngine_ASharedFolderIsNotMadeInACaseVariantOfItsName`,
`TestEngine_ASharedFolderTakesTheEmptyFolderAtItsName`,
`TestEngine_ASharedFolderIsMadeUnderItsStoredName`,
`TestRoot_HoldsName_TellsTheNameFromACaseVariant`).

A shortcut whose local path the parent's content filter excludes
(`ignored_dirs`, `ignored_paths`, or outside `included_dirs`) is not touched
(R-2.4.18). One rule decides it, `syncshortcut.ShortcutRootExcludedByContentFilter`,
and both sides ask it: the child work publication publishes no run command for
the shortcut and gives every other the parent's filter with its folder's path, and
the placement does no more than say so in `status`: no folder is made at its path,
a folder already there is left as it is, and one that is gone is not read as the
user deleting it. Every
publication path hands the engine's filter to the snapshot, the store's
`ShortcutChildWorkSnapshot` included
(`TestEngine_ShortcutTheFiltersExcludeLeavesNoFolderAndNoWork`, `TestEngine_ShortcutTheFiltersExcludeLeavesAFolderAlreadyThereAlone`, `TestEngine_ShortcutTheFiltersExcludeIsNotReadAsItsFolderDeleted`,
`TestSyncStore_ShortcutChildWorkSnapshotFollowsTheParentsFilter`). The
record itself stays as the remote observation keeps it, so removing the
filter picks the shortcut up on the next pass.

A child final drain ends by releasing its local tree (below), and when it
completes, multisync acknowledges that completion to
the already-running parent engine (`Engine.AcknowledgeChildFinalDrain`). Without a live
parent there is nobody to acknowledge to, and that is an error of the shared folder's
sync, not a no-op. The parent engine first persists
`removed_release_pending`, then removes the shared folder's folder, which the child has
emptied, only as an empty directory (`RemoveEmptyDirNoFollow`; it never walks
a tree it does not sync). A root that is not empty at that moment (something arrived after
the child's release, be it a file or a link) goes back to `removed_final_drain`, so the child runs
again (`TestEngine_AcknowledgeChildFinalDrainSendsANonEmptyRootBackToTheFinalDrain`,
`TestShortcutRootRecord_Released`);
it stays `removed_release_pending` with the reason when no drain can fix that now: removing the
empty directory fails, or the folder is not where it was and not known to be
gone. Once it is found it is released as above, and one that holds something is
drained again. After parent release, the
old binding remains in `removed_child_cleanup_pending` without protection
and publishes a child artifact cleanup request carrying an opaque
acknowledgement reference, child mount ID and cleanup reason. Multisync purges the
child-owned artifacts through its injected cleanup executor and acknowledges
cleanup; it does not derive cleanup scope from the parent namespace. Only then
does the parent delete the cleanup-pending row. If cleanup is interrupted or
blocked, startup and later parent shortcut refresh retry the release from
`removed_release_pending`; a later complete remote
observation batch is not required to release that parent protected-root.

### Releasing a removed shared folder's local copy

A final drain runs with `RunOptions.ReleaseLocalTree`. Its passes create
nothing new locally: the plan leaves out the download or local folder create
of a remote item with no synced row and no local entry, unless an admitted
step below that folder needs it (`newToTree`), and what it leaves out is not counted as work
left, so the drain makes no extra pass for it and it does not hold the tree
(`TestRunOnce_FinalDrainCreatesNothingNewLocally`). After its last pass, the
post-sync housekeeping (which runs for a release even when no pass executed
anything, so a leftover partial does not keep the tree) and the read of what
the run left, the child engine releases the tree it synced
(`engine_shortcut_release.go`, R-2.4.8). The release obeys the rule of a
folder deleted on OneDrive and nothing else:

- every synced row below the sync folder, deepest first, goes through the
  executor's ordinary `ExecuteLocalDelete`: a file leaves only when its
  content still matches the synced state, verified through the descriptor that is
  removed; a folder leaves only once empty, bundled
  junk disposable under `ignore_junk_files`; a file where a synced folder was
  stays (`TestRunOnce_AFileWhereASyncedFolderWasIsNotLetGo`); a symbolic link,
  followed or not, is never acted on;
- each row leaves the synced state in the commit a local delete makes, exempt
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
  without its entry. The mark below keeps such a row from planning a delete in
  the shared folder, but not a file the user then puts at its name from reading
  as an edit of the shared one and replacing it, so rows are not taken after their entries
  (`TestRunOnce_AFilePutWhereAKilledReleaseRemovedOneDoesNotReplaceTheSharedOne`);
  an entry the crashed release already took is not downloaded back
  (`TestRunOnce_ACrashDuringTheReleaseResumesWithNoRemoteDelete`, both crash
  models);
- first the store records, checkpointed, that the tree is being let go of
  (`StartRelease`), also when the release then keeps all of it: the user may clear
  it away by hand. An older version's store that was cut in the middle of a release
  is rebuilt and gets the mark in its first release
  (`TestRunOnce_ADeleteHereAfterAReleaseKeptTheTreeIsNotSentToOneDrive`). From then on what is missing here was let go,
  whoever removed it, and no delete or move on OneDrive follows from it
  (sync-decision.md, Recognize): not after a crash at any removal
  (`TestRunOnce_AReleaseKilledAtAnyRemovalTakesNothingFromOneDrive`), and not
  for what the user deletes here meanwhile
  (`TestRunOnce_ADeleteHereAfterAReleaseBeganIsNotSentToOneDrive`,
  `TestRunOnce_WhatTheUserDoesDuringAReleaseIsNeitherLostNorSentAsADelete`).
  What is changed here still goes up, and what is moved here goes up as new and
  stays where it was on OneDrive
  (`TestRunOnce_AMoveHereAfterAReleaseBeganMovesNothingOnOneDrive`). The mark ends with the first decision an
  ordinary sync of the folder saves, which is one of a folder shared again
  (`EndRelease`): that sync gets back what is missing, and a delete here is a
  delete again after it
  (`TestSync_ASharedFolderSharedAgainAfterItsReleaseBeganGetsItsFilesBack`);
- what a swap of names left under a temporary name (`Held.Aside`) gets its own back
  before a row is taken (`putNamesBack`), or a conflict name where the other of the
  two has it: with the row goes all that says whose such a name is. The drain does
  that itself, but for a shared folder that cannot be read any more
  (`TestRunOnce_WhatWasSetAsideIsLetGoUnderItsOwnName`). What still has a temporary
  name after that keeps its row, with all that is in it (`withoutSetAside`), is named as
  not removed, and the next drain tries again
  (`TestRunOnce_WhatKeepsItsTemporaryNameIsNotLetGo`);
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
  shows it, an immutable file) stops the release
  at that entry: the rest of its batch gets its rows back in the same restore
  as the refused row, and no later batch starts
  (`TestReleaseLocalTree_AReadableFolderStopsAtTheFirstRefusal`,
  `TestReleaseLocalTree_ARestoreThatFailsStillPutsBackTheRestOfTheBatch`).
  What left before it stays gone: the next drain creates nothing new locally,
  so a refusal that persists makes no download and no delete on any later
  drain (`TestRunOnce_ARefusalThatPersistsNeverDownloadsWhatTheReleaseTook`).
  Each refusal carries its cause (`releaseRefusal`): one the delete's content
  check proved (`LocalContentChangedError`) is work left for the next drain,
  which uploads the change; any other (the file is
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
  runs anyway over that work: what matches the synced state leaves, a change that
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
(`TestRunOnce_FinalDrainReleasesASyncedTree`,
`TestRunOnce_FinalDrainRemovesBundledJunkUnderTheConfiguredRule`). No product
code removes a tree but the junk removal of the ordinary folder delete
(`TestProductCode_RemovesATreeOnlyByTheVerifiedLocalDelete`).

If a scan does not find the folder of a removed shared folder any more, the user
discarded it. The parent removes the shortcut root without calling the shortcut delete/rename Graph mutation
path and without interpreting the missing directory as child content deletion.
Multisync receives the release through a parent cleanup request publication and
purges child-owned state.

If a mounted sync root disappears, the engine treats that as mount lifecycle
(`ErrSyncRootGone`) rather than as content deletion below the root.
Startup and watch root-loss checks stop or fail the mount before a decision
can be made about a missing root.

## Conflict Handling

Conflicts remain engine-owned and immediate:

- edit/edit and create/create preserve both versions by renaming local to a
  conflict copy and downloading remote to the canonical path, as steps of one
  decision that names the copy
- edit/delete becomes a create-by-parent upload that recreates
  the remote item from the edited local file
- executor-time local-delete hash mismatch reports a superseded stale
  precondition so the next replan can emit the correct upload from current truth

The engine stores only the synced state and current-truth facts needed for the next
plan; conflict handling is visible as those concrete steps and executor
outcomes.

### Observer Panics Fail One Mount, Not The Process

This section and `MountRunner`'s recovery in multisync implement R-6.3.8: a
watch mount fails rather than runs blind. Watch observers run for the lifetime of a mount, in goroutines the runtime
owns. An unrecovered panic in one of them would end the whole process, so a bug
reachable from one account's data would take down every other mount with it --
including mounts that share nothing with the failing one.

Each observer goroutine recovers at its boundary and delivers the panic as
an observer error, and any observer that ends while the run goes on ends the
run (`handleWatchObserverError`), whatever the reason: a panic, a sync folder that
is gone, a login that has ended, no error at all
(`TestLoop_AnObserverThatEndsEndsTheRun`). An observer waits for what can pass by
itself and does not end with it: the remote watch retries, and the local one
falls back to periodic full scans while there can be no watcher. What it
does end with leaves the mount seeing one side only, half-blind while its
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

The other goroutines the run starts have the same boundary, and
each delivers the panic through the error path it already had:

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
- A worker recovers per step (`safeRunStep`): the step fails with
  the panic as its error and the engine decides, as for any failed step
  (`TestWorkerPool_PanicRecovery`). A hash worker of a scan records the file
  as a `hash_error` skipped item and the scan completes
  (`TestHashPhase_PanicRecovery`).
- A timer callback runs on a goroutine of its own, on the engine's one real
  clock (`wallClock`, built in `newEngine` and handed to every observer the
  engine builds), whose boundary (`RealClock.RecoverTimerPanic`) logs the
  panic and cancels the run that `RunOnce` or `RunWatch` bound (`beginRun`)
  without a cause, so the steps in flight end as at a stop and the next run
  redoes them, while the run returns the panic's error and a panic with no run
  bound is only logged
  (`TestRunOnce_ATimerPanicEndsTheRunAndTheStepInFlightIsAShutdown`,
  `TestRealClock_ATimerPanicWithNoRunBoundIsOnlyLogged`).

The one remaining boundary is outside this package: the per-mount runner
goroutine multisync starts around `RunWatch` recovers too, so a panic that
escapes the engine fails that mount and restarts it with the usual backoff
(see sync-control-plane.md, `RunWatch`).

### Loop Completion Is Phase-Checked, Not Assumed

A pass and a running watch share `runLoop`, but they may not end for the
same reasons. A pass ends when its plan has settled; a running watch may only
end by draining. The phase boundary in `startObservers` is what keeps a
stale syncing phase from ending a running watch early, and the loop
also checks the rule it depends on: a running watch whose loop reports
completion in any phase other than draining returns an error naming the phase
and the context state.

The phases themselves (starting, syncing, ready, watching, draining,
stopped) change only through one total transition table, `transition` in
`engine_run_phase.go`: a phase and event pair the table does not list is an
error naming both. A call in the wrong place therefore cannot leave draining
and reopen admission during a stop.

The distinction matters because the two outcomes are indistinguishable to the
caller. Returning `nil` says "the shutdown you asked for finished"; but a loop
that stops while its context is still live has stopped observing a mount the
caller still believes is synced. That is silent staleness, and it is the one
failure mode watch mode cannot report through its own health output, because
the runtime that would report it is the one that stopped.

Observer startup is classified the same way. A stop during bootstrap drains
there and starts no observer. One that lands between bootstrap and the start of
the observers comes back as the end of the context, a clean stop too.

## Outcome And Scope Lifecycle

The engine classifies results into:

- success cleanup
- retryable transient work
- actionable current-truth/content problems
- shared blocker activation / re-arm / release-or-discard decisions

### Durable persistence rules

- observation-time invalid or unsyncable truth -> `observation_issues`
- exhausted transient exact work -> `retry_work`
- shared blockers -> `block_scopes`, with what waits for them in `waiting_work`
- normal worker-result handling and retry/trial never write
  `observation_issues`; only observation-owned reconciliation does
- execution may still persist `retry_work` for a failed exact step even when
  a later observation pass may record the corresponding durable current-truth
  issue; the decision leaving such a path alone plus retry pruning collapses that overlap on the
  next normal current-plan cycle
- durable `retry_work` / `block_scopes` mutations are fail-closed runtime
  control writes; if the engine cannot persist or transition them, it stops
  the current runtime instead of logging and continuing

### Runtime admission model

The decision says which steps can run; the engine performs scope
admission after that:

- take the steps that can run now
- gate that ready work against active scopes
- dispatch admitted work at the pace of its drive (see "The pace of a drive" below)
- keep exact failed roots represented durably in `retry_work`, and blocked ones
  in `waiting_work`

Held work stays unfinished in the decision. What waits for it is not
persisted as cascade retry rows; it remains blocked naturally until the exact
step it waits for succeeds, is released for retry, or the whole runtime is
replaced by a fresh current-plan cycle.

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

Read-only inspectors (`status`, the rebind's file count) take no lock: they
open the store `mode=ro` and `query_only`, which SQLite runs beside a live
writer (R-2.9.5, R-6.3.9,
`TestLockDriveForOfflineChange_ContendsWithAnEngineOnTheFolderAtItsPath`,
`TestLockDriveForOfflineChange_ContendsWithAnEngineWhoseFolderMoved`,
`TestLockDriveForOfflineChange_WithoutAFolderTakesTheStoreLock`).

### Detached store writes

A few store accesses run on a context detached from the engine's
cancellation, because a shutdown must not drop the record of work that
already happened or skip a cleanup. A run has one such context, its store context
(`syncexec.WithStoreContext`, made by `begin` for a watch and for a one-shot sync
alike). It keeps the run's values and not its cancel, has no deadline while the run
goes on, and ends `stopDrainBound` (`OutcomeCommitTimeout`) after the run's own
context, with `ErrStoreAccessTimedOut` as its cause, or with the run. Every record of
a stop runs on it, whichever goroutine writes it, so all of them share that one
deadline, nested ones too
(`TestRun_HasAStoreContextThatOutlivesItsCancelByTheStopsBound`,
`TestStoreContext_EndsAtTheStopsDeadlineOnceTheRunEnded`,
`TestLoop_AStopsBoundStartsAtItsCancel`).

`syncexec.RunDetachedStoreAccess` runs one access on it with a bound of the access's
own as well, so that a store that stops answering fails the step it belongs to while
the run goes on, too; outside a run the access has its own bound alone
(`TestRunDetachedStoreAccess_HasItsOwnBoundWhileNothingStops`,
`TestRunDetachedStoreAccess_AfterTheRunEndedSharesTheStopsDeadline`,
`TestRunDetachedStoreAccess_ANestedAccessKeepsTheStopsBound`). Only these two,
`SyncStore.Close` and the begin of a store transaction (`beginTx`, `sync-store.md`)
detach by hand, and no product code of the sync tree makes a context with
`context.Background` or `context.TODO`
(`TestDetachedContexts_TheSyncTreeDetachesOnlyThroughTheOneHelper`,
`TestHandMadeDetaches_NamesTheFunctionOfEachDetach`,
`TestContextsFromNothing_FindsBothForms`).

What runs on it, each no longer than the stop's deadline:

| Access | Where | Bound |
| --- | --- | --- |
| record of a finished step | `step.go` `executeStep` | `OutcomeCommitTimeout` (30 s) |
| record of an item a create made | `executor_transfer.go` `recordPendingCreate` | `OutcomeCommitTimeout` |
| taking back the note of a step that changed nothing | `executor_transfer.go` `forgetNote` | `OutcomeCommitTimeout` |
| restoring the synced rows a failed release forgot | `engine_shortcut_release.go` `restoreForgottenRows` | one `OutcomeCommitTimeout` for every row |
| clearing a succeeded step's retry work | `engine_retry_trial.go` `clearRetryWorkOnSuccess` | `OutcomeCommitTimeout` |
| a local snapshot observed before a shutdown | `engine_watch_local_observation.go` `applyLocalScan` | the stop's deadline |
| persisted-invariant checks (tests and debug only) | `engine_runtime_invariants.go` | `OutcomeCommitTimeout` |
| the records of a completion, in a live run and in its drain | `engine_runtime_shutdown.go` `recordCompletion` | the stop's deadline |
| the WAL checkpoint in `SyncStore.Close` | `store.go` | `StoreCloseCheckpointTimeout` (10 s) |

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
`context.WithDeadline` or their `Cause` forms, except `WithStoreContext`,
whose deadline is armed at the run's end, and `beginTx`, whose waits the caller's
context and SQLite's busy timeout bound (R-6.3.9).

The commit of an outcome and the record of a created item fail the step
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

A local scan is committed on the store context too, so a stop that comes before the
commit or during it loses nothing. When the stop's deadline cuts the commit short the
lost scan is said once at Warn and the watch ends as the stop asked, with no new error:
a scan is observation, not the record of work done, and the next sync scans
the tree again
(`TestLoop_AScanCommitTheStopsDeadlineCutsIsSaidNotAnError`,
`TestLoop_AScanAfterTheStopIsStillCommitted`,
`TestLoop_AStopDuringAScansCommitDoesNotCutIt`).

A completion is applied on the store context whether it reaches the run before the
stop or after it (`recordCompletion`). A cancel that lands while the completion is
being applied lets it finish its records, and from that moment it starts nothing
(`syncexec.RunHasEnded`: no probe, no admission, no release of held work). A record the
deadline cuts short is counted in the stop's one warning (`endStopDrain`), not returned
as the run's failure. A probe of OneDrive already under way at the cancel runs to its
end or to the stop's deadline, whichever comes first
(`TestLoop_ACompletionAppliedAtTheCancelIsRecorded`,
`TestLoop_ACompletionAppliedAtTheCancelIsCountedWhenTheStopsTimeRunsOut`,
`TestEngineFlow_ALiveCompletionAppliedAtTheCancelIsRecorded`).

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

What a step was refused follows from the side that refused it, in one place
(`deniedIssueType`): a step writes on its own side and reads the other, and a
check that reads its own side counts as part of the write it comes before. So a
folder here that refuses writes is one scope for the downloads, deletes, renames
and folder creates in it alike, and for the moves out of it: a move is probed at
the folder it puts the entry into and at the one it takes it from
(`deniedFolderOf`; `TestDeniedIssueType_AStepWritesItsOwnSideAndReadsTheOther`,
`TestRunOnce_WhatAnUnwritableFolderRefusesIsOneWaitingScope`).

Work a step finds unreadable is the file's own failure, whether the file or
a folder above it cannot be read: retry work with the condition
`local_read_denied` and a retry of its own, never blocked under the folder, for
which no scope stands whose trial could end the block
(`TestPermissionApply_AnUnreadableFolderLeavesTimedRetryWork`). Only
`ScopeKey.PersistsInBlockScopes()` outcomes may materialize `block_scopes`
rows.

Read boundaries clear only when a later observation batch no longer proves the
corresponding issue-boundary fact.
Remote write block scopes clear through normal timed trials, successful write
work, or with their time once nothing is blocked under them. They do not have a separate global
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
- only remote-write steps may invoke remote write-denial probing
- probe-confirmed write denial may activate `perm:remote:write`
- observation-owned `remote_read_denied` and `remote_root_not_found`
  findings come only from remote observation/probe at the observation
  orchestration seam

### Retry and trial release

Retry and trial release is retry-owned and never replans. Current-plan preparation prunes stale `retry_work` against the
latest actionable set, loads the surviving `retry_work`, `block_scopes` and
`waiting_work`, and initializes the current runtime's held-work indexes. Admission then decides,
for each step that can run, whether it dispatches now, stays held
behind its retry time, or stays held behind an active scope.

Held retry release and held trial release operate only on that current
runtime state:

- held retry release emits exact held steps whose retry time is due
- held trial release emits one deterministic held blocked candidate for each
  due scope
- neither held-release path rebuilds a `stepPlan` or refreshes current truth

Scope lifecycle is owned only by `block_scopes` and what waits for it. A timed
scope whose next trial is due ends when nothing waits for it; until
then it stays, and holds back work that comes meanwhile
(`TestRunOnce_ARetryAfterOutlivesTheWorkThatWaitedForIt`). Remote write block scopes follow
that same rule; recovery happens through normal timed trials or successful
writes, not through a separate maintenance loop. A release takes its batch from
the held work and admits it, so one-shot and watch can
continue without waiting for a replan. A trial whose failure belongs to another
scope waits for that one from then on, and while other work waits for the scope
it left, that one is tried again after its interval, so it does not stay due
right after the trial.

### The pace of a drive

One rule says how fast a drive is asked, at first and after OneDrive limited it
(R-6.8.24, R-6.8.25; `syncsched/pace.go`). So many of the drive's steps
may wait for OneDrive's answer at once; each answer makes room for the next step,
and answers raise the number. It is TCP's congestion window (RFC 5681 §3.1),
counted in steps. The drive (`StepWork.ThrottleTarget`) is what Microsoft meters
and what a throttle scope blocks. The limit is the drive's, so the pace knows
nothing of plans: answers, pauses and time change it, and a replan does not.

- **A drive begins with two** (`PaceAtStart`), and a round of that many answers
  doubles it, up to the worker pool size. A sync that begins into a used-up limit,
  an outage or a full disk costs two failures, not one for each worker.
- **An answer** is the success of a step, or the first of a transfer's bytes: a
  download's first byte, or an upload's content being asked for, once its item and
  its session are there (`ChangeGate.Answered`). A file read in one piece has its
  answer when it is done, so for small files the pace is the number of requests in
  flight. A long transfer makes a request a fragment and leaves its room to others:
  counted until its end, two long ones at the start of a plan would hold up all the
  rest of it (`TestPace_LongFirstTransfersDoNotHoldUpTheRest`). The answer wakes the
  loop by the gate's channel.
- **A 429 slows the drive down** (`Scheduler.SlowDown`): it begins again with one step.
  Half the allowance that drew the 429 is the threshold, up to which the pace doubles;
  from there it grows by one every sixteen rounds (`steadyRounds`). OneDrive counts
  over minutes, so a pace that is too high draws its 429 long after it was reached,
  and each one costs a whole `Retry-After` and more for every request made in it. A
  429 before any answer says nothing about the limit, nor do the ones to steps that
  were out when the pause began. An outage (a service scope) slows every drive down
  and sets no threshold.
- **What is known holds five minutes** (`paceMemory`), the time over which OneDrive
  counts requests. The threshold is forgotten that long after the end of the pause, not
  after the 429, since a `Retry-After` can take as long itself. A drive that was asked
  for nothing for so long begins with two again, as TCP does after an idle time.
- **A replan changes nothing.** A watch replans at every save, often before a round of
  answers is full. If each plan began the pace anew, one 429 would leave a watch at one step
  at a time for as long as it runs
  (`TestWatch_VirtualTime_PlansThatFollowEachOtherDoNotHoldThePaceDown`). That a trial has opened a
  scope outlives the plan too: the store knows only that the scope is there, and the
  pause would begin again (`TestInstall_AnOpenedScopeStaysOpen`).
- **The threshold is saved** in `block_scopes.slow_start_threshold` while the scope is
  there, since a one-shot pass and a restart build a new scheduler from the store.

How one pace compares in a simulated drive with two ramps, one for a plan's start and
one for the end of a pause, is in
[one pace per drive](../research/2026-12-27-one-pace-per-drive.md).

### A scope closes and opens

A successful trial must not release the whole backlog at once (R-6.8.24): the
workers would drain it through one 429 after another, each failure would hold
its step and close the scope again, and the next trial would repeat the flood.
On a live, rate-limited drive with 10,000 small uploads planned, that is 22 to
28 requests a second, thousands of 429s in five minutes and about ten files
uploaded. Two rules prevent it:

- **What waits goes out at the drive's pace.** A trial that succeeds, or that gets an
  answer about its item when the scope is a pause ([retry.md](retry.md)), opens the
  scope (`openScope`, `ActiveScope.Opened`) and does not remove it: `releaseOpened`
  lets out as many of its held steps, in held order, as the pace has room for, as
  trials of the scope. That is what lets admission pass them while the scope still
  blocks everything else, and what has each success let out more. The scope is
  removed, the `scope_released` event emitted and "Resumed syncing" said once, when
  nothing waits for it. A step that ends in a way that says nothing about the scope
  leaves its room to the next. A step that has just failed is never held under an
  opened scope, which would let it out again at once and without end: the scheduler
  refuses it (`HoldFailed`), and its failure gets a retry time of its own
  (`TestRunOnce_AStepRefusedWhileItsFolderOpensWaitsByItself`). An opened scope is
  due again one interval out, so one that stalls (long ones that wait, a replan that
  rebuilt the runtime) goes on
  (`TestEngineFlow_AnOpenedScopeGoesOnBesideLongTransfers`). It counts the answers
  that running transfers have had itself, since the loop does so only while it has a
  step to dispatch, and here everything waits
  (`TestPace_VirtualTime_LongTransfersDoNotHoldUpAnOpenedScope`). A 429 closes it
  again: the activation (`newBlockActivation`) takes the new `Retry-After` and slows
  the drive down. Whatever closes a scope that is closed keeps the later of its
  current deadline and the new one (`latestTrialDeadline`; an opened scope holds
  none, so the 429 that closes it sets the deadline outright): the transfers in
  flight when a throttle hits each answer with their own `Retry-After`, later ones
  longer because Microsoft extends the penalty for every request made inside it, and
  their completions reach the loop in scheduler order; a shorter one applied last
  would put the trial inside the penalty, where it costs a 429 and another extension
  (`TestEngineFlow_LaterShorterRetryAfterNeverPullsTheTrialEarlier`). Persisted
  scopes are loaded before any admission, so a run started inside the `Retry-After`
  holds everything the scope blocks and sends nothing to the drive before the scope's
  next trial.
- **Activation retires admitted work.** Each block activation
  (`closeScope`) gives the scope a new `Generation` and
  then takes the admitted, not yet dispatched work the scope blocks out of the
  outbox (`retireAdmittedWorkBlockedBy`) and holds it under the scope.
  What is held under a scope with an earlier time moves to this one
  (`Scheduler.MoveHeldTo`).
  Work a worker already took finishes and is classified normally. A step the scope let
  out carries the generation it was released under
  (`TrialGeneration`): a success from before a re-block is an ordinary
  success and releases nothing. The run gives each number once
  (`Scheduler.NewGeneration`), so that holds too when the scope ended with the last
  work that waited for it and a 429 to a step still out began it anew
  (`TestEngineFlow_ASuccessFromAnEndedScopeOpensNoLaterOne`). The number is not in
  the store: no step outlives its run, and a plan that reads the scopes again in a
  watch leaves an active one its number (`Scheduler.Install`,
  `TestEngineFlow_ATrialOpensItsScopeAfterANewPlan`). And one whose scope was removed while
  it ran is handled as an ordinary completion (its 429 starts a new episode).
  The dispatch channel is unbuffered, so admitted work
  stays engine-owned until a worker takes it. The completions channel holds
  one completion for each worker and one more (`startWorkers`), the most
  that can wait at once, and the steps move into the scheduler as they are taken
  (`stepWork.take`), at most a thousand at a time, and it lets go of each as it
  completes. The loop applies finished outcomes before handing
  out the next step, so a 429 is seen before more work reaches the workers
  and an episode costs at most the transfers already in flight.

The announcement rules (R-6.6.30): one Info per throttling episode, repeats and what
an opened scope lets out at Debug, "Resumed syncing" once when the scope is removed.

### Picking what goes to a worker

The shared picker is `nextDispatchable`: the first outbox entry, in order,
whose drive has room, not necessarily the head; -1 when none has. A step whose dependents wait counts
as one and nothing more, so dependency order is never starved. `markDispatched` is the
one place a step leaves the outbox for a worker, and it logs each one at Debug.
A queued step held back with nothing in flight to make room is a broken
invariant and ends the pass with an error rather than a hang. Both loops and the
reverse-dispatch test order go through the picker.

While every worker is busy the picker
looks for nothing (`Scheduler.WorkersBusy`): the completion that frees a
worker asks again. Looking would read the whole outbox and find nothing, since
all of a one-drive plan has one target and that target is full, and a first
sync's dispatch cost would grow with the square of its files. Taking the head
moves nothing behind it (`markDispatched`). At 100k files the two save a first
sync 18% of its time and half of its user CPU
([dispatch without scanning](../research/2026-12-21-dispatch-without-scanning.md),
`TestNextDispatchable_LooksForNothingWhileEveryWorkerIsBusy`,
`TestMarkDispatched_KeepsTheOrderOfTheRest`).

A successful completion clears the step's `retry_work` row
(`clearRetryWorkOnSuccess`). A store failure there is returned like any other
store write failure in the completion path, not logged and dropped: the row
left behind keeps `status` listing a file that just synced as retrying and
schedules a redundant retry.

Fatal authentication failures are not retry-owned. A `401` step completion
marks the account auth requirement and stops the runtime; it must not create
`retry_work`, activate `block_scopes`, or leave a timed trial path behind. The
catalog auth requirement is the durable restart fact for that class of failure.
It is the requirement of the engine's own account, its token owner
(`EngineMountConfig.AccountCanonicalID`), found by canonical ID: another
account at the same address is neither marked by this engine's 401 nor
revalidated or cleared by its startup proof
(`TestRunOnce_TheSignInRequirementIsTheSyncedAccountsAloneOfTwoAtOneAddress`).
A run that ends with such a failure of another request, a listing or a poll of the
watch, marks the account as it ends (`beginRun`, `markSignInRequired`,
`TestRunOnce_ALoginThatEndedBeforeTheListingMarksTheAccount`,
`TestRunWatch_ALoginThatEndsWhileNothingChangesEndsTheWatch`).
The account is marked once per run, and the failure is returned, not logged:
the CLI prints it once as a sign-in message, and the same 401 on other
in-flight transfers adds nothing (`fatalCompletionError`).

## Console Reporting

A console WARN is shown to every user at default verbosity and ERROR even
with `--quiet`, so the engine keeps both for things a user must notice and
reports each fact once (R-6.6.21, R-6.6.22, R-6.6.30):

- Per-file failures belong to the sync console's activity line. The executor
  logs a failed step at Debug, and the end-of-pass retry summary is INFO
  (R-6.6.12).
- Errors the engine returns (fatal sign-in, all observers stopped, worker
  synced-state/commit failures, scanner root checks) are not also logged at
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
  and the inotify limit once with its fix. A shared folder that is held up is no store
  condition, so the summary's tick reads the shared folders' records too and logs what
  `status` says of each that leaves work, at Notice, when that starts, changes or ends
  (`logHeldUpSharedFolders`,
  `TestRunOnce_ANewFolderAtADeletedSharedFoldersPlaceIsSaidToBeInItsWay`). A
  blocked shared-folder cleanup is persisted and warned once when it first
  blocks (or its reason changes), retried quietly after that, and never
  returned as a pass error. A rescan of the sync folder that keeps failing warns
  once, and the initial pass's periodic "waiting for the
  remaining changes" line repeats only when its counts move.
- A worker commits a finished step's outcome on a context detached from
  shutdown (bounded by `OutcomeCommitTimeout`), so Ctrl-C between the
  transfer and its commit cannot drop the record of work already done. That
  bound is the longest a canceled engine waits on its store, and the watch
  control plane derives its bound on a drive's stop from it
  (`sync-control-plane.md`, Stopping a runner). The
  record of a new file's created item is written the same way (R-5.6.15,
  `TestUploadNewFile_CreatedItemIsRecordedWhenTheStepIsCanceled`).
- Shutdown is quiet: cancellation and repeat-fatal errors in shutdown
  bookkeeping, a canceled safety scan or full-refresh commit, the post-sync housekeeping of a pass whose context was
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

- A planned step is followed by its `run_id` and `step_id`: `step planned`
  carries the facts of each side the plan decided it from, then `step
  admitted` or the scheduler's `holding step` with the reason, then `step
  dispatched`, the worker's own records (a delete on OneDrive names the entry that
  has the item's place here, if one has), and `step completed` with its class
  and error; a failure's `retry_work
  recorded` says when it is due. A step that never runs is named with what
  stopped it: a new plan, the shutdown, or the step it waited for
  (`TestEngineLog_FollowsEachStepFromThePlanToItsResult`,
  `TestEngineLog_SaysWhatAFailedStepBecame`,
  `TestEngineLog_NamesEachStepANewPlanRetires`).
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
can name files instead of printing counts (R-6.6.18). Everything goes through
`engineFlow.tell`, which also counts what a pass did, or a dry run would do, for its
report, so that the two say the same. A step is told in
`applyRuntimeCompletionStage`, the one completion seam shared by one-shot and
watch mode, right after classification, and what a placement of the shared folders did
(`placed.did`) after it (`placeSharedFolders`). A placement that follows the last sync of
a removed shared folder belongs to no run, whose report may be made by then, so
`AcknowledgeChildFinalDrain` tells the listener alone, from which the CLI's summary counts
(`TestRunOnce_ASharedFoldersFolderMovedToAPlaceThatWasFreedIsTold`). The release of a
removed shared folder's local copy runs no steps, and tells each entry as it leaves
(`releaseLocalTree`,
`TestRunOnce_TheLocalCopyOfARemovedSharedFolderIsToldAndCounted`); a dry run tells what it
would delete, from the survey that a release makes first (`previewRelease`). Successes and
failures are reported, shutdown and superseded completions are not (the work stopped on
request or was replaced by newer truth), and bookkeeping steps (synced-state updates,
cleanups) are never activity. A dry run reports each planned step, and what the placement
would do, with `Planned` set, and in `Report.NotPreviewed` what it cannot say and how much
cannot sync as it is (`previewUnsynced`). `internal/multisync` tags activity with its mount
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
- a durable step queue
- a mixed failure-reporting/control table

Those concepts do not belong in this architecture.
